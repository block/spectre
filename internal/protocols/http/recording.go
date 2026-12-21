package http

import (
	"context"
	"io"
	nethttp "net/http"
	"strconv"
	"sync"
	"time"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/protocols/http/message"
	"github.com/block/spectre/internal/proxy"
	"github.com/block/spectre/internal/schema"
	"github.com/block/spectre/internal/spool"
)

// recording captures one response, both to decode it for comparison and to replay
// it to a candidate. The transport writes it once; readers wait for it to finish.
type recording struct {
	body *spool.Spool
	// limit bounds the body of a recording that is only decoded, never replayed. Such a
	// recording reports a body it could not keep only to decodings that read it.
	limit Option[int]
	// digests hashes the whole body, even past limit, for responses compared as Bytes.
	digests bool
	started time.Time

	mu            sync.Mutex
	finished      bool
	firstByte     time.Time
	status        int
	header        nethttp.Header
	contentLength int64
	trailer       nethttp.Header
	err           error
	// incomplete is why the body was not recorded whole. A digest still covers all of it.
	incomplete error
	// digester hashes the body once the response starts, if the recording digests it.
	digester Option[*message.Digester]
	// origin is the reference request that the response answers, when the rules paired it.
	origin Option[*origin]
}

// newRecording records into body, which it releases.
func newRecording(body *spool.Spool, limit Option[int], digests bool) *recording {
	return &recording{body: body, limit: limit, digests: digests, started: time.Now()}
}

// start records the response head once the upstream has answered.
func (r *recording) start(response *nethttp.Response) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.firstByte = time.Now()
	r.status = response.StatusCode
	r.header = response.Header.Clone()
	r.contentLength = response.ContentLength
	if r.digests {
		r.digester = Some(message.NewDigester(response.Header))
	}
}

// write appends body data, dropping the whole body once it cannot be recorded.
func (r *recording) write(data []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if digester, ok := r.digester.Get(); ok {
		digester.Append(data)
	}
	if r.incomplete != nil || len(data) == 0 {
		return
	}
	if limit, ok := r.limit.Get(); ok && r.body.Size()+int64(len(data)) > int64(limit) {
		r.incomplete = errors.Errorf("response exceeds the %d byte comparison limit", limit)
		r.body.Release()
		return
	}
	if _, err := r.body.Write(data); err != nil {
		r.incomplete = errors.Wrap(err, "record response")
		r.body.Release()
	}
}

// finish completes the recording. Only the first call has any effect.
func (r *recording) finish(trailer nethttp.Header, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.finished {
		return
	}
	r.finished = true
	r.trailer = trailer.Clone()
	r.err = err
	if digester, ok := r.digester.Get(); ok {
		digester.Close(err)
	}
	if err != nil {
		r.body.CloseWithError(err)
		return
	}
	_ = r.body.Close()
}

// answers records the reference request that the response answers.
func (r *recording) answers(request Option[*origin]) {
	r.origin = request
}

// request is the reference request that the response answers, when the rules paired it.
func (r *recording) request() Option[*origin] {
	return r.origin
}

// referencePayload is the reference's request as its rule declares it.
func (r *recording) referencePayload(ctx context.Context) (schema.Value, error) {
	origin, ok := r.origin.Get()
	if !ok {
		return nil, errors.New("recorded response has no request")
	}
	return origin.referencePayload(ctx)
}

// Release frees the recorded body once every replay of it has finished.
func (r *recording) Release() {
	r.body.Release()
}

// reservation is memory reserved from a budget, which Release returns once.
type reservation struct {
	budget *proxy.Budget
	size   int
	once   sync.Once
}

func newReservation(budget *proxy.Budget, size int) *reservation {
	return &reservation{budget: budget, size: size}
}

// reserve claims size bytes of budget for a copy of a recorded body.
func reserve(budget *proxy.Budget, size int) (*reservation, error) {
	if !budget.Reserve(size) {
		return nil, errors.Errorf("response copy exceeds the %d byte spool memory limit", budget.Limit())
	}
	return newReservation(budget, size), nil
}

func (r *reservation) Release() {
	r.once.Do(func() { r.budget.Release(r.size) })
}

// complete reports why a finished recording that is replayed does not hold the whole
// response body. One that is only decoded reports it when a decoding reads the body.
func (r *recording) complete() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.limit.Ok() {
		return nil
	}
	return r.incomplete
}

// failure returns the transport failure, if the response did not finish.
func (r *recording) failure() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return errors.Wrap(r.err, "response failed")
	}
	return nil
}

