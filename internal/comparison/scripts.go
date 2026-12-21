package comparison

import (
	"context"
	"crypto/sha256"
	"os"
	"time"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"

	comparisoninternal "github.com/block/spectre/internal/comparison/internal"
	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/schema"
)

// Scripts is one immutable set of normaliser scripts and the schema they were
// checked against. It is safe for concurrent use.
type Scripts struct {
	program *javascript.Program
	plan    *comparisoninternal.Plan
	timeout time.Duration
}

// New loads every script in the configured directory, type-checked against the bindings'
// script API.
func New(ctx context.Context, config Config, bindings []javascript.Binding) (*Scripts, error) {
	if err := config.Validate(); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(config.ScriptsDir)
	if err != nil {
		return nil, errors.Wrap(err, "open scripts directory")
	}
	defer root.Close() //nolint:errcheck // Module source is fully loaded before closing.
	program, err := javascript.NewProgram(ctx, config.ComparisonTimeout, os.DirFS(config.Schema.SchemaDir), root.FS(), config.Variables, bindings)
	if err != nil {
		return nil, errors.Wrap(err, "compile comparison scripts")
	}
	loaded := program.Schema()
	scripts := &Scripts{program: program, timeout: config.ComparisonTimeout}
	scripts.plan, err = comparisoninternal.NewPlan(loaded, program.Fields(), program.Messages())
	if err != nil {
		return nil, errors.Wrap(err, "prepare comparison plan")
	}
	return scripts, nil
}

// Schema returns the payload types the scripts were checked against.
func (s *Scripts) Schema() *schema.Schema {
	return s.program.Schema()
}

// Program returns what the scripts declared, which a binding's Handle reads its declarations from.
func (s *Scripts) Program() *javascript.Program {
	return s.program
}

// Evaluate runs function in a fresh evaluator. The comparison timeout limits the evaluator's start,
// and the time that bindings' callbacks run for, so function may wait without being interrupted.
func (s *Scripts) Evaluate(ctx context.Context, function func(evaluator *javascript.Evaluator) error) error {
	if err := ctx.Err(); err != nil {
		return errors.Wrap(err, "initialise JavaScript evaluator")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	limit := time.AfterFunc(s.timeout, cancel)
	evaluator, err := s.program.NewEvaluator(ctx)
	if !limit.Stop() && err == nil {
		evaluator.Close()
		err = context.DeadlineExceeded
	}
	if err != nil {
		return errors.Wrap(err, "initialise JavaScript evaluator")
	}
	defer evaluator.Close()
	return function(evaluator)
}

// Compare normalises both payloads and returns where they differ, and whether they
// differ in more places. Both must be instances of the same type.
func (s *Scripts) Compare(ctx context.Context, reference, candidate schema.Value) (differences []model.Difference, truncated bool, err error) {
	if !reference.Type().Equal(candidate.Type()) {
		return nil, false, errors.Errorf("reference is %s but candidate is %s", reference.Type(), candidate.Type())
	}
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	normalisedReference, err := s.normalise(ctx, model.Reference, reference)
	if err != nil {
		return nil, false, errors.Wrap(err, "normalise reference")
	}
	normalisedCandidate, err := s.normalise(ctx, model.Candidate, candidate)
	if err != nil {
		return nil, false, errors.Wrap(err, "normalise candidate")
	}
	differences, truncated = comparisoninternal.Diff(normalisedReference, normalisedCandidate)
	return differences, truncated, nil
}

// Identify returns SHA-256 over identity and the canonical JSON of the normalised payload, and
// the normalised form to diff later. side only labels log records.
func (s *Scripts) Identify(ctx context.Context, identity string, side model.Side, payload schema.Value) (hash Hash, identified Normalised, err error) {
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	declared := payload.Type()
	normalised, err := s.normalise(ctx, side, payload)
	if err != nil {
		return hash, identified, errors.Wrap(err, "normalise payload")
	}
	canonical, err := normalised.CanonicalJSON()
	if err != nil {
		return hash, identified, errors.WithStack(err)
	}
	// Identities contain no zero bytes, separating identity from JSON.
	hashed := make([]byte, 0, len(identity)+1+len(canonical))
	hashed = append(hashed, identity...)
	hashed = append(hashed, 0)
	hashed = append(hashed, canonical...)
	return sha256.Sum256(hashed), newNormalised(declared, normalised), nil
}

// normalise gives each object payload a fresh evaluator, so script state cannot carry
// between payloads. Normalisers apply only to object types; others compare as they are.
func (s *Scripts) normalise(ctx context.Context, side model.Side, payload schema.Value) (*comparisoninternal.Normalised, error) {
	root, isObject := schema.ObjectTypeOf(payload.Type())
	if !isObject {
		return comparisoninternal.Raw(payload), nil
	}
	evaluator := None[*javascript.Evaluator]()
	defer func() {
		if created, ok := evaluator.Get(); ok {
			created.Close()
		}
	}()
	// Most payloads match no normaliser, so the evaluator starts only once one does.
	start := func() (*javascript.Evaluator, error) {
		if created, ok := evaluator.Get(); ok {
			return created, nil
		}
		created, err := s.program.NewEvaluator(ctx)
		if err != nil {
			return nil, errors.Wrap(err, "initialise JavaScript evaluator")
		}
		evaluator = Some(created)
		return created, nil
	}
	return errors.WithStack2(s.plan.Normalise(ctx, start, root, side, payload))
}
