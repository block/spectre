package scripted_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/alecthomas/assert/v2"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/comparison"
	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/comparison/rules"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols/redis/command"
	"github.com/block/spectre/internal/protocols/redis/resp"
	"github.com/block/spectre/internal/protocols/redis/scripted"
	"github.com/block/spectre/internal/schema"
)

func TestDeclaresRulesInOrder(t *testing.T) {
	loaded, handle, err := load(t, `
		egress.redis("GET fee_plan:{merchant}").match();
		egress.redis("lpush request_log:**").optional().match((command) => command);
		egress.redis("GET plan:*").map((command) => command);
		egress.redis("SET session:*").compare({ expireMs: 1000 });
		egress.redis("SET lock:*").compare((reference, candidate) => true);
		egress.redis("INCR hits").ignore();
		egress.redis("MGET").replaces("GET fee_plan:*").using((command, claims) => null);
		egress.redis("MGET").replacedBy("GET a:*", "GET b:*").using((command, reply, offers) => {});
		egress.redis("PING").optional().match();
	`)
	assert.NoError(t, err)

	none := []schema.TypeRef{}
	assert.Equal(t, scripted.Declarations{
		Rules: []rules.Rule[scripted.Selector]{
			{Selector: scripted.Selector{Pattern: "GET fee_plan:{merchant}"}, Action: rules.ActionMatch{Types: none}},
			{Selector: scripted.Selector{Pattern: "lpush request_log:**"}, Optional: true, Action: rules.ActionMatch{Types: none, Normalise: Some(0)}},
			{Selector: scripted.Selector{Pattern: "GET plan:*"}, Action: rules.ActionMap{Types: none, Callback: 0}},
			{Selector: scripted.Selector{Pattern: "SET session:*"}, Action: rules.ActionCompare{Types: none, Tolerance: Some(0)}},
			{Selector: scripted.Selector{Pattern: "SET lock:*"}, Action: rules.ActionCompare{Types: none, Callback: Some(0)}},
			{Selector: scripted.Selector{Pattern: "INCR hits"}, Action: rules.ActionIgnore{}},
			{Selector: scripted.Selector{Pattern: "MGET"}, Action: rules.ActionCombine{Callback: 0, Sources: []string{"GET fee_plan:*"}}},
			{Selector: scripted.Selector{Pattern: "MGET"}, Action: rules.ActionSplit{Callback: 1, Targets: []string{"GET a:*", "GET b:*"}}},
			{Selector: scripted.Selector{Pattern: "PING"}, Optional: true, Action: rules.ActionMatch{Types: none}},
			{Selector: scripted.Selector{Pattern: "GET fee_plan:*"}, Action: rules.ActionMatch{}},
			{Selector: scripted.Selector{Pattern: "GET a:*"}, Action: rules.ActionMatch{}},
			{Selector: scripted.Selector{Pattern: "GET b:*"}, Action: rules.ActionMatch{}},
		},
		Tolerances: []int64{1000},
	}, handle.Declared(loaded.Program()))
}

func TestRejectsInvalidRules(t *testing.T) {
	for name, rule := range map[string]string{
		"Empty":              `egress.redis("").match();`,
		"WildcardCommand":    `egress.redis("* key").match();`,
		"TwoKeyPatterns":     `egress.redis("GET a b").match();`,
		"MapWithoutFunction": `egress.redis("GET a").map();`,
		"CompareUnknown":     `egress.redis("SET a").compare({ ttl: 1 } as never);`,
		"CompareFraction":    `egress.redis("SET a").compare({ expireMs: 0.5 });`,
		"NoSources":          `egress.redis("MGET").replaces().using(() => null);`,
		"NoTargets":          `egress.redis("MGET").replacedBy().using(() => {});`,
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := load(t, rule)
			assert.Error(t, err)
		})
	}
}

func TestResolvesCommandsByTheFirstMatchingRule(t *testing.T) {
	routes := newRoutes(t, `
		egress.redis("GET fee_plan:{merchant}").match();
		egress.redis("GET fee_plan:**").optional().match();
		egress.redis("lpush request_log:*").optional().match();
		egress.redis("DEL").match();
		egress.redis("MGET").replaces("GET source:*").using(() => null);
	`)
	for name, test := range map[string]struct {
		arguments []string
		route     model.Route
		optional  bool
	}{
		"Segment":        {arguments: []string{"GET", "fee_plan:7"}, route: "GET fee_plan:{merchant}"},
		"AcrossSegments": {arguments: []string{"get", "fee_plan:7:v2"}, route: "GET fee_plan:**", optional: true},
		"CommandCase":    {arguments: []string{"LPUSH", "request_log:1", "x"}, route: "lpush request_log:*", optional: true},
		"AnyKey":         {arguments: []string{"DEL", "b", "a"}, route: "DEL"},
		"OtherKey":       {arguments: []string{"GET", "lock:7"}, route: "GET"},
		"Unmatched":      {arguments: []string{"INCR", "counter"}, route: "INCR"},
		"Source":         {arguments: []string{"GET", "source:7"}, route: "GET source:*"},
	} {
		t.Run(name, func(t *testing.T) {
			resolved := resolve(t, routes, model.Reference, test.arguments...)
			assert.Equal(t, test.route, resolved.Route)
			assert.Equal(t, test.optional, resolved.Optional)
		})
	}
}

