package rules

import (
	"slices"

	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/model"
)

// Resolved is the rule that decides traffic, and its payload once map rules mapped it. Traffic that
// no rule decides has no rule, and behaves as a match rule.
type Resolved[S, P any] struct {
	Rule    Option[Rule[S]]
	Payload P
}

// Action is the deciding rule's action, or matching for traffic that no rule decides.
func (r Resolved[S, P]) Action() Action {
	if rule, ok := r.Rule.Get(); ok {
		return rule.Action
	}
	return ActionMatch{}
}

// Optional reports whether the deciding rule lets the candidate leave the traffic out.
func (r Resolved[S, P]) Optional() bool {
	rule, ok := r.Rule.Get()
	return ok && rule.Optional
}

// Resolver decides which rules select a payload, and maps it when a map rule does.
type Resolver[S, P any] struct {
	Selects func(selector S, payload P) bool
	Mapping func(action ActionMap, side model.Side, payload P) (P, error)
}

// Resolve applies the map rules that select a payload from side, then returns the first other rule
// that selects the result.
func (r Resolver[S, P]) Resolve(rules []Rule[S], side model.Side, payload P) (Resolved[S, P], error) {
	for _, rule := range rules {
		if !r.Selects(rule.Selector, payload) {
			continue
		}
		action, maps := rule.Action.(ActionMap)
		if !maps {
			return Resolved[S, P]{Rule: Some(rule), Payload: payload}, nil
		}
		mapped, err := r.Mapping(action, side, payload)
		if err != nil {
			return Resolved[S, P]{}, err
		}
		payload = mapped
	}
	return Resolved[S, P]{Payload: payload}, nil
}

// Scripted reports whether resolving traffic by the rules may call a rule's function, so callers
// can skip evaluating scripts when it does not.
func Scripted[S any](rules []Rule[S]) bool {
	return slices.ContainsFunc(rules, func(rule Rule[S]) bool {
		switch action := rule.Action.(type) {
		case ActionMap:
			return true
		case ActionMatch:
			return action.Normalise.Ok()
		case ActionCompare, ActionIgnore, ActionCombine, ActionSplit:
		}
		return false
	})
}
