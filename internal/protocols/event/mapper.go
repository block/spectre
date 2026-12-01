package event

import (
	"context"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/comparison"
	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/protocols/event/script"
	"github.com/block/spectre/internal/schema"
)

// mapper types event payloads and results, and runs the scripts' mapping functions.
type mapper struct {
	scripts *comparison.Scripts
	handle  script.Handle
	schema  *schema.Schema
}

func newMapper(scripts *comparison.Scripts, handle script.Handle, loaded *schema.Schema) *mapper {
	return &mapper{scripts: scripts, handle: handle, schema: loaded}
}

// typed checks a value as typeName, or leaves it untyped without one.
func (m *mapper) typed(value schema.Value, typeName Option[schema.TypeRef]) (schema.Value, error) {
	name, ok := typeName.Get()
	if !ok {
		return value, nil
	}
	declared, err := m.schema.Type(name)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	checked, err := schema.As(declared, value)
	return checked, errors.Wrapf(err, "decode %s", name)
}

// mapValue runs a mapping function in a fresh evaluator.
func (m *mapper) mapValue(ctx context.Context, mapping script.Mapping, value schema.Value) (schema.Value, error) {
	var mapped schema.Value
	err := m.scripts.Evaluate(ctx, func(evaluator *javascript.Evaluator) error {
		var mapErr error
		mapped, mapErr = m.handle.Instance(evaluator).Map(mapping, value)
		return errors.WithStack(mapErr)
	})
	return mapped, errors.WithStack(err)
}

// reference is a reference value in the candidate's terms, typed as it compares.
func (m *mapper) reference(ctx context.Context, comparison script.Comparison, value schema.Value) (schema.Value, error) {
	if mapping, maps := comparison.Map.Get(); maps {
		return m.mapValue(ctx, mapping, value)
	}
	return m.typed(value, Some(comparison.Compared))
}

// referenceResult is the reference's run result in the candidate's terms. Without a declared
// comparison, it is JSON of any shape.
func (m *mapper) referenceResult(ctx context.Context, comparison Option[script.Comparison], value schema.Value) (schema.Value, error) {
	if declared, ok := comparison.Get(); ok {
		return m.reference(ctx, declared, value)
	}
	return value, nil
}

// candidateResult is the candidate's run result, typed as it compares.
func (m *mapper) candidateResult(comparison Option[script.Comparison], value schema.Value) (schema.Value, error) {
	if declared, ok := comparison.Get(); ok {
		return m.typed(value, Some(declared.Compared))
	}
	return value, nil
}
