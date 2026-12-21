package rules_test

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"
	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"github.com/grafana/sobek"

	"github.com/block/spectre/internal/comparison"
	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/comparison/rules"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/schema"
)

//go:embed testdata/members.d.ts
var members string

// selector is the test protocol's selector: a pattern, narrowed by a tag.
type selector struct {
	Pattern string
	Tag     string
}

func TestDeclaresRulesInOrder(t *testing.T) {
	_, loaded, err := load(t, `
		egress.test("a").tagged("x").map((payload) => payload);
		egress.test("b").optional().match((payload) => payload);
		egress.test("c").match();
		egress.test("m").optional().tagged("x").match();
		egress.test("n").tagged("y").optional().tagged("z").match();
		egress.test("d").compare((reference, candidate) => true);
		egress.test("e").compare({ slack: 3 });
		egress.test("f").ignore();
		egress.test("g").replaces("h", "i").using((payload, claims) => claims[0]());
		egress.test("j").replacedBy("k").using((payload, reply, offers) => {});
	`)
	assert.NoError(t, err)
	match := rules.ActionMatch{Types: []schema.TypeRef{}}
	assert.Equal(t, rules.Declared[selector, int]{
		Rules: []rules.Rule[selector]{
			{Selector: selector{Pattern: "a", Tag: "x"}, Action: rules.ActionMap{Types: []schema.TypeRef{}, Callback: 0}},
			{Selector: selector{Pattern: "b"}, Optional: true, Action: rules.ActionMatch{Types: []schema.TypeRef{}, Normalise: Some(0)}},
			{Selector: selector{Pattern: "c"}, Action: match},
			{Selector: selector{Pattern: "m", Tag: "x"}, Optional: true, Action: match},
			{Selector: selector{Pattern: "n", Tag: "z"}, Optional: true, Action: match},
			{Selector: selector{Pattern: "d"}, Action: rules.ActionCompare{Types: []schema.TypeRef{}, Callback: Some(0)}},
			{Selector: selector{Pattern: "e"}, Action: rules.ActionCompare{Types: []schema.TypeRef{}, Tolerance: Some(0)}},
			{Selector: selector{Pattern: "f"}, Action: rules.ActionIgnore{}},
			{Selector: selector{Pattern: "g"}, Action: rules.ActionCombine{Callback: 0, Sources: []string{"h", "i"}}},
			{Selector: selector{Pattern: "j"}, Action: rules.ActionSplit{Callback: 1, Targets: []string{"k"}}},
			{Selector: selector{Pattern: "h"}, Action: rules.ActionMatch{}},
			{Selector: selector{Pattern: "i"}, Action: rules.ActionMatch{}},
			{Selector: selector{Pattern: "k"}, Action: rules.ActionMatch{}},
		},
		Tolerances: []int{3},
	}, loaded)
}

func TestRejectsInvalidRules(t *testing.T) {
	for name, test := range map[string]struct {
		script string
		err    string
	}{
		"MapWithoutFunction":      {script: `egress.test("a").map(1 as never);`, err: "spectre.EgressTestRule.map requires a function"},
		"CompareWithoutFunction":  {script: `egress.test("a").compare({ slack: -1 });`, err: "spectre.EgressTestRule.compare: slack must be at least 0"},
		"IgnoreWithArguments":     {script: `(egress.test("a").ignore as (x: number) => void)(1);`, err: "spectre.EgressTestRule.ignore takes no arguments"},
		"InvalidSource":           {script: `egress.test("a").replaces("!").using(() => null);`, err: "spectre.EgressTestRule.replaces: invalid pattern"},
		"UsingWithoutFunction":    {script: `egress.test("a").replacedBy("b").using(1 as never);`, err: "spectre.EgressTestSplit.using requires a function"},
		"RuleWithoutAction":       {script: `egress.test("a"); egress.test("b").match();`, err: `spectre.EgressTestRule: egress.test("a") declares nothing`},
		"OptionalMap":             {script: `egress.test("a").optional().map((payload) => payload);`, err: "optional() requires a deciding action"},
		"OptionalWithoutAction":   {script: `egress.test("a").optional();`, err: `spectre.EgressTestRule: egress.test("a") declares nothing`},
		"ModifierWithoutAction":   {script: `egress.test("a").tagged("x"); egress.test("b").optional();`, err: `egress.test("a"), egress.test("b") declare nothing`},
		"ReplacementWithoutUsing": {script: `egress.test("a").replaces("b");`, err: `spectre.EgressTestRule: egress.test("a").replaces(...) declares nothing`},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := load(t, test.script)
			assert.Error(t, err)
			assert.Contains(t, err.Error(), test.err)
		})
	}
}

