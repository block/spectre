package event

import (
	"context"
	"sync"
	"time"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/engine"
	"github.com/block/spectre/internal/logger"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols"
	"github.com/block/spectre/internal/schema"
)

// resultStatus is every run result's status, so results compare by their content alone.
const resultStatus = "result"

var (
	errRunUnknown     = errors.New("run is unknown or has expired")
	errResultRepeated = errors.New("run already has this side's result")
	errRunUndelivered = errors.New("candidate reported a result for a run it was never sent")
)

// runs holds each shadowed run, a mirrored ingress request whose responses are both results,
// until it has both or expires. Only open streams take runs, so each run ID can reach a candidate.
type runs struct {
	mapper  *mapper
	ingress protocols.Side
	timeout time.Duration
	queue   chan *run

	mu sync.Mutex
	// receivers counts the open candidate streams.
	receivers int
	active    map[engine.RequestID]*run
	// unshadowed ends each run that the candidate never runs, by its ID.
	unshadowed map[engine.RequestID]func()
	// closed means the server has stopped, so no run starts.
	closed bool
}

func newRuns(mapper *mapper, ingress protocols.Side, timeout time.Duration, queue int) *runs {
	return &runs{
		mapper:  mapper,
		ingress: ingress,
		timeout: timeout,
		queue:   make(chan *run, queue),
		active:  map[engine.RequestID]*run{},

		unshadowed: map[engine.RequestID]func(){},
	}
}

// run is one shadowed run. runs.mu guards its flags and the candidate's waiting result.
type run struct {
	id engine.RequestID
	// eventType is the reference's event type.
	eventType string
	delivery  delivery
	// base carries the reference handle's logger, and is never cancelled.
	base context.Context
	// reference and candidate are the run's exchanges at the ingress points.
	reference engine.Exchange
	candidate engine.Exchange
	timer     *time.Timer

	delivered         bool
	referenceReported bool
	candidateReported bool
	// referenceValue is the reference's result, which a compare rule checks the candidate's against.
	referenceValue schema.Value
	// candidateResult waits for the reference's result, which ingress must receive first.
	candidateResult Option[engine.Response]
}

// start makes a handled event a mirrored ingress request and queues it for the candidate,
// returning its run ID unless no candidate stream can take it. Ignored says why ingress never compares it.
func (r *runs) start(ctx context.Context, eventType string, delivered delivery, ignored Option[string]) Option[engine.RequestID] {
	route := model.Route(eventType) //nolint:typeboundary // Routes are event types.
	request := func(context.Context) (schema.Value, error) { return delivered.Payload, nil }
	decision, err := r.ingress.Reference.ProcessRequest(ctx, None[engine.RequestID](), route, ignored, request)
	reference, forwarded := decision.(engine.DecisionForward)
	id, identified := reference.RequestID.Get()
	if err != nil || !forwarded || !identified {
		logger.FromContext(ctx).ErrorContext(ctx, "Ingress refused a handled event", "type", eventType, "error", err)
		return None[engine.RequestID]()
	}
	// The candidate joins at once, because ingress drops a request no candidate has joined
	// when the reference's response arrives.
	decision, err = r.ingress.Candidate.ProcessRequest(ctx, Some(id), route, None[string](), request)
	candidate, joined := decision.(engine.DecisionForward)
	if err != nil || !joined {
		// Ingress has quarantined the candidate.
		r.ingress.Reference.Unable(cancelled(ctx), reference.Exchange, errors.New("the candidate could not join the run"))
		return None[engine.RequestID]()
	}
	delivered.RunID = id.String()
	shadowed := &run{
		id: id, eventType: eventType, delivery: delivered, base: context.WithoutCancel(ctx),
		reference: reference.Exchange, candidate: candidate.Exchange,
	}
	if !r.offer(shadowed) {
		r.abandon(shadowed, "no candidate stream can take the run")
		logger.FromContext(ctx).InfoContext(ctx, "Run is not shadowed, because no candidate stream can take it",
			"event", logger.EventCorrelation, "type", eventType)
		return None[engine.RequestID]()
	}
	return Some(id)
}

