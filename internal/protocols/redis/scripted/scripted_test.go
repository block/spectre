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
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols/redis/command"
	"github.com/block/spectre/internal/protocols/redis/scripted"
	"github.com/block/spectre/internal/schema"
)

func TestDeclaresRulesInOrder(t *testing.T) {
	loaded, handle, err := load(t, `
		egress.redis("GET fee_plan:{merchant}").match();
		egress.redis("lpush request_log:**").optional().match();
		egress.redis("PING").optional();
	`)
	assert.NoError(t, err)

	assert.Equal(t, scripted.Declarations{Rules: []scripted.Rule{
		{Pattern: "GET fee_plan:{merchant}"},
		{Pattern: "lpush request_log:**", Optional: true},
	}}, handle.Declared(loaded.Program()))
}

func TestRejectsInvalidPatterns(t *testing.T) {
	for name, pattern := range map[string]string{
		"Empty":           ``,
		"WildcardCommand": `* key`,
		"TwoKeyPatterns":  `GET a b`,
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := load(t, `egress.redis("`+pattern+`").match();`)
			assert.Error(t, err)
		})
	}
}

func TestRoutesNameCommandsByTheFirstMatchingRule(t *testing.T) {
	routes, err := scripted.NewRoutes([]scripted.Rule{
		{Pattern: "GET fee_plan:{merchant}"},
		{Pattern: "GET fee_plan:**", Optional: true},
		{Pattern: "lpush request_log:*", Optional: true},
		{Pattern: "DEL"},
	})
	assert.NoError(t, err)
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
	} {
		t.Run(name, func(t *testing.T) {
			read, _ := command.Read(toArguments(test.arguments...))
			route, optional := routes.Route(read)
			assert.Equal(t, test.route, route)
			assert.Equal(t, test.optional, optional)
		})
	}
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
		hashed, err := loaded.Hash(t.Context(), "redis", model.Reference, payload)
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

func toArguments(words ...string) [][]byte {
	read := make([][]byte, len(words))
	for index, word := range words {
		read[index] = []byte(word)
	}
	return read
}