func TestRuleObjectsMayBeShared(t *testing.T) {
	_, loaded, err := load(t, `
		const base = egress.test("a");
		base.tagged("x").match();
		base.optional().ignore();
	`)
	assert.NoError(t, err)
	assert.Equal(t, []rules.Rule[selector]{
		{Selector: selector{Pattern: "a", Tag: "x"}, Action: rules.ActionMatch{Types: []schema.TypeRef{}}},
		{Selector: selector{Pattern: "a"}, Optional: true, Action: rules.ActionIgnore{}},
	}, loaded.Rules)
}

func TestResolvesByFirstDecidingRule(t *testing.T) {
	scripts, declared, err := load(t, `
		egress.test("a").map((payload, side) => ({ ...(payload as object), side }));
		egress.test("b").ignore();
		egress.test("a").match((payload) => ({ normalised: payload }));
	`)
	assert.NoError(t, err)
	for name, test := range map[string]struct {
		pattern  string
		expected string
		action   rules.Action
	}{
		"MappedThenMatched": {pattern: "a", expected: `{"side":"candidate","value":1}`, action: rules.ActionMatch{Types: []schema.TypeRef{}, Normalise: Some(0)}},
		"Ignored":           {pattern: "b", expected: `{"value":1}`, action: rules.ActionIgnore{}},
		"Undeclared":        {pattern: "z", expected: `{"value":1}`, action: rules.ActionMatch{}},
	} {
		t.Run(name, func(t *testing.T) {
			var resolved rules.Resolved[selector, schema.Value]
			err := rules.Run(t.Context(), scripts, testHandle, func(callbacks rules.Callbacks) error {
				selects := func(selector selector, _ schema.Value) (bool, error) { return selector.Pattern == test.pattern, nil }
				mapping := func(action rules.ActionMap, side model.Side, payload schema.Value) (schema.Value, error) {
					return callbacks.Map(action.Callback, rules.SchemaCodec(), side, payload)
				}
				var err error
				execution := rules.Execution[selector, schema.Value]{Selects: selects, Map: mapping,
					Normalise: Some(func(action rules.ActionMatch, payload schema.Value) (schema.Value, error) {
						index, _ := action.Normalise.Get()
						return callbacks.Normalise(index, rules.SchemaCodec(), payload)
					}),
				}
				resolved, err = rules.NewPlan(declared.Rules).Execute(execution, model.Candidate, decode(t, `{"value":1}`))
				return err
			})
			assert.NoError(t, err)
			assert.Equal(t, test.expected, encode(t, resolved.Payload))
			assert.Equal(t, test.action, resolved.Action())
		})
	}
}

func TestRunsRuleFunctions(t *testing.T) {
	scripts, _, err := load(t, `
		egress.test("a").match((payload) => ({ normalised: payload }));
		egress.test("b").compare((reference, candidate) => JSON.stringify(reference) === JSON.stringify(candidate));
		egress.test("c").replaces("d", "e").using((payload, claims) => [payload, claims[0]("x"), claims[1]("y")]);
		egress.test("f").replacedBy("g").using((payload, reply, offers) => offers[0]("z", reply));
	`)
	assert.NoError(t, err)
	codec := rules.SchemaCodec()
	err = rules.Run(t.Context(), scripts, testHandle, func(callbacks rules.Callbacks) error {
		normalised, err := callbacks.Normalise(0, codec, decode(t, `1`))
		assert.NoError(t, err)
		assert.Equal(t, `{"normalised":1}`, encode(t, normalised))

		equal, err := callbacks.Compare(0, codec, decode(t, `[1]`), decode(t, `[1]`))
		assert.NoError(t, err)
		assert.True(t, equal)
		equal, err = callbacks.Compare(0, codec, decode(t, `[1]`), decode(t, `[2]`))
		assert.NoError(t, err)
		assert.False(t, equal)

		claim := func(scope *javascript.Scope, arguments []sobek.Value) (sobek.Value, error) {
			return scope.Runtime().ToValue("claimed " + arguments[0].String()), nil
		}
		combined, err := callbacks.Combine(0, codec, codec, decode(t, `"p"`), []rules.Claim{claim, claim})
		assert.NoError(t, err)
		assert.Equal(t, `["p","claimed x","claimed y"]`, encode(t, combined))

		offered := []string{}
		offer := func(_ *javascript.Scope, arguments []sobek.Value) error {
			for _, argument := range arguments {
				offered = append(offered, argument.String())
			}
			return nil
		}
		assert.NoError(t, callbacks.Split(1, codec, codec, decode(t, `"p"`), decode(t, `"r"`), []rules.Offer{offer}))
		assert.Equal(t, []string{"z", "r"}, offered)
		return nil
	})
	assert.NoError(t, err)
}

