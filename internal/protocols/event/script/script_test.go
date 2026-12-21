package script_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/alecthomas/assert/v2"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/comparison"
	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/comparison/rules"
	"github.com/block/spectre/internal/protocols/event/script"
	"github.com/block/spectre/internal/schema"
)

const eventSchema = `declare module "jobs" {
  export interface Args { id: number }
  export interface Job { identifier: number }
  export interface Result { ok: boolean }
}
`

func TestDeclaresRulesInOrder(t *testing.T) {
	declared, err := load(t, `
		import { egress, ingress } from "spectre";
		import type { Args, Job, Result } from "jobs";

		ingress.event("a").pairs("b").payload<Args, Job>((args) => ({ identifier: args.id })).map<Result, Result>((result) => result);
		ingress.event("a").match<Result>((result) => result);
		ingress.event("c").compare<Result>((reference, candidate) => reference.ok === candidate.ok);
		ingress.event("d").ignore();
		egress.event("a").pairs("b").map<Args, Job>((args, side) => side === "reference" ? { identifier: args.id } : args);
		egress.event("a").optional().match<Job>();
		egress.event("e").optional().ignore();
		egress.event("f").compare<Job>((reference, candidate) => reference.identifier === candidate.identifier);
	`)
	assert.NoError(t, err)
	translated := Some(script.Translation{From: "jobs.Args", To: "jobs.Job"})
	assert.Equal(t, script.Declarations{
		Ingress: rules.Declared[script.Selector, struct{}]{Rules: []rules.Rule[script.Selector]{
			{
				Selector: script.Selector{Type: "a", Candidate: Some("b"), Translate: translated},
				Action:   rules.ActionMap{Types: []schema.TypeRef{"jobs.Result", "jobs.Result"}, Callback: 0},
			},
			{Selector: script.Selector{Type: "a"}, Action: rules.ActionMatch{Types: []schema.TypeRef{"jobs.Result"}, Normalise: Some(0)}},
			{Selector: script.Selector{Type: "c"}, Action: rules.ActionCompare{Types: []schema.TypeRef{"jobs.Result"}, Callback: Some(0)}},
			{Selector: script.Selector{Type: "d"}, Action: rules.ActionIgnore{}},
		}},
		Egress: rules.Declared[script.Selector, struct{}]{Rules: []rules.Rule[script.Selector]{
			{
				Selector: script.Selector{Type: "a", Candidate: Some("b")},
				Action:   rules.ActionMap{Types: []schema.TypeRef{"jobs.Args", "jobs.Job"}, Callback: 0},
			},
			{Selector: script.Selector{Type: "a"}, Optional: true, Action: rules.ActionMatch{Types: []schema.TypeRef{"jobs.Job"}}},
			{Selector: script.Selector{Type: "e"}, Optional: true, Action: rules.ActionIgnore{}},
			{Selector: script.Selector{Type: "f"}, Action: rules.ActionCompare{Types: []schema.TypeRef{"jobs.Job"}, Callback: Some(0)}},
		}},
	}, declared)
}

func TestRejectsInvalidRules(t *testing.T) {
	for name, test := range map[string]struct {
		script string
		err    string
	}{
		"IngressWithoutType":     {script: `ingress.event(undefined as never).ignore();`, err: "spectre.ingress.event event type"},
		"EgressWithoutArguments": {script: `(egress.event as unknown as () => void)();`, err: "spectre.egress.event requires an event type"},
		"PairsWithoutType":       {script: `egress.event("a").pairs(undefined as never).ignore();`, err: "spectre.EgressEventRule.pairs event type"},
		"CompareWithoutFunction": {script: `egress.event("a").compare<Job>(1 as never);`, err: "spectre.EgressEventRule.compare requires a function"},
		"PayloadWithoutFunction": {script: `ingress.event("a").payload<Args, Job>(1 as never).ignore();`, err: "spectre.IngressEventRule.payload requires a function"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := load(t, `import { egress, ingress } from "spectre"; import type { Args, Job } from "jobs";`+test.script)
			assert.Error(t, err)
			assert.Contains(t, err.Error(), test.err)
		})
	}
}

func TestSharedRulesKeepIndependentModifiers(t *testing.T) {
	declared, err := load(t, `
		import { ingress } from "spectre";
		import type { Args, Job, Result } from "jobs";
		const base = ingress.event("a");
		const paired = base.pairs("b");
		base.payload<Args, Job>((args) => ({ identifier: args.id })).ignore();
		paired.match<Result>();
	`)
	assert.NoError(t, err)
	assert.Equal(t, []rules.Rule[script.Selector]{
		{Selector: script.Selector{Type: "a", Translate: Some(script.Translation{From: "jobs.Args", To: "jobs.Job", Callback: 0})}, Action: rules.ActionIgnore{}},
		{Selector: script.Selector{Type: "a", Candidate: Some("b")}, Action: rules.ActionMatch{Types: []schema.TypeRef{"jobs.Result"}}},
	}, declared.Ingress.Rules)
}

func load(t *testing.T, source string) (script.Declarations, error) {
	t.Helper()
	config := comparison.NewConfig()
	config.ScriptsDir, config.Schema.SchemaDir = t.TempDir(), t.TempDir()
	assert.NoError(t, os.WriteFile(filepath.Join(config.ScriptsDir, "events.ts"), []byte(source), 0o600))
	assert.NoError(t, os.WriteFile(filepath.Join(config.Schema.SchemaDir, "jobs.d.ts"), []byte(eventSchema), 0o600))
	binding, handle := script.NewBinding()
	loaded, err := comparison.New(t.Context(), config, []javascript.Binding{binding})
	if err != nil {
		return script.Declarations{}, err
	}
	return handle.Declared(loaded.Program()), nil
}
