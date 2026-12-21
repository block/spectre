package rules

import (
	"slices"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/model"
)

// Plan owns an ordered rule pipeline. Protocols supply selectors and payload operations;
// the plan owns mapping, terminal actions, normalisation, and default matching.
type Plan[S any] struct {
	rules []Rule[S]
}

// NewPlan takes a snapshot of declared rules for execution.
func NewPlan[S any](declared []Rule[S]) Plan[S] {
	return Plan[S]{rules: slices.Clone(declared)}
}

// Validate rejects rule combinations that have no shared meaning across protocols.
func (p Plan[S]) Validate() error {
	for _, rule := range p.rules {
		if _, maps := rule.Action.(ActionMap); maps && rule.Optional {
			return errors.Errorf("rule %v: optional() requires a deciding action such as match() or compare(), not map()", rule.Selector)
		}
	}
	return nil
}

// First selects the first stage before reading its payload, so transports can choose a codec
// or avoid capturing an ignored body. Execution selects subsequent stages after each map.
func (p Plan[S]) First(selects func(selector S) (bool, error)) (Option[Rule[S]], error) {
	for _, rule := range p.rules {
		selected, err := selects(rule.Selector)
		if err != nil {
			return None[Rule[S]](), err
		}
		if selected {
			return Some(rule), nil
		}
	}
	return None[Rule[S]](), nil
}

// Execute maps selected payloads, prepares the first deciding action, and normalises its identity.
// Selector and mapping failures stop execution before any later action can hide them.
func (p Plan[S]) Execute[P any](execution Execution[S, P], side model.Side, payload P) (Resolved[S, P], error) {
	for _, rule := range p.rules {
		selected, err := execution.Selects(rule.Selector, payload)
		if err != nil {
			return Resolved[S, P]{}, err
		}
		if !selected {
			continue
		}
		mapping, maps := rule.Action.(ActionMap)
		if !maps {
			return execution.finish(Some(rule), payload)
		}
		payload, err = execution.Map(mapping, side, payload)
		if err != nil {
			return Resolved[S, P]{}, err
		}
	}
	return execution.finish(None[Rule[S]](), payload)
}

// Scripted reports whether executing the plan may map or normalise payloads with script functions.
func (p Plan[S]) Scripted() bool {
	return slices.ContainsFunc(p.rules, func(rule Rule[S]) bool {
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
