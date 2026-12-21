package rules

import (
	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/model"
)

// Execution supplies a protocol's payload operations to a plan. Prepare validates the deciding
// action's payload; Normalise builds a match identity without changing the compared payload.
type Execution[S, P any] struct {
	Selects   func(selector S, payload P) (bool, error)
	Map       func(action ActionMap, side model.Side, payload P) (P, error)
	Prepare   Option[func(action Action, payload P) (P, error)]
	Normalise Option[func(action ActionMatch, payload P) (P, error)]
}

func (e Execution[S, P]) finish(rule Option[Rule[S]], payload P) (Resolved[S, P], error) {
	resolved := Resolved[S, P]{Rule: rule, Payload: payload, Identity: payload}
	if _, ignored := resolved.Action().(ActionIgnore); ignored {
		return resolved, nil
	}
	if prepare, ok := e.Prepare.Get(); ok {
		prepared, err := prepare(resolved.Action(), payload)
		if err != nil {
			return Resolved[S, P]{}, err
		}
		resolved.Payload, resolved.Identity = prepared, prepared
	}
	match, matches := resolved.Action().(ActionMatch)
	if !matches || !match.Normalise.Ok() {
		return resolved, nil
	}
	normalise, ok := e.Normalise.Get()
	if !ok {
		return Resolved[S, P]{}, errors.New("match rule has no normalisation operation")
	}
	identity, err := normalise(match, resolved.Payload)
	resolved.Identity = identity
	return resolved, errors.WithStack(err)
}
