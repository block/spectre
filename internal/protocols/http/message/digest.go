package message

import (
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/alecthomas/errors"

	"github.com/block/spectre/internal/future"
)

// Digest is a body as a Bytes match compares it: its decoded size and SHA-256 digest.
type Digest struct {
	Size   int64
	SHA256 string
}

// Digester hashes a body as it is written, after removing its content encoding. Its
// writes never fail or stall, even on a bad encoding, so it can follow a body bound elsewhere.
type Digester struct {
	writer *io.PipeWriter
	result *future.Future[DigestResult]
}

// DigestResult is a body's digest, or why it could not be taken. A response keeps a
// failure until a rule is selected, because only a Bytes match needs the digest.
type DigestResult struct {
	Digest Digest
	Err    error
}

// NewDigester returns a digester for a body sent with header, which names its encodings.
func NewDigester(header http.Header) *Digester {
	reader, writer := io.Pipe()
	digester := &Digester{writer: writer, result: future.New[DigestResult]()}
	go digester.run(reader, header.Values("Content-Encoding"))
	return digester
}

// run hashes the body, then drains whatever a failed decoding left, so the result is
// set only once the writer closes.
func (d *Digester) run(reader *io.PipeReader, encodings []string) {
	digest, err := digestBody(reader, encodings)
	_, drainErr := io.Copy(io.Discard, reader)
	if err == nil && drainErr != nil {
		err = errors.Wrap(drainErr, "read body")
	}
	d.result.Set(DigestResult{Digest: digest, Err: err})
}

// Append hashes data, waiting until it is consumed. It never fails, even on a bad
// encoding, because run reads until the writer closes.
func (d *Digester) Append(data []byte) {
	_, _ = d.writer.Write(data) //nolint:errcheck // run reads until the writer closes, so writes cannot fail.
}

// Write hashes data, as Append does, so a digester can be copied into.
func (d *Digester) Write(data []byte) (int, error) {
	d.Append(data)
	return len(data), nil
}

// Close ends the body, which is incomplete unless err is nil or io.EOF.
func (d *Digester) Close(err error) {
	if err == nil || errors.Is(err, io.EOF) {
		_ = d.writer.Close()
		return
	}
	_ = d.writer.CloseWithError(err)
}

// Wait returns the digest of the whole body once it is closed.
func (d *Digester) Wait(ctx context.Context) (Digest, error) {
	result, err := d.Result(ctx)
	if err != nil {
		return Digest{}, err
	}
	return result.Digest, result.Err
}

// Result returns the digest or its failure once the body is closed. It fails only
// when ctx ends first.
func (d *Digester) Result(ctx context.Context) (DigestResult, error) {
	result, err := d.result.Wait(ctx)
	return result, errors.Wrap(err, "wait for body digest")
}

// digestBody hashes body after removing its encodings. S3's aws-chunked framing is
// removed first wherever it is listed, then the others in the reverse of their order.
func digestBody(body io.Reader, values []string) (Digest, error) {
	encodings := []string{}
	for _, value := range values {
		for encoding := range strings.SplitSeq(value, ",") {
			if encoding = strings.ToLower(strings.TrimSpace(encoding)); encoding != "" && encoding != "identity" {
				encodings = append(encodings, encoding)
			}
		}
	}
	buffered := bufio.NewReader(body)
	// Bodyless responses, such as HEAD and 304, keep their Content-Encoding, so an empty
	// body has no encoding to remove.
	if _, err := buffered.Peek(1); errors.Is(err, io.EOF) {
		encodings = nil
	}
	var decoded io.Reader = buffered
	if index := slices.Index(encodings, "aws-chunked"); index >= 0 {
		decoded = newAWSChunkedReader(decoded)
		encodings = slices.Delete(encodings, index, index+1)
	}
	for _, encoding := range slices.Backward(encodings) {
		switch encoding {
		case "gzip", "x-gzip":
			reader, err := gzip.NewReader(decoded)
			if err != nil {
				return Digest{}, errors.Wrap(err, "open gzip body")
			}
			decoded = reader
		default:
			return Digest{}, errors.Errorf("unsupported Content-Encoding: %q", encoding)
		}
	}
	hash := sha256.New()
	size, err := io.Copy(hash, decoded)
	if err != nil {
		return Digest{}, errors.Wrap(err, "decode body")
	}
	return Digest{Size: size, SHA256: hex.EncodeToString(hash.Sum(nil))}, nil
}

// awsChunkedReader removes S3's aws-chunked framing: chunks of a hex size, optional
// extensions such as signatures, and data, ending with an empty chunk and any trailers.
type awsChunkedReader struct {
	source    *bufio.Reader
	remaining int64
	started   bool
	done      bool
}

// maxAWSChunkedLine bounds a chunk's size line or a trailer, which hold a size and a
// signature or checksum, so malformed framing cannot buffer a whole body.
const maxAWSChunkedLine = 4096

func newAWSChunkedReader(source io.Reader) *awsChunkedReader {
	return &awsChunkedReader{source: bufio.NewReaderSize(source, maxAWSChunkedLine)}
}

func (r *awsChunkedReader) Read(data []byte) (int, error) {
	for r.remaining == 0 {
		if r.done {
			return 0, io.EOF
		}
		if err := r.next(); err != nil {
			return 0, err
		}
	}
	read, err := r.source.Read(data[:min(int64(len(data)), r.remaining)])
	r.remaining -= int64(read)
	if errors.Is(err, io.EOF) {
		err = io.ErrUnexpectedEOF
	}
	return read, errors.Wrap(err, "read aws-chunked data")
}

// next reads the line that starts the next chunk, and the trailers after the last.
func (r *awsChunkedReader) next() error {
	if r.started {
		if line, err := r.line(); err != nil || line != "" {
			return errors.Join(errors.New("aws-chunked data does not end with CRLF"), err)
		}
	}
	r.started = true
	line, err := r.line()
	if err != nil {
		return err
	}
	digits, _, _ := strings.Cut(line, ";")
	size, err := strconv.ParseInt(strings.TrimSpace(digits), 16, 64)
	if err != nil || size < 0 {
		return errors.New("aws-chunked chunk size is not hex")
	}
	if size > 0 {
		r.remaining = size
		return nil
	}
	r.done = true
	// Trailers end with an empty line, which some clients leave out at the end of the body.
	for more := true; more; {
		trailer, err := r.line()
		more = err == nil && trailer != ""
	}
	return nil
}

// line reads one line of at most maxAWSChunkedLine bytes, without its CRLF.
func (r *awsChunkedReader) line() (string, error) {
	line, err := r.source.ReadSlice('\n')
	if errors.Is(err, bufio.ErrBufferFull) {
		return "", errors.Errorf("aws-chunked line exceeds %d bytes", maxAWSChunkedLine)
	}
	if err != nil {
		return "", errors.Wrap(io.ErrUnexpectedEOF, "read aws-chunked line")
	}
	return strings.TrimSuffix(strings.TrimSuffix(string(line), "\n"), "\r"), nil
}
