package message

import (
	"context"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/comparison/rules"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols/http/route"
	"github.com/block/spectre/internal/protocols/http/script"
	"github.com/block/spectre/internal/schema"
)

// ResolvedRequest is what the rules make of one dependency request.
type ResolvedRequest struct {
	// Rule is the rule that decides the request, if any does.
	Rule Option[script.EgressRule]
	// Payload is the request once map rules mapped it, and is absent when the request is ignored.
	Payload Option[schema.Value]
	// Paired is what pairs the request: its payload after the rule's normalise function, or the
	// same for every request of a compare rule. It is absent when the request is ignored.
	Paired Option[schema.Value]
}

// RequestPlan resolves the dependency requests that one method, host and path select. The rules
// that select them are known before any body is read.
type RequestPlan struct {
	decoder  *Decoder
	selected []route.Selected
	// rpc decodes a request that no rule decides as its RPC method's input, and otherwise it
	// pairs by its exact path, query, and body.
	rpc         bool
	unsupported Option[string]
}

func newRequestPlan(decoder *Decoder, selected []route.Selected, rpc bool, unsupported Option[string]) RequestPlan {
	return RequestPlan{decoder: decoder, selected: selected, rpc: rpc, unsupported: unsupported}
}

// Route is the pattern of the rule that decides the requests, or else of the first map rule that
// selects them. It is absent for requests that no rule selects.
func (p RequestPlan) Route() Option[model.Route] {
	if rule, decided := p.Rule().Get(); decided {
		return Some(model.Route(rule.Selector.Pattern))
	}
	if len(p.selected) > 0 {
		return Some(model.Route(p.selected[0].Rule.Selector.Pattern))
	}
	return None[model.Route]()
}

// Rule is the rule that decides the requests, if any does.
func (p RequestPlan) Rule() Option[script.EgressRule] {
	for _, selection := range p.selected {
		if _, maps := selection.Rule.Action.(rules.ActionMap); !maps {
			return Some(selection.Rule)
		}
	}
	return None[script.EgressRule]()
}

// Optional reports whether the candidate may leave out the reference's requests: whether any rule up
// to the one that decides them says so.
func (p RequestPlan) Optional() bool {
	for _, selection := range p.selected {
		if selection.Rule.Optional {
			return true
		}
		if _, maps := selection.Rule.Action.(rules.ActionMap); !maps {
			return false
		}
	}
	return false
}

// Unsupported is why the requests cannot be paired, if SPECTRE does not support pairing them.
func (p RequestPlan) Unsupported() Option[string] {
	return p.unsupported
}

// Digests reports whether side's requests pair by their body's digest, so the body must be
// hashed whole rather than captured.
func (p RequestPlan) Digests(side model.Side) bool {
	if len(p.selected) == 0 {
		return !p.rpc
	}
	name, decodes := requestTypeOf(p.selected[0].Rule.Action, side).Get()
	return decodes && name == javascript.BytesTypeName
}

// requestTypeOf is the type name that a request is decoded as when action is the first rule selecting it.
func requestTypeOf(action rules.Action, side model.Side) Option[schema.TypeRef] {
	switch action := action.(type) {
	case rules.ActionMap:
		if side == model.Candidate {
			return Some(action.Types[1])
		}
		return Some(action.Types[0])
	case rules.ActionMatch:
		return Some(action.Types[0])
	case rules.ActionCompare:
		return Some(action.Types[0])
	case rules.ActionCombine:
		return Some(action.UsingTypes[0])
	case rules.ActionSplit:
		return Some(action.UsingTypes[0])
	case rules.ActionIgnore:
	}
	return None[schema.TypeRef]()
}

// Resolve applies the rules to a request from side. A map rule's function that fails is an error.
func (p RequestPlan) Resolve(ctx context.Context, side model.Side, request Request) (ResolvedRequest, error) {
	if reason, unsupported := p.unsupported.Get(); unsupported {
		return ResolvedRequest{}, errors.New(reason)
	}
	selected := make([]rules.Rule[script.EgressSelector], 0, len(p.selected))
	for _, selection := range p.selected {
		selected = append(selected, selection.Rule)
	}
	var resolved ResolvedRequest
	resolve := func(callbacks rules.Callbacks) (err error) {
		resolved, err = p.resolve(callbacks, side, request)
		return err
	}
	if !rules.Scripted(selected) {
		var unscripted rules.Callbacks
		return resolved, resolve(unscripted)
	}
	return resolved, p.decoder.runEgress(ctx, resolve)
}