func TestReportsFailedClaimRatherThanException(t *testing.T) {
	scripts, _, err := load(t, `egress.test("a").replaces("b").using((payload, claims) => { try { return claims[0](); } catch { return null; } });`)
	assert.NoError(t, err)
	err = rules.Run(t.Context(), scripts, testHandle, func(callbacks rules.Callbacks) error {
		failing := func(*javascript.Scope, []sobek.Value) (sobek.Value, error) { return nil, errors.New("no reference") }
		_, err := callbacks.Combine(0, rules.SchemaCodec(), rules.SchemaCodec(), decode(t, `1`), []rules.Claim{failing})
		return err
	})
	assert.EqualError(t, err, "no reference")
}

var testBinding, testHandle = javascript.NewBinding(
	"test", members, "",
	map[string]javascript.TypeArguments{},
	func(scope *javascript.Scope) (javascript.Members[rules.Declared[selector, int], rules.Callbacks], error) {
		builder := rules.NewBuilder(scope, rules.Options[selector, int]{
			Prefix:     "EgressTest",
			Optional:   true,
			Replaces:   true,
			ReplacedBy: true,
			Selector: func(pattern string) (selector, error) {
				if strings.Contains(pattern, "!") {
					return selector{}, errors.Errorf("invalid pattern %q", pattern)
				}
				return selector{Pattern: pattern}, nil
			},
			Tolerance: Some(func(value sobek.Value) (int, error) {
				slack := value.ToObject(scope.Runtime()).Get("slack").ToInteger()
				if slack < 0 {
					return 0, errors.New("slack must be at least 0")
				}
				return int(slack), nil
			}),
			Modifiers: Some(func(builder *rules.Builder[selector, int], object *sobek.Object, current selector) {
				builder.Method(object, "EgressTestRule", "tagged", func(call sobek.FunctionCall) sobek.Value {
					current.Tag = call.Argument(0).String()
					return builder.Narrowed(object, current)
				})
			}),
		})
		test := scope.Runtime().ToValue(func(call sobek.FunctionCall) sobek.Value {
			pattern := scope.StringArgument(call, 0, "egress.test", "pattern")
			return builder.Rule(selector{Pattern: pattern}, fmt.Sprintf("egress.test(%q)", pattern))
		})
		return javascript.Members[rules.Declared[selector, int], rules.Callbacks]{
			Egress:   Some(test),
			Declared: builder.Declared,
			Instance: builder.Callbacks(),
		}, nil
	},
)

func load(t *testing.T, script string) (*comparison.Scripts, rules.Declared[selector, int], error) {
	t.Helper()
	config := comparison.NewConfig()
	config.ScriptsDir, config.Schema.SchemaDir = t.TempDir(), t.TempDir()
	source := `import { egress } from "spectre";` + script
	assert.NoError(t, os.WriteFile(filepath.Join(config.ScriptsDir, "test.ts"), []byte(source), 0o600))
	loaded, err := comparison.New(t.Context(), config, []javascript.Binding{testBinding})
	if err != nil {
		return nil, rules.Declared[selector, int]{}, err
	}
	return loaded, testHandle.Declared(loaded.Program()), nil
}

func decode(t *testing.T, text string) schema.Value {
	t.Helper()
	value, err := schema.Decode(schema.UnknownType{}, []byte(text))
	assert.NoError(t, err)
	return value
}

func encode(t *testing.T, value schema.Value) string {
	t.Helper()
	data, err := json.Marshal(value)
	assert.NoError(t, err)
	return string(data)
}
