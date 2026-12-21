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
	rules    []script.EgressRule
	// rpc decodes a request that no rule decides as its RPC method's input, and otherwise it
	// pairs by its exact path, query, and body.
	rpc         bool
	unsupported Option[string]
}

func newRequestPlan(decoder *Decoder, selected []route.Selected, rpc bool, unsupported Option[string]) RequestPlan {
	chosen := make([]script.EgressRule, 0, len(selected))
	for _, selection := range selected {
		chosen = append(chosen, selection.Rule)
	}
	return RequestPlan{decoder: decoder, selected: selected, rules: chosen, rpc: rpc, unsupported: unsupported}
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
	case rules.ActionIgnore, rules.ActionSplit:
	}
	return None[schema.TypeRef]()
}

// Resolve applies the rules to a request from side. A map rule's function that fails is an error.
func (p RequestPlan) Resolve(ctx context.Context, side model.Side, request Request) (ResolvedRequest, error) {
	if reason, unsupported := p.unsupported.Get(); unsupported {
		return ResolvedRequest{}, errors.New(reason)
	}
	if len(p.rules) > 0 {
		if _, ignored := p.rules[0].Action.(rules.ActionIgnore); ignored {
			return ResolvedRequest{Rule: Some(p.rules[0])}, nil
		}
	}
	payload, err := p.decode(side, request)
	if err != nil {
		return ResolvedRequest{}, err
	}
	var resolved ResolvedRequest
	err = p.decoder.runEgress(ctx, rules.Scripted(p.rules), func(callbacks rules.Callbacks) (err error) {
		resolved, err = p.resolve(callbacks, side, payload)
		return err
	})
	return resolved, err
}

// decode decodes the request as the type that the first selected rule reads it as. The rules after
// it, if the first maps, read what it maps.
func (p RequestPlan) decode(side model.Side, request Request) (schema.Value, error) {
	if len(p.selected) == 0 {
		return p.decoder.decodeRequestAs(request, p.unruled(), nil)
	}
	first := p.selected[0]
	name, decodes := requestTypeOf(first.Rule.Action, side).Get()
	if !decodes {
		return nil, errors.Errorf("rule %s has an unknown action", first.Rule.Selector)
	}
	return p.decoder.decodeRequestAs(request, Some(requestTypeName(name)), first.Wildcards)
}

// resolve maps the decoded request by the rules, and says what pairs it.
func (p RequestPlan) resolve(callbacks rules.Callbacks, side model.Side, payload schema.Value) (ResolvedRequest, error) {
	resolver := rules.Resolver[script.EgressSelector, schema.Value]{
		// Route matching has selected the rules already.
		Selects: func(script.EgressSelector, schema.Value) bool { return true },
		Mapping: func(action rules.ActionMap, side model.Side, payload schema.Value) (schema.Value, error) {
			mapped, err := callbacks.Map(action.Callback, p.decoder.requestCodec(action.Types[1]), side, payload)
			return mapped, errors.Wrap(err, "map request")
		},
	}
	decided, err := resolver.Resolve(p.rules, side, payload)
	if err != nil {
		return ResolvedRequest{}, errors.WithStack(err)
	}
	current := decided.Payload
	// Requests that no rule decides pair as a match rule does.
	switch action := decided.Action().(type) {
	case rules.ActionIgnore:
		return ResolvedRequest{Rule: decided.Rule}, nil
	case rules.ActionMatch:
		deciding, _ := decided.Rule.Get()
		paired, err := p.decoder.normalise(callbacks, deciding.Selector, action, current)
		return ResolvedRequest{Rule: decided.Rule, Payload: Some(current), Paired: Some(paired)}, err
	case rules.ActionCompare:
		return ResolvedRequest{Rule: decided.Rule, Payload: Some(current), Paired: Some(schema.NewNull())}, nil
	case rules.ActionMap, rules.ActionCombine, rules.ActionSplit:
	}
	return ResolvedRequest{Rule: decided.Rule, Payload: Some(current), Paired: Some(current)}, nil
}

// unruled is the type that a request no rule selects decodes as, which is none for an RPC method's input.
func (p RequestPlan) unruled() Option[schema.TypeRef] {
	if p.rpc {
		return None[schema.TypeRef]()
	}
	return Some[schema.TypeRef](script.BytesRequest)
}
