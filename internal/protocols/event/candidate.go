package event

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"go.jetify.com/typeid"

	"github.com/block/spectre/internal/baggage"
	"github.com/block/spectre/internal/comparison/rules"
	"github.com/block/spectre/internal/engine"
	"github.com/block/spectre/internal/logger"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols"
	"github.com/block/spectre/internal/proxy"
	"github.com/block/spectre/internal/schema"
)

// keepaliveInterval is how often an idle run stream sends a comment, so connections stay
// open and SPECTRE notices a candidate that has gone.
const keepaliveInterval = 15 * time.Second

// candidateService streams the candidate its runs, pairs its triggers, and compares its run
// results. The candidate never starts work itself.
type candidateService struct {
	mapper *mapper
	rules  eventRules
	// streams admits the candidate's run streams, outside its in-flight limit, and its results.
	streams *proxy.Candidates
	// quarantiner quarantines on ingress a candidate that reports a handled event.
	quarantiner engine.Quarantiner
	egress      protocols.Side
	runs        *runs
	// triggers counts the triggers still pairing after their requests returned, so Serve
	// waits for them.
	triggers sync.WaitGroup
}

func newCandidateService(
	mapper *mapper, rules eventRules, streams *proxy.Candidates, quarantiner engine.Quarantiner, egress protocols.Side, runs *runs,
) *candidateService {
	return &candidateService{mapper: mapper, rules: rules, streams: streams, quarantiner: quarantiner, egress: egress, runs: runs}
}

func (c *candidateService) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /events", c.stream)
	mux.HandleFunc("POST /events", c.report)
	mux.HandleFunc("POST /events/{run_id}/result", c.result)
	return mux
}

// stream sends the candidate each run the reference starts, as Server-Sent Events. A run whose
// send fails is lost, and expires without comparison.
func (c *candidateService) stream(writer http.ResponseWriter, request *http.Request) {
	ctx, finish, admitted := subscribe(request.Context(), c.streams)
	if !admitted {
		writeFailure(writer, http.StatusServiceUnavailable, "candidate work is refused")
		return
	}
	defer finish()
	queue := c.runs.open()
	defer c.runs.close()
	controller := http.NewResponseController(writer)
	writer.Header().Set("Content-Type", "text/event-stream")
	writer.Header().Set("Cache-Control", "no-cache")
	writer.WriteHeader(http.StatusOK)
	// Headers tell the candidate that runs can now reach it.
	if err := controller.Flush(); err != nil {
		return
	}
	keepalive := time.NewTicker(keepaliveInterval)
	defer keepalive.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-keepalive.C:
			if err := send(writer, controller, ": keepalive\n\n"); err != nil {
				return
			}
		case shadowed := <-queue:
			if !c.runs.deliver(shadowed) {
				continue
			}
			if err := sendRun(writer, controller, shadowed.delivery); err != nil {
				c.runs.lose(shadowed)
				return
			}
		}
	}
}

func sendRun(writer http.ResponseWriter, controller *http.ResponseController, run delivery) error {
	data, err := json.Marshal(run)
	if err != nil {
		return errors.Wrap(err, "encode run")
	}
	return send(writer, controller, "event: run\ndata: "+string(data)+"\n\n")
}

func send(writer http.ResponseWriter, controller *http.ResponseController, frame string) error {
	if _, err := writer.Write([]byte(frame)); err != nil {
		return errors.Wrap(err, "send run stream")
	}
	return errors.Wrap(controller.Flush(), "flush run stream")
}

