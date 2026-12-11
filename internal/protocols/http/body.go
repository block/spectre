package http

import (
	"context"
	"io"
	nethttp "net/http"
	"sync"
	"sync/atomic"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/future"
	"github.com/block/spectre/internal/protocols/http/message"
	"github.com/block/spectre/internal/spool"
)

// bodySink receives a body's data as a teeBody reads it. closeWriter ends the
// data with io.EOF when it is complete; only its first call has any effect.
type bodySink interface {
	append(data []byte)
	closeWriter(err error)
}

// teeBody copies a body into its sink as the proxy reads it, so copying never
// delays forwarding. Closing before EOF ends the sink as incomplete.
type teeBody struct {
	source io.ReadCloser
	sink   bodySink
	eof    atomic.Bool
}

func newTeeBody(source io.ReadCloser, sink bodySink) *teeBody {
	return &teeBody{source: source, sink: sink}
}

func (b *teeBody) Read(data []byte) (int, error) {
	n, err := b.source.Read(data)
	if n > 0 {
		b.sink.append(data[:n])
	}
	switch {
	case errors.Is(err, io.EOF):
		b.eof.Store(true)
		b.sink.closeWriter(io.EOF)
		return n, io.EOF
	case err != nil:
		b.sink.closeWriter(err)
		return n, errors.Wrap(err, "read body")
	}
	return n, nil
}

func (b *teeBody) Close() error {
	err := b.source.Close()
	if !b.eof.Load() {
		b.sink.closeWriter(errors.Wrap(io.ErrUnexpectedEOF, "body closed before EOF"))
	}
	return errors.Wrap(err, "close body")
}

// mirrorSink spools a reference request body for the candidate, so the reference
// never waits for a slow candidate.
type mirrorSink struct {
	spool *spool.Spool
	// overflow quarantines the candidate once, when the spool cannot hold the body.
	overflow func(error)
	once     sync.Once
	// abort cancels the candidate when the body ends incomplete, because its request would be incomplete too.
	abort context.CancelFunc
}

func newMirrorSink(spooled *spool.Spool, overflow func(error), abort context.CancelFunc) *mirrorSink {
	return &mirrorSink{spool: spooled, overflow: overflow, abort: abort}
}

func (s *mirrorSink) append(data []byte) {
	_, err := s.spool.Write(data)
	// A released spool means the candidate stopped reading, so the rest is not needed.
	if err == nil || errors.Is(err, spool.ErrReleased) {
		return
	}
	s.once.Do(func() { s.overflow(err) })
}

func (s *mirrorSink) closeWriter(err error) {
	if errors.Is(err, io.EOF) {
		_ = s.spool.Close()
		return
	}
	// Abort before the reader can see the error, or the candidate reports its own
	// failure and is quarantined.
	s.abort()
	s.spool.CloseWithError(err)
}

// candidateBody is the candidate's request body, read from the spooled reference
// body. Closing it releases the spool.
type candidateBody struct {
	*spool.Reader
	spool *spool.Spool
}

func newCandidateBody(spooled *spool.Spool) *candidateBody {
	return &candidateBody{Reader: spooled.Reader(), spool: spooled}
}

func (b *candidateBody) Close() error {
	err := b.Reader.Close()
	b.spool.Release()
	return errors.Wrap(err, "close candidate body")
}

// requestCapture keeps the first limit bytes of a request body, so the engine
// can decode the body once the upstream has read all of it.
type requestCapture struct {
	limit    int
	captured *future.Future[capturedBody]

	// mu guards the body until it is captured. Appends check captured under mu,
	// so the captured body never changes.
	mu       sync.Mutex
	body     []byte
	overflow bool
}

// capturedBody is a request body as the upstream finished reading it.
type capturedBody struct {
	body     []byte
	overflow bool
	// err is why the body is incomplete.
	err error
}

func newRequestCapture(limit int) *requestCapture {
	return &requestCapture{limit: limit, captured: future.New[capturedBody]()}
}

func (c *requestCapture) append(data []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, closed := c.captured.Get(); closed {
		return
	}
	remaining := c.limit - len(c.body)
	if len(data) > remaining {
		c.overflow = true
		data = data[:max(remaining, 0)]
	}
	c.body = append(c.body, data...)
}

func (c *requestCapture) closeWriter(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if errors.Is(err, io.EOF) {
		err = nil
	}
	c.captured.Set(capturedBody{body: c.body, overflow: c.overflow, err: err})
}

// fill sets the whole captured body on request, truncated to the limit.
func (c *requestCapture) fill(ctx context.Context, request *message.Request) error {
	captured, err := c.captured.Wait(ctx)
	if err != nil {
		return errors.Wrap(err, "wait for request body")
	}
	if captured.err != nil {
		return errors.Wrap(captured.err, "request body was not fully read")
	}
	request.Body, request.Overflow = captured.body, captured.overflow
	return nil
}

// requestSink records a request body as the upstream reads it, for the engine to decode.
type requestSink interface {
	bodySink
	// fill sets what was recorded on request, once the upstream has read the whole body.
	fill(ctx context.Context, request *message.Request) error
}

// requestDigest hashes a request body of any size as the upstream reads it, for
// requests paired by their body's digest.
type requestDigest struct {
	digester *message.Digester
}

func newRequestDigest(header nethttp.Header) *requestDigest {
	return &requestDigest{digester: message.NewDigester(header)}
}

func (d *requestDigest) append(data []byte) {
	d.digester.Append(data)
}

func (d *requestDigest) closeWriter(err error) {
	d.digester.Close(err)
}

func (d *requestDigest) fill(ctx context.Context, request *message.Request) error {
	digest, err := d.digester.Wait(ctx)
	if err != nil {
		return errors.Wrap(err, "request body was not fully read")
	}
	request.Digest = Some(digest)
	return nil
}
