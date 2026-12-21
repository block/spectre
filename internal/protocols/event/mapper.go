package event

import (
	"context"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"github.com/grafana/sobek"

	"github.com/block/spectre/internal/comparison"
	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/comparison/rules"
	"github.com/block/spectre/internal/engine"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols/event/script"
	"github.com/block/spectre/internal/schema"
)

// ignoredResult explains why a run result is never compared.
const ignoredResult = "the rule does not compare run results"

// mapper resolves events and run results by the rules, and runs the rules' functions.
type mapper struct {
	scripts *comparison.Scripts
	handle  script.Handle
	schema  *schema.Schema
	rules   eventRules
}

func newMapper(scripts *comparison.Scripts, handle script.Handle, loaded *schema.Schema, declared eventRules) *mapper {
	return &mapper{scripts: scripts, handle: handle, schema: loaded, rules: declared}
}

// run calls fn with a direction's rule functions in a fresh evaluator, which it skips when the
// direction's rules call none.
func (m *mapper) run(ctx context.Context, direction model.Direction, fn func(callbacks rules.Callbacks) error) error {
	if !m.rules.scripted(direction) {
		var none rules.Callbacks
		return fn(none)
	}
	return errors.WithStack(m.scripts.Evaluate(ctx, func(evaluator *javascript.Evaluator) error {
		callbacks := m.handle.Instance(evaluator)
		if direction == model.Ingress {
			return fn(callbacks.Ingress)
		}
		return fn(callbacks.Egress)
	}))
}

// typed checks a value as typeName.
func (m *mapper) typed(value schema.Value, typeName schema.TypeRef) (schema.Value, error) {
	declared, err := m.schema.Type(typeName)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	checked, err := schema.As(declared, value)
	return checked, errors.Wrapf(err, "decode %s", typeName)
}

// typedAs checks a value as the type a rule was declared with, if it has one.
func (m *mapper) typedAs(types []schema.TypeRef, value schema.Value) (schema.Value, error) {
	if len(types) == 0 {
		return value, nil
	}
	return m.typed(value, types[0])
}

// codec checks the values that functions take as the type read, and what they return as write.
func (m *mapper) codec(read, write schema.TypeRef) rules.Codec[schema.Value] {
	return rules.Codec[schema.Value]{
		Value: func(scope *javascript.Scope, payload schema.Value) (sobek.Value, error) {
			checked, err := m.typed(payload, read)
			if err != nil {
				return nil, err
			}
			return errors.WithStack2(scope.Value(checked))
		},
		Read: func(scope *javascript.Scope, value sobek.Value) (schema.Value, error) {
			result, err := scope.Read(value)
			if err != nil {
				return nil, errors.WithStack(err)
			}
			return m.typed(result, write)
		},
	}
}

// resolve applies the map rules that select a payload from side, and finds the rule that decides.
func (m *mapper) resolve(callbacks rules.Callbacks, chosen selection, payload schema.Value) (rules.Resolved[script.Selector, schema.Value], error) {
	selects := m.rules.selects(chosen)
	resolver := rules.Resolver[script.Selector, schema.Value]{
		Selects: func(selector script.Selector, _ schema.Value) bool { return selects(selector) },
		Mapping: func(action rules.ActionMap, side model.Side, payload schema.Value) (schema.Value, error) {
			read, write := action.Types[0], action.Types[1]
			if side == model.Candidate {
				read = write
			}
			return callbacks.Map(action.Callback, m.codec(read, write), side, payload)
		},
	}
	resolved, err := resolver.Resolve(m.rules.of(chosen.Direction), chosen.Side, payload)
	return resolved, errors.WithStack(err)
}

// pair says what the deciding rule of resolved makes of its payload.
func (m *mapper) pair(callbacks rules.Callbacks, resolved rules.Resolved[script.Selector, schema.Value]) (pairing, error) {
	paired := pairing{Action: resolved.Action(), Optional: resolved.Optional()}
	switch action := paired.Action.(type) {
	case rules.ActionMatch:
		typed, err := m.typedAs(action.Types, resolved.Payload)
		if err != nil {
			return pairing{}, err
		}
		paired.Payload, paired.Identity = typed, typed
		if normalise, ok := action.Normalise.Get(); ok {
			paired.Identity, err = callbacks.Normalise(normalise, m.codec(action.Types[0], action.Types[0]), typed)
		}
		return paired, errors.WithStack(err)
	case rules.ActionCompare:
		typed, err := m.typedAs(action.Types, resolved.Payload)
		if err != nil {
			return pairing{}, err
		}
		// Compare rules pair by the type alone, so every payload has the same identity.
		paired.Payload = typed
		paired.Identity, err = schema.Decode(schema.UnknownType{}, []byte("null"))
		return paired, errors.WithStack(err)
	case rules.ActionIgnore:
		return paired, nil
	case rules.ActionMap, rules.ActionCombine, rules.ActionSplit:
	}
	return pairing{}, errors.Errorf("event rule has an unexpected action %T", paired.Action)
}