func (p RequestPlan) resolve(callbacks rules.Callbacks, side model.Side, request Request) (ResolvedRequest, error) {
	resolution := newRequestResolution(p.decoder, p.unruled(), callbacks, side, request)
	for _, selection := range p.selected {
		decided, err := resolution.apply(selection)
		if err != nil {
			return ResolvedRequest{}, err
		}
		if resolved, ok := decided.Get(); ok {
			return resolved, nil
		}
	}
	return resolution.unruled()
}

// requestResolution is a request being resolved by the rules that select it, in order.
type requestResolution struct {
	decoder *Decoder
	// unruledAs is the type that the request decodes as when every selected rule leaves it undecided.
	unruledAs Option[schema.TypeRef]
	callbacks rules.Callbacks
	side      model.Side
	request   Request
	// payload is the request once decoded or mapped, and is absent until a rule needs it.
	payload Option[schema.Value]
}

func newRequestResolution(decoder *Decoder, unruledAs Option[schema.TypeRef], callbacks rules.Callbacks, side model.Side, request Request) *requestResolution {
	return &requestResolution{decoder: decoder, unruledAs: unruledAs, callbacks: callbacks, side: side, request: request}
}

// apply applies one selected rule. A map rule leaves the request undecided, for the rules after it.
func (r *requestResolution) apply(selection route.Selected) (Option[ResolvedRequest], error) {
	rule := selection.Rule
	if _, ignored := rule.Action.(rules.ActionIgnore); ignored {
		return Some(ResolvedRequest{Rule: Some(rule)}), nil
	}
	current, err := r.decode(selection)
	if err != nil {
		return None[ResolvedRequest](), err
	}
	decoder := r.decoder
	switch action := rule.Action.(type) {
	case rules.ActionMap:
		mapped, err := r.callbacks.Map(action.Callback, decoder.requestCodec(action.Types[1]), r.side, current)
		r.payload = Some(mapped)
		return None[ResolvedRequest](), errors.Wrapf(err, "map request with %s", rule.Selector)
	case rules.ActionMatch:
		paired, err := r.normalise(rule, action, current)
		return Some(ResolvedRequest{Rule: Some(rule), Payload: Some(current), Paired: Some(paired)}), err
	case rules.ActionCompare:
		return Some(ResolvedRequest{Rule: Some(rule), Payload: Some(current), Paired: Some(schema.NewNull())}), nil
	case rules.ActionCombine, rules.ActionSplit:
		return Some(ResolvedRequest{Rule: Some(rule), Payload: Some(current), Paired: Some(current)}), nil
	case rules.ActionIgnore:
	}
	return None[ResolvedRequest](), nil
}

// decode decodes the request as the type that a selected rule reads it as, unless a map rule has
// produced a payload already.
func (r *requestResolution) decode(selection route.Selected) (schema.Value, error) {
	if decoded, ok := r.payload.Get(); ok {
		return decoded, nil
	}
	name := requestName(requestTypeOf(selection.Rule.Action, r.side))
	decoded, err := r.decoder.decodeRequestAs(r.request, name, selection.Wildcards)
	r.payload = Some(decoded)
	return decoded, err
}

// normalise is what a match rule's normalise function makes of the request, which is the request
// itself when the rule has none.
func (r *requestResolution) normalise(rule script.EgressRule, action rules.ActionMatch, current schema.Value) (schema.Value, error) {
	normalise, normalises := action.Normalise.Get()
	if !normalises {
		return current, nil
	}
	paired, err := r.callbacks.Normalise(normalise, r.decoder.requestCodec(action.Types[0]), current)
	return paired, errors.Wrapf(err, "normalise request with %s", rule.Selector)
}

// unruled is what the rules make of a request after every selected rule left it undecided: its mapped
// payload, or else the request decoded as the type that requests no rule selects have.
func (r *requestResolution) unruled() (ResolvedRequest, error) {
	current, mapped := r.payload.Get()
	if !mapped {
		var err error
		if current, err = r.decoder.decodeRequestAs(r.request, r.unruledAs, nil); err != nil {
			return ResolvedRequest{}, err
		}
	}
	return ResolvedRequest{Payload: Some(current), Paired: Some(current)}, nil
}

// unruled is the type that a request no rule selects decodes as, which is none for an RPC method's input.
func (p RequestPlan) unruled() Option[schema.TypeRef] {
	if p.rpc {
		return None[schema.TypeRef]()
	}
	return Some[schema.TypeRef](script.BytesRequest)
}

// requestName is the schema type that a request decodes as, for the type name a script gave.
func requestName(name Option[schema.TypeRef]) Option[schema.TypeRef] {
	if declared, ok := name.Get(); ok {
		return Some(requestTypeName(declared))
	}
	return name
}