// latency returns the time to the response head, or zero if none arrived.
func (r *recording) latency() time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.firstByte.IsZero() {
		return 0
	}
	return r.firstByte.Sub(r.started)
}

// response copies the finished response, up to limit, for decoding, or returns the
// transport failure. The copy holds memory from budget until the caller releases it.
func (r *recording) response(ctx context.Context, limit int, budget *proxy.Budget) (message.Response, *reservation, error) {
	head, err := r.head(ctx)
	if err != nil {
		return message.Response{}, nil, err
	}
	return r.withBody(head, limit, budget)
}

// head returns the finished response without its body, but with its digest, or the
// transport failure. A rule can be selected from it before the body is copied.
func (r *recording) head(ctx context.Context) (message.Response, error) {
	r.mu.Lock()
	response := message.Response{StatusCode: r.status, Header: r.header, Trailer: r.trailer}
	err := r.err
	digester := r.digester
	r.mu.Unlock()
	if err != nil {
		return message.Response{}, errors.Wrap(err, "response failed")
	}
	if digester, ok := digester.Get(); ok {
		// A digest failure only matters if a Bytes rule selects the response.
		result, err := digester.Result(ctx)
		if err != nil {
			return message.Response{}, errors.Wrap(err, "digest response")
		}
		response.Digest = Some(result)
	}
	return response, nil
}

// withBody adds a copy of the recorded body, up to limit, to head. The copy holds
// memory from budget until the caller releases it.
func (r *recording) withBody(head message.Response, limit int, budget *proxy.Budget) (message.Response, *reservation, error) {
	r.mu.Lock()
	incomplete := r.incomplete
	r.mu.Unlock()
	if incomplete != nil {
		return message.Response{}, nil, incomplete
	}
	size := r.body.Size()
	if size > int64(limit) {
		return message.Response{}, nil, errors.Errorf("response of %d bytes exceeds the %d byte comparison limit", size, limit)
	}
	hold, err := reserve(budget, int(size))
	if err != nil {
		return message.Response{}, nil, err
	}
	reader := r.body.Reader()
	defer reader.Close()
	body, err := io.ReadAll(reader)
	if err != nil {
		hold.Release()
		return message.Response{}, nil, errors.Wrap(err, "read recorded response")
	}
	head.Body = body
	return head, hold, nil
}

// RoundTrip replays the finished recording, including a reference transport
// failure, so the candidate sees what the reference saw. The body streams from the spool.
func (r *recording) RoundTrip(request *nethttp.Request) (*nethttp.Response, error) {
	if request.Body != nil {
		if err := request.Body.Close(); err != nil {
			return nil, errors.Wrap(err, "close replayed request body")
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return nil, errors.Wrap(r.err, "replay reference failure")
	}
	return &nethttp.Response{
		Status:        strconv.Itoa(r.status) + " " + nethttp.StatusText(r.status),
		StatusCode:    r.status,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        r.header.Clone(),
		Body:          r.body.Reader(),
		ContentLength: r.contentLength,
		Trailer:       r.trailer.Clone(),
		Request:       request,
	}, nil
}

// recordingTransport records every response it forwards into one recording.
type recordingTransport struct {
	next      nethttp.RoundTripper
	recording *recording
}

func newRecordingTransport(next nethttp.RoundTripper, recording *recording) *recordingTransport {
	return &recordingTransport{next: next, recording: recording}
}

// RoundTrip forwards the request and tees the response body into the recording.
func (t *recordingTransport) RoundTrip(request *nethttp.Request) (*nethttp.Response, error) {
	response, err := t.next.RoundTrip(request)
	if err != nil {
		t.recording.finish(nil, err)
		return nil, errors.WithStack(err)
	}
	if response.StatusCode == nethttp.StatusSwitchingProtocols {
		// The reverse proxy needs the raw upgraded body, so it cannot be teed.
		t.recording.finish(nil, errors.New("protocol upgrades cannot be replayed"))
		return response, nil
	}
	t.recording.start(response)
	response.Body = newTeeBody(response.Body, newRecordingSink(response, t.recording))
	return response, nil
}

// recordingSink records a response body. The response's trailers are complete
// once its body reaches EOF.
type recordingSink struct {
	response  *nethttp.Response
	recording *recording
}

func newRecordingSink(response *nethttp.Response, recording *recording) recordingSink {
	return recordingSink{response: response, recording: recording}
}

func (s recordingSink) append(data []byte) {
	s.recording.write(data)
}

func (s recordingSink) closeWriter(err error) {
	if errors.Is(err, io.EOF) {
		s.recording.finish(s.response.Trailer, nil)
		return
	}
	s.recording.finish(nil, err)
}