func TestMapRulesMapCommandsForTheLaterRules(t *testing.T) {
	routes := newRoutes(t, `
		import type { RedisCommand } from "spectre";

		egress.redis("GET feeplan:*").map((command: RedisCommand, side) =>
			command.kind === "generic" && side === "candidate"
				? { ...command, arguments: [command.arguments[0].replace("feeplan:", "fee_plan:")] }
				: command);
		egress.redis("GET fee_plan:{merchant}").match();
	`)
	mapped := command.Generic{Name: "GET", Arguments: []string{"fee_plan:7"}}

	assert.Equal(t, scripted.Resolved{
		Route: "GET fee_plan:{merchant}", Command: mapped, Pairing: mapped, Action: rules.ActionMatch{},
	}, resolve(t, routes, model.Candidate, "GET", "feeplan:7"))
	assert.Equal(t, model.Route("GET"), resolve(t, routes, model.Reference, "GET", "feeplan:7").Route)
}

func TestMatchRulesPairByTheNormalisedCommand(t *testing.T) {
	routes := newRoutes(t, `
		import type { RedisCommand } from "spectre";

		const sorted = (value: unknown): unknown =>
			Array.isArray(value) ? value.map(sorted)
			: value && typeof value === "object"
				? Object.fromEntries(Object.entries(value).sort(([a], [b]) => a.localeCompare(b)).map(([k, v]) => [k, sorted(v)]))
				: value;
		egress.redis("SET fee_plan:*").match((command: RedisCommand) =>
			command.kind === "set" ? { ...command, value: JSON.stringify(sorted(JSON.parse(command.value))) } : command);
	`)

	assert.Equal(t,
		resolve(t, routes, model.Reference, "SET", "fee_plan:7", `{"b":1,"a":2}`).Pairing,
		resolve(t, routes, model.Candidate, "SET", "fee_plan:7", `{"a":2,"b":1}`).Pairing)
}

func TestCompareRulesCheckPairedCommands(t *testing.T) {
	routes := newRoutes(t, `
		egress.redis("SET session:*").compare({ expireMs: 1000 });
		egress.redis("SET lock:*").compare((reference, candidate) =>
			reference.kind === "set" && candidate.kind === "set" && reference.value.length === candidate.value.length);
	`)
	for name, test := range map[string]struct {
		reference, candidate []string
		equivalent           bool
	}{
		"ExpiryWithin":    {reference: []string{"SET", "session:1", "v", "PX", "60000"}, candidate: []string{"SETEX", "session:1", "59", "v"}, equivalent: true},
		"ExpiryBeyond":    {reference: []string{"SET", "session:1", "v", "PX", "60000"}, candidate: []string{"SET", "session:1", "v", "PX", "58000"}},
		"ExpiryMissing":   {reference: []string{"SET", "session:1", "v", "PX", "60000"}, candidate: []string{"SET", "session:1", "v"}},
		"ExpiryKind":      {reference: []string{"SET", "session:1", "v", "PX", "60000"}, candidate: []string{"SET", "session:1", "v", "PXAT", "60000"}},
		"ValueDiffers":    {reference: []string{"SET", "session:1", "v", "PX", "60000"}, candidate: []string{"SET", "session:1", "w", "PX", "60000"}},
		"FunctionAccepts": {reference: []string{"SET", "lock:1", "abc"}, candidate: []string{"SET", "lock:1", "xyz"}, equivalent: true},
		"FunctionRejects": {reference: []string{"SET", "lock:1", "abc"}, candidate: []string{"SET", "lock:1", "wxyz"}},
	} {
		t.Run(name, func(t *testing.T) {
			reference := resolve(t, routes, model.Reference, test.reference...)
			candidate := resolve(t, routes, model.Candidate, test.candidate...)
			assert.Equal(t, reference.Pairing, candidate.Pairing)
			action, compares := candidate.Action.(rules.ActionCompare)
			assert.True(t, compares)
			equivalent, err := routes.Compare(t.Context(), action, reference.Command, candidate.Command)
			assert.NoError(t, err)
			assert.Equal(t, test.equivalent, equivalent)
		})
	}
}