// offer queues a run, reporting false when no stream is open, the queue is full or the server stopped.
func (r *runs) offer(shadowed *run) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.receivers == 0 {
		return false
	}
	select {
	case r.queue <- shadowed:
	default:
		return false
	}
	r.active[shadowed.id] = shadowed
	shadowed.timer = time.AfterFunc(r.timeout, func() { r.expire(shadowed.id) })
	return true
}

// open records a candidate stream, and returns the queue it takes runs from.
func (r *runs) open() <-chan *run {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.receivers++
	return r.queue
}

// close records that a candidate stream ended. When the last one ends, the queued runs are
// abandoned, because a later stream would start them too late to pair with the reference.
func (r *runs) close() {
	r.mu.Lock()
	r.receivers--
	dropped := []*run{}
	for r.receivers == 0 && len(r.queue) > 0 {
		queued := <-r.queue
		if r.remove(queued) {
			dropped = append(dropped, queued)
		}
	}
	r.mu.Unlock()
	for _, queued := range dropped {
		r.abandon(queued, "no candidate stream is open")
	}
}

// deliver marks a run as sent to the candidate, reporting false if it has already expired.
func (r *runs) deliver(shadowed *run) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.active[shadowed.id] != shadowed {
		return false
	}
	shadowed.delivered = true
	return true
}

// lose abandons a run that could not be sent to the candidate.
func (r *runs) lose(shadowed *run) {
	r.mu.Lock()
	removed := r.remove(shadowed)
	r.mu.Unlock()
	if removed {
		r.abandon(shadowed, "the run could not be sent to the candidate")
	}
}

// referenceResult gives ingress the reference's result, and compares it with the candidate's
// result if that is already waiting.
func (r *runs) referenceResult(ctx context.Context, id engine.RequestID, value schema.Value) error {
	r.mu.Lock()
	shadowed, ok := r.active[id]
	if !ok {
		r.mu.Unlock()
		if r.endUnshadowed(id) {
			return nil
		}
		return errRunUnknown
	}
	if shadowed.referenceReported {
		r.mu.Unlock()
		return errResultRepeated
	}
	shadowed.referenceReported = true
	shadowed.referenceValue = value
	candidate, waiting := shadowed.candidateResult.Get()
	if waiting {
		r.remove(shadowed)
	}
	r.mu.Unlock()
	r.ingress.Reference.ProcessResponse(ctx, shadowed.reference, r.referenceResponse(shadowed.eventType, value))
	if waiting {
		r.ingress.Candidate.ProcessResponse(context.WithoutCancel(ctx), shadowed.candidate, candidate)
	}
	return nil
}

// candidateResult compares the candidate's result once the reference's has arrived, holding
// it until then. A result for a run never sent to the candidate quarantines it.
func (r *runs) candidateResult(ctx context.Context, id engine.RequestID, value schema.Value) error {
	r.mu.Lock()
	shadowed, ok := r.active[id]
	switch {
	case !ok:
		r.mu.Unlock()
		return errRunUnknown
	case !shadowed.delivered:
		r.mu.Unlock()
		r.ingress.Quarantiner.Quarantine(ctx, reason(model.QuarantinePairing, model.Ingress, shadowed.eventType,
			errRunUndelivered.Error()))
		return errRunUndelivered
	case shadowed.candidateReported:
		r.mu.Unlock()
		return errResultRepeated
	}
	shadowed.candidateReported = true
	response := r.candidateResponse(shadowed, value)
	if !shadowed.referenceReported {
		shadowed.candidateResult = Some(response)
		r.mu.Unlock()
		return nil
	}
	r.remove(shadowed)
	r.mu.Unlock()
	// The comparison outlives the candidate's request, which only reports the result.
	r.ingress.Candidate.ProcessResponse(context.WithoutCancel(ctx), shadowed.candidate, response)
	return nil
}

// unshadow keeps a run that the candidate never runs until the reference reports its result or the
// run timeout passes. finish ends its request, so egress stops passing its calls through.
func (r *runs) unshadow(id engine.RequestID, finish func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	timer := time.AfterFunc(r.timeout, func() { r.endUnshadowed(id) })
	r.unshadowed[id] = func() {
		timer.Stop()
		finish()
	}
}

