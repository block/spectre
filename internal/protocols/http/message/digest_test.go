package message_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"slices"
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/block/spectre/internal/protocols/http/message"
)

func TestDigestsDecodedBodies(t *testing.T) {
	const content = "hello, large world"
	expected := message.Digest{Size: int64(len(content)), SHA256: sha256Hex(content)}
	for name, test := range map[string]struct {
		encoding string
		body     []byte
		message  string
	}{
		"Identity":         {body: []byte(content)},
		"ExplicitIdentity": {encoding: "identity", body: []byte(content)},
		"Gzip":             {encoding: "gzip", body: gzipBytes(t, []byte(content))},
		"AWSChunked":       {encoding: "aws-chunked", body: awsChunked([]byte(content), "aaaa")},
		// Each side signs its chunks differently, so signatures must not affect the digest.
		"AWSChunkedOtherSignature": {encoding: "aws-chunked", body: awsChunked([]byte(content), "bbbb")},
		"AWSChunkedWithoutFinalCRLF": {
			encoding: "aws-chunked", body: []byte("12\r\n" + content + "\r\n0\r\n"),
		},
		"AWSChunkedThenGzip": {encoding: "aws-chunked, gzip", body: awsChunked(gzipBytes(t, []byte(content)), "aaaa")},
		"GzipThenAWSChunked": {encoding: "gzip, aws-chunked", body: awsChunked(gzipBytes(t, []byte(content)), "aaaa")},
		"Unsupported":        {encoding: "br", body: []byte(content), message: `unsupported Content-Encoding: "br"`},
		"BadChunkSize":       {encoding: "aws-chunked", body: []byte("zz\r\n"), message: "aws-chunked chunk size is not hex"},
		"TruncatedChunk":     {encoding: "aws-chunked", body: []byte("12\r\nhello"), message: "unexpected EOF"},
		"OversizedChunkLine": {
			encoding: "aws-chunked", body: append(bytes.Repeat([]byte("1"), 5000), "\r\n"...), message: "aws-chunked line exceeds 4096 bytes",
		},
		"UnterminatedChunkLine": {
			encoding: "aws-chunked", body: bytes.Repeat([]byte("1"), 100000), message: "aws-chunked line exceeds 4096 bytes",
		},
		"MissingChunkEnd": {encoding: "aws-chunked", body: []byte("5\r\nhelloX\r\n"), message: "aws-chunked data does not end with CRLF"},
	} {
		t.Run(name, func(t *testing.T) {
			header := http.Header{}
			if test.encoding != "" {
				header.Set("Content-Encoding", test.encoding)
			}
			digester := message.NewDigester(header)
			for chunk := range slices.Chunk(test.body, 7) {
				_, err := digester.Write(chunk)
				assert.NoError(t, err)
			}
			digester.Close(io.EOF)

			digest, err := digester.Wait(t.Context())
			if test.message != "" {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), test.message)
				return
			}
			assert.NoError(t, err)
			assert.Equal(t, expected, digest)
		})
	}
}

// Bodyless responses keep their Content-Encoding, but have nothing to decode.
func TestDigestsEmptyEncodedBodyAsEmpty(t *testing.T) {
	for _, encoding := range []string{"gzip", "aws-chunked", "br"} {
		t.Run(encoding, func(t *testing.T) {
			digester := message.NewDigester(http.Header{"Content-Encoding": {encoding}})
			digester.Close(nil)

			digest, err := digester.Wait(t.Context())

			assert.NoError(t, err)
			assert.Equal(t, message.Digest{SHA256: sha256Hex("")}, digest)
		})
	}
}

func TestDigestOfIncompleteBodyFails(t *testing.T) {
	digester := message.NewDigester(http.Header{})
	_, err := digester.Write([]byte("partial"))
	assert.NoError(t, err)
	digester.Close(io.ErrUnexpectedEOF)

	_, err = digester.Wait(t.Context())

	assert.IsError(t, err, io.ErrUnexpectedEOF)
}

func TestDigesterAcceptsWritesAfterBadEncoding(t *testing.T) {
	digester := message.NewDigester(http.Header{"Content-Encoding": []string{"gzip"}})
	for range 3 {
		_, err := digester.Write([]byte("not gzip data"))
		assert.NoError(t, err)
	}
	digester.Close(nil)

	_, err := digester.Wait(t.Context())

	assert.Error(t, err)
	assert.Contains(t, err.Error(), "open gzip body")
}

func sha256Hex(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// awsChunked frames data as S3's aws-chunked encoding, in 10 byte chunks signed with
// signature, followed by a checksum trailer.
func awsChunked(data []byte, signature string) []byte {
	var framed bytes.Buffer
	for chunk := range slices.Chunk(data, 10) {
		fmt.Fprintf(&framed, "%x;chunk-signature=%s\r\n%s\r\n", len(chunk), signature, chunk)
	}
	fmt.Fprintf(&framed, "0;chunk-signature=%s\r\nx-amz-checksum-crc32:abc\r\n\r\n", signature)
	return framed.Bytes()
}
