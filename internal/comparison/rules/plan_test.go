package rules_test

import (
	"testing"

	"github.com/alecthomas/assert/v2"
	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/comparison/rules"
	"github.com/block/spectre/internal/model"
)

func TestPlanExecutesMappedSelectorsAndNormalisedIdentity(t *testing.T) {
	match := rules.Rule[int]{Selector: 2, Optional: true, Action: rules.ActionMatch{Normalise: Some(0)}}
	for name, test := range map[string]struct {
		declared []rules.Rule[int]
		expected rules.Resolved[int, int]
	}{
		"DefaultMatch": {expected: rules.Resolved[int, int]{Payload: 1, Identity: 1}},
		"MappedSelector": {
			declared: []rules.Rule[int]{{Selector: 1, Action: rules.ActionMap{}}, match, {Selector: 2, Action: rules.ActionIgnore{}}},
			expected: rules.Resolved[int, int]{Rule: Some(match), Payload: 2, Identity: 20},
		},
		"MappedDefault": {
			declared: []rules.Rule[int]{{Selector: 1, Action: rules.ActionMap{}}},
			expected: rules.Resolved[int, int]{Payload: 2, Identity: 2},
		},
	} {
		t.Run(name, func(t *testing.T) {
			plan := rules.NewPlan(test.declared)
			execution := rules.Execution[int, int]{
				Selects:   func(selector, payload int) (bool, error) { return selector == payload, nil },
				Map:       func(_ rules.ActionMap, _ model.Side, payload int) (int, error) { return payload + 1, nil },
				Normalise: Some(func(_ rules.ActionMatch, payload int) (int, error) { return payload * 10, nil }),
			}
			resolved, err := plan.Execute(execution, model.Candidate, 1)
			assert.NoError(t, err)
			assert.Equal(t, test.expected, resolved)
			assert.Equal(t, test.expected.Optional(), resolved.Optional())
		})
	}
}

func TestPlanStopsOnSelectorAndMappingFailures(t *testing.T) {
	failure := errors.New("stage failed")
	for _, stage := range []string{"Selector", "Map"} {
		t.Run(stage, func(t *testing.T) {
			plan := rules.NewPlan([]rules.Rule[int]{{Action: rules.ActionMap{}}, {Action: rules.ActionIgnore{}}})
			execution := rules.Execution[int, int]{
				Selects: func(int, int) (bool, error) {
					if stage == "Selector" {
						return false, failure
					}
					return true, nil
				},
				Map: func(rules.ActionMap, model.Side, int) (int, error) { return 0, failure },
			}
			_, err := plan.Execute(execution, model.Reference, 1)
			assert.EqualError(t, err, "stage failed")
		})
	}
}

func TestPlanSnapshotsItsRules(t *testing.T) {
	declared := []rules.Rule[int]{{Selector: 1, Action: rules.ActionIgnore{}}}
	plan := rules.NewPlan(declared)
	declared[0].Selector = 2
	first, err := plan.First(func(selector int) (bool, error) { return selector == 1, nil })
	assert.NoError(t, err)
	assert.Equal(t, Some(rules.Rule[int]{Selector: 1, Action: rules.ActionIgnore{}}), first)
}
