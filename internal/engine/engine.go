package engine

import (
	"context"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"go.jetify.com/typeid"

	"github.com/block/spectre/internal/comparison"
	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/schema"
)

// Engine owns the in-flight state that every Acceptor shares.
type Engine struct {
	schema   *schema.Schema
	scripts  *comparison.Scripts
	ingress  *ingressPairs
	egress   *egressQueue
	requests Option[RequestCounter]
	// unmirrored names the requests that reach no candidate, whose egress calls pass through.
	unmirrored *unmirroredRequests
}

// NewEngine loads the scripts it compares and replays with, checked against the bindings' script API. Each direction
// quarantines through its own quarantiner, only ingress counts calls, and requests counts every acceptor's requests.
func NewEngine(
	ctx context.Context,
	config Config,
	bindings []javascript.Binding,
	ingress, egress Quarantiner,
	calls Option[CallCounter],
	requests Option[RequestCounter],
) (*Engine, error) {
	if ingress == nil || egress == nil {
		return nil, errors.New("quarantiner is required")
	}
	if err := config.Validate(); err != nil {
		return nil, err
	}
	scripts, err := comparison.New(ctx, config.Comparison, bindings)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	unmirrored := newUnmirroredRequests(config.MatchWindow)
	return &Engine{
		schema:     scripts.Schema(),
		scripts:    scripts,
		ingress:    newIngressPairs(scripts, ingress, calls),
		egress:     newEgressQueue(scripts, config.MatchWindow, egress, unmirrored),
		requests:   requests,
		unmirrored: unmirrored,
	}, nil
}

// Scripts returns the scripts that the engine compares with.
func (e *Engine) Scripts() *comparison.Scripts {
	return e.scripts
}

// Schema returns the types that servers decode messages as.
func (e *Engine) Schema() *schema.Schema {
	return e.schema
}

// EgressSourceResponse returns the type to decode an egress endpoint's reference
// responses as, when replacements read them. Other egress responses are only replayed.
func (e *Engine) EgressSourceResponse(protocol model.Protocol, route model.Route) Option[schema.TypeRef] {
	return e.egress.sourceResponse(protocol, route)
}

// IngressReference returns the acceptor for requests to the reference service.
func (e *Engine) IngressReference(protocol model.Protocol) Acceptor {
	return e.counted(newIngressReference(e.ingress, protocol), model.Ingress, model.Reference, protocol)
}

// IngressCandidate returns the acceptor for mirrored requests to the candidate service.
func (e *Engine) IngressCandidate(protocol model.Protocol) Acceptor {
	return e.counted(newIngressCandidate(e.ingress, protocol), model.Ingress, model.Candidate, protocol)
}

// EgressReference returns the acceptor for the reference's dependency requests.
func (e *Engine) EgressReference(protocol model.Protocol) Acceptor {
	return e.counted(newEgressReference(e.egress, protocol), model.Egress, model.Reference, protocol)
}

// EgressCandidate returns the acceptor for the candidate's dependency requests.
func (e *Engine) EgressCandidate(protocol model.Protocol) Acceptor {
	return e.counted(newEgressCandidate(e.egress, protocol), model.Egress, model.Candidate, protocol)
}

// Bypassed returns what counts protocol's reference requests in direction that skip the engine.
func (e *Engine) Bypassed(direction model.Direction, protocol model.Protocol) Bypassed {
	return newBypassed(e.requests, direction, protocol, e.unmirrored.start)
}

// Shutdown waits for background work on requests that have already been forwarded.
func (e *Engine) Shutdown(ctx context.Context) error {
	return errors.WithStack(e.egress.shutdown(ctx))
}

// counted counts each request acceptor receives when the engine counts requests.
func (e *Engine) counted(acceptor Acceptor, direction model.Direction, side model.Side, protocol model.Protocol) Acceptor {
	requests, ok := e.requests.Get()
	if !ok {
		return acceptor
	}
	return newCountingAcceptor(acceptor, requests, direction, side, protocol)
}

func newExchange() Exchange {
	return typeid.Must(typeid.New[Exchange]())
}

func newRequestID() RequestID {
	return typeid.Must(typeid.New[RequestID]())
}
