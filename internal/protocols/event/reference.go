package event

import (
	"context"
	"net/http"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"go.jetify.com/typeid"

	"github.com/block/spectre/internal/baggage"
	"github.com/block/spectre/internal/comparison/rules"
	"github.com/block/spectre/internal/engine"
	"github.com/block/spectre/internal/logger"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/schema"
)

// referenceService receives the reference's events and run results. The reference is
// authoritative, so a problem the scripts cause only stops shadowing.
type referenceService struct {
	mapper *mapper
	rules  eventRules
	// migration maps each ingress[event] type to its node, when the mirror has a state.
	migration Option[map[string]stateType]
	// quarantiner quarantines on ingress, where handled events are shadowed.
	quarantiner engine.Quarantiner
	// recorder is egress's reference point, which records triggers.
	recorder engine.Acceptor
	// handled and triggered count handled events and triggers that are not compared.
	handled, triggered engine.Bypassed
	// quarantineStatus reports the candidate's quarantine, in whichever direction it began.
	quarantineStatus func() Option[model.Quarantine]
	runs             *runs
}

func newReferenceService(
	mapper *mapper, rules eventRules, migration Option[map[string]stateType], quarantiner engine.Quarantiner,
	recorder engine.Acceptor, handled, triggered engine.Bypassed, quarantineStatus func() Option[model.Quarantine], runs *runs,
) *referenceService {
	return &referenceService{
		mapper: mapper, rules: rules, migration: migration, quarantiner: quarantiner,
		recorder: recorder, handled: handled, triggered: triggered, quarantineStatus: quarantineStatus, runs: runs,
	}
}

func (r *referenceService) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /events", r.report)
	mux.HandleFunc("POST /events/{run_id}/result", r.result)
	mux.HandleFunc("GET /events", func(writer http.ResponseWriter, _ *http.Request) {
		writeFailure(writer, http.StatusNotFound, "only the candidate receives runs")
	})
	return mux
}

// report starts a run for a handled event, and records a trigger in its request.
func (r *referenceService) report(writer http.ResponseWriter, request *http.Request) {
	ctx := request.Context()
	report, payload, err := readReport(writer, request)
	if err != nil {
		writeFailure(writer, http.StatusBadRequest, err.Error())
		return
	}
	logger.FromContext(ctx).DebugContext(ctx, "Reference reported an event",
		"event", logger.EventCorrelation, "kind", report.Kind, "type", report.Type, "attributes", report.Attributes)
	switch report.Kind {
	case kindHandle:
		writeJSON(writer, http.StatusOK, runID{RunID: r.handle(ctx, report, payload).String()})
	case kindTrigger:
		id, err := baggage.TakeRequestID(request.Header)
		if err != nil {
			writeFailure(writer, http.StatusBadRequest, err.Error())
			return
		}
		// A trigger outside a mirrored request or shadowed run is not compared.
		if id, ok := id.Get(); ok {
			if err := r.record(ctx, id, report.Type, payload); err != nil {
				writeFailure(writer, http.StatusInternalServerError, err.Error())
				return
			}
		} else {
			r.triggered.Count(r.rules.route(report.Type))
		}
		writer.WriteHeader(http.StatusNoContent)
	}
}

// handle returns the run ID of a handled event, starting a run when it is shadowed. An unshadowed
// one gets a run ID too, so egress tells its calls apart from work of no run and forwards them unpaired.
func (r *referenceService) handle(ctx context.Context, report eventReport, payload schema.Value) engine.RequestID {
	if !r.rules.shadowed(report.Type) {
		return r.unshadowed()
	}
	if !r.shadows(ctx, report.Type) {
		r.handled.Count(model.Route(report.Type)) //nolint:typeboundary // Routes are event types.
		return r.unshadowed()
	}
	candidateType, translation := r.rules.delivery(report.Type)
	mapped, err := r.mapper.deliver(ctx, translation, payload)
	if err != nil {
		r.quarantiner.Quarantine(ctx, reason(model.QuarantineUnable, model.Ingress, report.Type,
			errors.Wrap(err, "map the candidate's payload").Error()))
		r.handled.Count(model.Route(report.Type)) //nolint:typeboundary // Routes are event types.
		return r.unshadowed()
	}
	started := r.runs.start(ctx, report.Type, delivery{Type: candidateType, Payload: mapped, Attributes: report.Attributes},
		r.rules.ignoredResults(report.Type))
	if id, ok := started.Get(); ok {
		return id
	}
	return r.unshadowed()
}

// unshadowed returns the run ID of a handled event that the candidate never runs.
func (r *referenceService) unshadowed() engine.RequestID {
	id, finish := r.handled.Unmirrored()
	r.runs.unshadow(id, finish)
	return id
}

// shadows reports whether the migration state and the candidate let a handled event reach the
// candidate. A type no node lists quarantines the candidate, because the state is incomplete.
func (r *referenceService) shadows(ctx context.Context, eventType string) bool {
	if types, ok := r.migration.Get(); ok {
		listed, found := types[eventType]
		if !found {
			r.quarantiner.Quarantine(ctx, reason(model.QuarantineUnlisted, model.Ingress, eventType,
				"event type "+eventType+" is in no node of the migration state"))
			return false
		}
		if !listed.migrated {
			return false
		}
	}
	return !r.quarantineStatus().Ok()
}

// record reports a trigger to egress in the candidate's terms, so the candidate's trigger in
// the same request pairs with it. Nothing replays it, so it has no response.
func (r *referenceService) record(ctx context.Context, id engine.RequestID, eventType string, payload schema.Value) error {
	route := r.rules.route(eventType)
	rule := r.rules.deciding(selection{Direction: model.Egress, Side: model.Reference, EventType: eventType})
	if _, ignored := rule.Action.(rules.ActionIgnore); ignored {
		r.triggered.Count(route)
		return nil
	}
	if rule.Optional {
		ctx = engine.WithOptionalRequest(ctx)
	}
	saved := &referenceTrigger{}
	decision, err := r.recorder.ProcessRequest(ctx, Some(id), route, None[string](), func(ctx context.Context) (schema.Value, error) {
		prepared, err := r.mapper.trigger(ctx, model.Reference, eventType, payload)
		saved.Payload = prepared.Payload
		return prepared.Identity, err
	})
	if err != nil {
		return errors.Wrap(err, "record reference trigger")
	}
	forward, ok := decision.(engine.DecisionForward)
	if !ok {
		return errors.Errorf("egress answered a reference trigger with %T", decision)
	}
	r.recorder.ProcessResponse(ctx, forward.Exchange, engine.Response{Raw: saved, Decode: undecoded})
	return nil
}

// result gives the run the reference's result.
func (r *referenceService) result(writer http.ResponseWriter, request *http.Request) {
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
	writeResultError(writer, r.runs.referenceResult(request.Context(), id, value))
}

// referenceTrigger is what egress replays for the candidate's trigger: the reference's payload,
// which a compare rule checks. The payload is set before egress offers the trigger to a candidate.
type referenceTrigger struct {
	Payload schema.Value
}

// Release frees nothing.
func (*referenceTrigger) Release() {}

// undecoded is the content of a reference trigger. No replacement reads triggers, so egress
// never decodes them.
func undecoded(context.Context) engine.Content {
	return engine.Content{Failure: Some(errors.New("event triggers have no response"))}
}