// trigger is what the rules make of a trigger's payload from side.
func (m *mapper) trigger(ctx context.Context, side model.Side, eventType string, payload schema.Value) (pairing, error) {
	var paired pairing
	err := m.run(ctx, model.Egress, func(callbacks rules.Callbacks) error {
		resolved, err := m.resolve(callbacks, selection{Direction: model.Egress, Side: side, EventType: eventType}, payload)
		if err != nil {
			return err
		}
		paired, err = m.pair(callbacks, resolved)
		return err
	})
	return paired, err
}

// accepts reports whether a compare rule's function accepts the candidate's payload as the reference's.
func (m *mapper) accepts(callbacks rules.Callbacks, action rules.ActionCompare, reference, candidate schema.Value) (bool, error) {
	check, ok := action.Callback.Get()
	if !ok || len(action.Types) == 0 {
		return false, errors.New("compare rule has no function")
	}
	return errors.WithStack2(callbacks.Compare(check, m.codec(action.Types[0], action.Types[0]), reference, candidate))
}

// acceptsTrigger reports whether a compare rule accepts the candidate's trigger as the reference's.
func (m *mapper) acceptsTrigger(ctx context.Context, action rules.ActionCompare, reference, candidate schema.Value) (accepted bool, err error) {
	err = m.run(ctx, model.Egress, func(callbacks rules.Callbacks) error {
		accepted, err = m.accepts(callbacks, action, reference, candidate)
		return err
	})
	return accepted, err
}

// deliver is the payload that the candidate receives of a run, in its terms.
func (m *mapper) deliver(ctx context.Context, translation Option[script.Translation], payload schema.Value) (schema.Value, error) {
	translate, ok := translation.Get()
	if !ok {
		return payload, nil
	}
	var delivered schema.Value
	err := m.run(ctx, model.Ingress, func(callbacks rules.Callbacks) error {
		function, scope, err := callbacks.Function(script.TranslateFunction, translate.Callback)
		if err != nil {
			return errors.WithStack(err)
		}
		from, err := m.typed(payload, translate.From)
		if err != nil {
			return err
		}
		translated, err := scope.Call(function, from)
		if err != nil {
			return errors.Wrapf(err, "translate %s to %s", translate.From, translate.To)
		}
		result, returned := translated.Get()
		if !returned {
			return errors.Errorf("JavaScript function translating %s to %s returned undefined", translate.From, translate.To)
		}
		delivered, err = m.typed(result, translate.To)
		return err
	})
	return delivered, err
}

// referenceResult is the content of the reference's run result as ingress compares it.
func (m *mapper) referenceResult(ctx context.Context, eventType string, result schema.Value) engine.Content {
	var content engine.Content
	err := m.run(ctx, model.Ingress, func(callbacks rules.Callbacks) error {
		paired, err := m.resolvePair(callbacks, selection{Direction: model.Ingress, Side: model.Reference, EventType: eventType}, result)
		content = paired.content()
		return err
	})
	return failed(content, err)
}

// candidateResult is the content of the candidate's run result as ingress compares it. A compare
// rule checks it against the reference's result, and the result reports false when the check fails.
func (m *mapper) candidateResult(ctx context.Context, eventType string, reference, result schema.Value) (content engine.Content, accepted bool) {
	accepted = true
	err := m.run(ctx, model.Ingress, func(callbacks rules.Callbacks) error {
		paired, err := m.resolvePair(callbacks, selection{Direction: model.Ingress, Side: model.Candidate, EventType: eventType}, result)
		content = paired.content()
		if err != nil {
			return err
		}
		compare, compares := paired.Action.(rules.ActionCompare)
		if !compares {
			return nil
		}
		expected, err := m.resolvePair(callbacks, selection{Direction: model.Ingress, Side: model.Reference, EventType: eventType}, reference)
		if err != nil {
			return err
		}
		accepted, err = m.accepts(callbacks, compare, expected.Payload, paired.Payload)
		return err
	})
	return failed(content, err), accepted
}

func (m *mapper) resolvePair(callbacks rules.Callbacks, chosen selection, result schema.Value) (pairing, error) {
	resolved, err := m.resolve(callbacks, chosen, result)
	if err != nil {
		return pairing{}, err
	}
	return m.pair(callbacks, resolved)
}

// failed is the content of a result that could not be read, if err says so.
func failed(content engine.Content, err error) engine.Content {
	if err != nil {
		return engine.Content{Failure: Some(err)}
	}
	return content
}
