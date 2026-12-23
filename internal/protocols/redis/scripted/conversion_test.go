package scripted_test

import (
	"testing"

	"github.com/alecthomas/assert/v2"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/protocols/redis/resp"
	"github.com/block/spectre/internal/protocols/redis/scripted"
)

func TestRedisDeclaresConversionAlongsideCommandRules(t *testing.T) {
	loaded, handle, err := load(t, `
		egress.redis.convertRESP({ reference: 3, candidate: 2 });
		egress.redis("GET fee_plan:{merchant}").optional().match();
	`)
	assert.NoError(t, err)
	declared := handle.Declared(loaded.Program())
	assert.Equal(t, Some(scripted.Conversion{Reference: resp.Version3, Candidate: resp.Version2}), declared.Conversion)
	assert.Equal(t, 1, len(declared.Commands.Rules))
	assert.True(t, declared.Commands.Rules[0].Optional)
}

func TestRedisRejectsInvalidConversionPolicies(t *testing.T) {
	for name, declaration := range map[string]string{
		"Missing":     `egress.redis.convertRESP({ reference: 3 } as never)`,
		"Extra":       `egress.redis.convertRESP({ reference: 3, candidate: 2, extra: true } as never)`,
		"String":      `egress.redis.convertRESP({ reference: "3", candidate: 2 } as never)`,
		"Null":        `egress.redis.convertRESP(null as never)`,
		"Unsupported": `egress.redis.convertRESP({ reference: 4, candidate: 2 } as never)`,
		"Fraction":    `egress.redis.convertRESP({ reference: 2.5, candidate: 2 } as never)`,
		"SameVersion": `egress.redis.convertRESP({ reference: 2, candidate: 2 })`,
		"Duplicate":   `egress.redis.convertRESP({ reference: 3, candidate: 2 }); egress.redis.convertRESP({ reference: 2, candidate: 3 })`,
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := load(t, declaration+";")
			assert.Error(t, err)
		})
	}
}