// endUnshadowed ends a run that the candidate never runs, and reports whether id named one.
func (r *runs) endUnshadowed(id engine.RequestID) (ended bool) {
	r.mu.Lock()
	end, ok := r.unshadowed[id]
	delete(r.unshadowed, id)
	r.mu.Unlock()
	if ok {
		end()
	}
	return ok
}

// expire ends a run that is still missing a result when its timeout fires. A missing reference
// result never quarantines, because the reference may have stopped or skipped the job.
func (r *runs) expire(id engine.RequestID) {
	r.mu.Lock()
	shadowed, ok := r.active[id]
	if ok {
		r.remove(shadowed)
	}
	r.mu.Unlock()
	if !ok {
		return
	}
	if !shadowed.referenceReported {
		r.abandon(shadowed, "the reference reported no result within the run timeout")
		logger.FromContext(shadowed.base).InfoContext(shadowed.base, "Run expired without the reference's result",
			"event", logger.EventCorrelation, "type", shadowed.eventType)
		return
	}
	r.ingress.Quarantiner.Quarantine(shadowed.base, reason(model.QuarantineUnable, model.Ingress, shadowed.eventType,
		"the candidate reported no result within the run timeout"))
	r.ingress.Candidate.Unable(cancelled(shadowed.base), shadowed.candidate, errors.New("the run expired"))
}

// stop abandons every run, because the server has stopped and neither side reports any more.
func (r *runs) stop() {
	r.mu.Lock()
	r.closed = true
	stopped := make([]*run, 0, len(r.active))
	for _, shadowed := range r.active {
		stopped = append(stopped, shadowed)
	}
	for _, shadowed := range stopped {
		r.remove(shadowed)
	}
	r.mu.Unlock()
	for _, shadowed := range stopped {
		r.abandon(shadowed, "the event server stopped")
	}
}

// remove forgets a run and stops its timeout, reporting whether it was still active. The caller
// holds r.mu, and every active run has a timer, which offer sets as it adds the run.
func (r *runs) remove(shadowed *run) (removed bool) {
	if r.active[shadowed.id] != shadowed {
		return false
	}
	delete(r.active, shadowed.id)
	shadowed.timer.Stop()
	return true
}

// abandon ends a removed run's exchanges without comparing them. The cancelled context tells
// ingress the work was stopped, so it never quarantines the candidate.
func (r *runs) abandon(shadowed *run, why string) {
	stopped := cancelled(shadowed.base)
	cause := errors.New(why)
	r.ingress.Candidate.Unable(stopped, shadowed.candidate, cause)
	if !shadowed.referenceReported {
		r.ingress.Reference.Unable(stopped, shadowed.reference, cause)
	}
}

func (r *runs) referenceResponse(eventType string, value schema.Value) engine.Response {
	return engine.Response{Raw: noRaw{}, Decode: func(ctx context.Context) engine.Content {
		return r.mapper.referenceResult(ctx, eventType, value)
	}}
}

// candidateResponse is the candidate's result as ingress compares it. A compare rule's check
// quarantines the candidate when it fails.
func (r *runs) candidateResponse(shadowed *run, value schema.Value) engine.Response {
	return engine.Response{Raw: noRaw{}, Decode: func(ctx context.Context) engine.Content {
		content, accepted := r.mapper.candidateResult(ctx, shadowed.eventType, r.referenceValueOf(shadowed), value)
		if !accepted {
			r.ingress.Quarantiner.Quarantine(ctx, reason(model.QuarantineDivergent, model.Ingress, shadowed.eventType,
				"the candidate's result differs from the reference's"))
		}
		return content
	}}
}

// referenceValueOf is the result that the reference reported for a run.
//
//nolint:narrowdeps // The run's fields are guarded by runs.mu, which only runs holds.
func (r *runs) referenceValueOf(shadowed *run) schema.Value {
	r.mu.Lock()
	defer r.mu.Unlock()
	return shadowed.referenceValue
}

// cancelled is a context that is already cancelled, carrying ctx's values.
func cancelled(ctx context.Context) context.Context {
	stopped, cancel := context.WithCancel(context.WithoutCancel(ctx))
	cancel()
	return stopped
}

// noRaw is the Raw of a response that SPECTRE never replays.
type noRaw struct{}

// Release frees nothing.
func (noRaw) Release() {}
