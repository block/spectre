package event

import (
	"context"
	"net/http"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/engine"
	"github.com/block/spectre/internal/httpservice"
	"github.com/block/spectre/internal/httpservice/health"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols"
	"github.com/block/spectre/internal/protocols/event/script"
	"github.com/block/spectre/internal/proxy"
	"github.com/block/spectre/internal/schema"
)

// Server serves events on the reference's and the candidate's listeners. Each shadowed run is
// an ingress request, and each trigger an egress call.
type Server struct {
	reference http.Handler
	candidate *candidateService
	runs      *runs
	healths   []*health.Handler
}

// New builds the event server from what scripts declared through the handle.
//
//nolint:narrowdeps // Package constructors take the whole parsed config.
func New(config Config, handle script.Handle, runtime protocols.Runtime, ingress, egress protocols.Side) (*Server, error) {
	if runtime.Scripts == nil || runtime.Schema == nil {
		return nil, errors.New("events need scripts and a schema")
	}
	for _, side := range []protocols.Side{ingress, egress} {
		if side.Candidates == nil || side.Quarantiner == nil || side.Health == nil {
			return nil, errors.New("events need candidates, a quarantiner and health on both sides")
		}
	}
	declared := handle.Declared(runtime.Scripts.Program())
	if err := checkMappings(runtime.Schema, declared); err != nil {
		return nil, err
	}
	mapper := newMapper(runtime.Scripts, handle, runtime.Schema)
	declaredRules := newRules(declared)
	shadowed := newRuns(mapper, ingress, config.RunTimeout, config.RunQueue)
	return &Server{
		reference: newReferenceService(mapper, declaredRules, stateTypes(ingress.Nodes), ingress.Quarantiner,
			egress.Reference, ingress.Bypassed, egress.Bypassed, []*proxy.Candidates{ingress.Candidates, egress.Candidates},
			shadowed).handler(),
		candidate: newCandidateService(mapper, declaredRules, ingress.Candidates, ingress.Quarantiner, egress, shadowed),
		runs:      shadowed,
		healths:   []*health.Handler{ingress.Health, egress.Health},
	}, nil
}

// checkMappings fails startup for a mapping whose types the schema lacks.
func checkMappings(loaded *schema.Schema, declared script.Declarations) error {
	mappings := []Option[script.Mapping]{}
	for _, handled := range declared.Handled {
		mappings = append(mappings, handled.Payload.Map)
		if result, ok := handled.Result.Get(); ok {
			mappings = append(mappings, result.Map)
		}
	}
	for _, event := range declared.Triggered {
		mappings = append(mappings, event.Payload.Map)
	}
	for _, declaredMapping := range mappings {
		mapping, ok := declaredMapping.Get()
		if !ok {
			continue
		}
		for _, typeName := range []schema.TypeRef{mapping.From, mapping.To} {
			if _, err := loaded.Type(typeName); err != nil {
				return errors.Wrap(err, "resolve event mapping")
			}
		}
	}
	return nil
}

// Serve serves both listeners until the context is cancelled, then ends the runs and triggers
// still pairing. The mirror stops candidate work first, which ends the candidate's run streams.
func (s *Server) Serve(ctx context.Context, listeners protocols.Listeners) error {
	reference, candidate := listeners.Streams[ReferenceListener], listeners.Streams[CandidateListener]
	if reference == nil || candidate == nil {
		return errors.New("event listeners are not open")
	}
	bindings := []httpservice.Binding{
		httpservice.NewBinding(reference, s.reference),
		httpservice.NewBinding(candidate, s.candidate.handler()),
	}
	lifecycle := httpservice.NewLifecycle(func(context.Context) {
		for _, handler := range s.healths {
			handler.SetReady(true)
		}
	}, func() {}, func(context.Context) error { return nil })
	err := httpservice.Serve(ctx, httpservice.NewServeConfig(), bindings, lifecycle)
	s.runs.stop()
	s.candidate.waitForTriggers()
	return errors.Wrap(err, "serve events")
}

// writeResultError answers a run result, with 204 once the run has it.
func writeResultError(writer http.ResponseWriter, err error) {
	switch {
	case err == nil:
		writer.WriteHeader(http.StatusNoContent)
	case errors.Is(err, errRunUnknown):
		writeFailure(writer, http.StatusNotFound, err.Error())
	case errors.Is(err, errResultRepeated), errors.Is(err, errRunUndelivered):
		writeFailure(writer, http.StatusConflict, err.Error())
	default:
		writeFailure(writer, http.StatusInternalServerError, err.Error())
	}
}

// admit starts candidate work that the mirror can stop, returning the work's context and the
// function that ends it, unless candidate work is refused.
func admit(ctx context.Context, candidates *proxy.Candidates) (context.Context, func(), bool) {
	return begin(ctx, candidates, func(cancel context.CancelFunc) Option[*proxy.CandidateRun] {
		return candidates.Start(ctx, cancel)
	})
}

// subscribe starts a candidate's run stream as admit starts work, except that it never counts
// toward the candidate's in-flight limit.
func subscribe(ctx context.Context, candidates *proxy.Candidates) (context.Context, func(), bool) {
	return begin(ctx, candidates, candidates.Subscribe)
}

func begin(
	ctx context.Context, candidates *proxy.Candidates, start func(cancel context.CancelFunc) Option[*proxy.CandidateRun],
) (context.Context, func(), bool) {
	ctx, cancel := context.WithCancelCause(ctx)
	run, ok := start(func() { cancel(engine.ErrCandidateStopped) }).Get()
	if !ok {
		cancel(nil)
		return nil, nil, false
	}
	return ctx, func() {
		candidates.Finish(run)
		cancel(nil)
	}, true
}

// quarantined reports whether any direction has quarantined the candidate.
func quarantined(directions ...*proxy.Candidates) bool {
	for _, candidates := range directions {
		if candidates.QuarantineStatus().Ok() {
			return true
		}
	}
	return false
}

func reason(kind model.QuarantineKind, direction model.Direction, eventType string, detail string) model.QuarantineReason {
	return model.QuarantineReason{
		Kind:    kind,
		Traffic: Some(model.Traffic{Direction: direction, Protocol: script.Protocol, Route: model.Route(eventType)}),
		Detail:  detail,
	}
}