func TestArgumentsMustMatchTheirPattern(t *testing.T) {
	built, err := scripted.Arguments("GET fee_plan:*", []string{"fee_plan:7"})
	assert.NoError(t, err)
	assert.Equal(t, toArguments("GET", "fee_plan:7"), built)

	_, err = scripted.Arguments("GET fee_plan:*", []string{"lock:7"})
	assert.EqualError(t, err, `a GET command with these arguments does not match "GET fee_plan:*"`)
}

func TestFieldNormalisersApplyToPayloads(t *testing.T) {
	loaded, _, err := load(t, `
		import { field } from "spectre";
		import type { Set } from "spectre.redis";

		field<Set, "expire">((expire) => expire && { afterMs: 3600000 });
	`)
	assert.NoError(t, err)
	hash := func(arguments ...string) comparison.Hash {
		read, _ := command.Read(toArguments(arguments...))
		data, err := json.Marshal(command.Pairing{Command: Some(read)})
		assert.NoError(t, err)
		declared, err := loaded.Schema().Type(command.PairingType)
		assert.NoError(t, err)
		payload, err := schema.Decode(declared, data)
		assert.NoError(t, err)
		hashed, _, err := loaded.Identify(t.Context(), "redis", model.Reference, payload)
		assert.NoError(t, err)
		return hashed
	}

	assert.Equal(t, hash("SET", "k", "v", "EX", "3600"), hash("SETEX", "k", "3599", "v"))
	assert.NotEqual(t, hash("SET", "k", "v", "EX", "3600"), hash("SET", "k", "w", "EX", "3600"))
}

func load(t *testing.T, script string) (*comparison.Scripts, scripted.Handle, error) {
	t.Helper()
	config := comparison.NewConfig()
	config.ScriptsDir, config.Schema.SchemaDir = t.TempDir(), t.TempDir()
	source := `import { egress } from "spectre";` + script
	assert.NoError(t, os.WriteFile(filepath.Join(config.ScriptsDir, "redis.ts"), []byte(source), 0o600))
	binding, handle := scripted.NewBinding()
	loaded, err := comparison.New(t.Context(), config, []javascript.Binding{binding})
	return loaded, handle, err
}

func newRoutes(t *testing.T, script string) *scripted.Routes {
	t.Helper()
	loaded, handle, err := load(t, script)
	assert.NoError(t, err)
	routes, err := scripted.NewRoutes(loaded, handle)
	assert.NoError(t, err)
	return routes
}

func resolve(t *testing.T, routes *scripted.Routes, side model.Side, arguments ...string) scripted.Resolved {
	t.Helper()
	read, _ := command.Read(toArguments(arguments...))
	resolved, err := routes.Resolve(t.Context(), side, read)
	assert.NoError(t, err)
	return resolved
}

func toArguments(words ...string) [][]byte {
	read := make([][]byte, len(words))
	for index, word := range words {
		read[index] = []byte(word)
	}
	return read
}

func TestReplacementsCombineAndSplitReplies(t *testing.T) {
	routes := newRoutes(t, `
		egress.redis("MGET").replaces("GET fee_plan:*").using((command, [get]) =>
			command.kind === "generic" ? command.arguments.map((key) => get(key)) : null);
		egress.redis("MGET").replacedBy("GET fee_plan:*").using((command, reply, [get]) => {
			if (command.kind === "generic" && Array.isArray(reply)) {
				command.arguments.forEach((key, index) => get(key, reply[index]));
			}
		});
	`)
	claimed := []string{}
	claim := func(arguments []string) (resp.Value, error) {
		claimed = append(claimed, arguments...)
		return resp.Bulk([]byte("plan " + arguments[0])), nil
	}
	mget := resolve(t, routes, model.Candidate, "MGET", "fee_plan:7", "fee_plan:8")

	reply, err := routes.Combine(t.Context(), mget.Action.(rules.ActionCombine).Callback, mget.Command, []scripted.Claim{claim})
	assert.NoError(t, err)
	assert.Equal(t, resp.List(resp.Bulk([]byte("plan fee_plan:7")), resp.Bulk([]byte("plan fee_plan:8"))), reply)
	assert.Equal(t, []string{"fee_plan:7", "fee_plan:8"}, claimed)

	type offer struct {
		arguments []string
		reply     resp.Value
	}
	offers := []offer{}
	replied := scripted.Replied{Command: mget.Command, Reply: resp.List(resp.Bulk([]byte("flat")), resp.NilBulk())}
	split := routes.Split(t.Context(), 1, []string{"GET fee_plan:*"}, replied, func(_ int, arguments []string, reply resp.Value) error {
		offers = append(offers, offer{arguments: arguments, reply: reply})
		return nil
	})
	assert.NoError(t, split)
	assert.Equal(t, []offer{{arguments: []string{"fee_plan:7"}, reply: resp.Bulk([]byte("flat"))}, {arguments: []string{"fee_plan:8"}, reply: resp.NilBulk()}}, offers)
}