// report pairs a trigger with the reference's in the same request. Only the reference handles
// events, so a candidate that reports one is quarantined.
func (c *candidateService) report(writer http.ResponseWriter, request *http.Request) {
	ctx := request.Context()
	report, payload, err := readReport(writer, request)
	if err != nil {
		writeFailure(writer, http.StatusBadRequest, err.Error())
		return
	}
	logger.FromContext(ctx).DebugContext(ctx, "Candidate reported an event",
		"event", logger.EventCorrelation, "kind", report.Kind, "type", report.Type, "attributes", report.Attributes)
	if report.Kind == kindHandle {
		c.quarantiner.Quarantine(ctx, reason(model.QuarantineUnmatched, model.Ingress, report.Type,
			"the candidate reported an event it handled, which only the reference reports"))
		writeFailure(writer, http.StatusConflict, "only the reference reports handled events")
		return
	}
	id, err := baggage.TakeRequestID(request.Header)
	if err == nil && !id.Ok() {
		err = errors.New("candidate trigger has no request ID")
	}
	if err != nil {
		c.egress.Quarantiner.Quarantine(ctx, reason(model.QuarantinePairing, model.Egress, report.Type, err.Error()))
		writeFailure(writer, http.StatusConflict, err.Error())
		return
	}
	work, finish, admitted := admit(context.WithoutCancel(ctx), c.egress.Candidates)
	if !admitted {
		writeFailure(writer, http.StatusServiceUnavailable, "candidate work is refused")
		return
	}
	// The candidate never waits for the reference's trigger: egress quarantines it if none pairs.
	c.triggers.Go(func() {
		defer finish()
		c.pair(work, id, report.Type, payload)
	})
	writer.WriteHeader(http.StatusNoContent)
}

// pair waits for the reference's trigger that the candidate's pairs with. Egress quarantines
// the candidate when none does, unless the mirror stopped its work.
func (c *candidateService) pair(ctx context.Context, id Option[engine.RequestID], eventType string, payload schema.Value) {
	if _, ignored := c.rules.deciding(selection{Direction: model.Egress, Side: model.Candidate, EventType: eventType}).Action.(rules.ActionIgnore); ignored {
		c.egress.Quarantiner.Quarantine(ctx, reason(model.QuarantineUnmatched, model.Egress, eventType,
			"the candidate triggered an event whose rule ignores the reference's"))
		return
	}
	var prepared pairing
	route := model.Route(eventType) //nolint:typeboundary // Routes are event types.
	decision, err := c.egress.Candidate.ProcessRequest(ctx, id, route, None[string](), func(ctx context.Context) (schema.Value, error) {
		var err error
		prepared, err = c.mapper.trigger(ctx, model.Candidate, eventType, payload)
		return prepared.Identity, err
	})
	if err != nil {
		return
	}
	switch decision := decision.(type) {
	case engine.DecisionIntercept:
		defer decision.Raw.Release()
		c.check(ctx, eventType, prepared, decision.Raw)
	case engine.DecisionForward, engine.DecisionAnswer:
		logger.FromContext(ctx).ErrorContext(ctx, "Egress did not intercept a candidate trigger", "decision", decision)
	}
}

// check quarantines the candidate when a compare rule rejects its trigger, as the reference's
// paired trigger that egress replays.
func (c *candidateService) check(ctx context.Context, eventType string, prepared pairing, replayed engine.Raw) {
	compare, compares := prepared.Action.(rules.ActionCompare)
	if !compares {
		return
	}
	reference, ok := replayed.(*referenceTrigger)
	if !ok {
		logger.FromContext(ctx).ErrorContext(ctx, "Egress replayed an unexpected trigger", "replayed", replayed)
		return
	}
	accepted, err := c.mapper.acceptsTrigger(ctx, compare, reference.Payload, prepared.Payload)
	switch {
	case err != nil:
		c.egress.Quarantiner.Quarantine(ctx, reason(model.QuarantineUnable, model.Egress, eventType,
			errors.Wrap(err, "compare triggers").Error()))
	case !accepted:
		c.egress.Quarantiner.Quarantine(ctx, reason(model.QuarantineDivergent, model.Egress, eventType,
			"the candidate's trigger differs from the reference's"))
	}
}

// result gives the run the candidate's result, which is compared once the reference's arrives.
func (c *candidateService) result(writer http.ResponseWriter, request *http.Request) {
	ctx, finish, admitted := admit(request.Context(), c.streams)
	if !admitted {
		writeFailure(writer, http.StatusServiceUnavailable, "candidate work is refused")
		return
	}
	defer finish()
	id, err := typeid.Parse[engine.RequestID](request.PathValue("run_id"))
	if err != nil {
		writeFailure(writer, http.StatusBadRequest, "run ID is malformed")
		return
	}
	value, err := readResult(writer, request)
	if err != nil {
		writeFailure(writer, http.StatusBadRequest, err.Error())
		return
	}
	writeResultError(writer, c.runs.candidateResult(ctx, id, value))
}

// waitForTriggers waits for the triggers still pairing.
func (c *candidateService) waitForTriggers() {
	c.triggers.Wait()
}
