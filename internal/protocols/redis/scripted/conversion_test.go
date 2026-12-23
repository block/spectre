package scripted_test

import (
	"testing"

	"github.com/alecthomas/assert/v2"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols/redis/resp"
	"github.com/block/spectre/internal/protocols/redis/scripted"
)

func TestRedisConversionModifierPreservesRuleModifiers(t *testing.T) {
	for name, chain := range map[string]string{
		"BeforeOptional": `.convertRESP({ reference: 3, candidate: 2 }).optional()`,
		"AfterOptional":  `.optional().convertRESP({ reference: 3, candidate: 2 })`,
	} {
		t.Run(name, func(t *testing.T) {
			routes := newRoutes(t, `egress.redis("GET")`+chain+`.match();`)
			resolved := resolve(t, routes, model.Candidate, "GET", "key")
			assert.Equal(t, Some(scripted.Conversion{Reference: resp.Version3, Candidate: resp.Version2}), resolved.Conversion)
			assert.True(t, resolved.Optional)
		})
	}
}

func TestRedisRejectsInvalidConversionPolicies(t *testing.T) {
	for name, rule := range map[string]string{
		"Missing":     `.convertRESP({ reference: 3 } as never).match()`,
		"Extra":       `.convertRESP({ reference: 3, candidate: 2, extra: true } as never).match()`,
		"String":      `.convertRESP({ reference: "3", candidate: 2 } as never).match()`,
		"Null":        `.convertRESP(null as never).match()`,
		"Unsupported": `.convertRESP({ reference: 4, candidate: 2 } as never).match()`,
		"Fraction":    `.convertRESP({ reference: 2.5, candidate: 2 } as never).match()`,
		"SameVersion": `.convertRESP({ reference: 2, candidate: 2 }).match()`,
		"Repeated":    `.convertRESP({ reference: 3, candidate: 2 }).convertRESP({ reference: 2, candidate: 3 }).match()`,
		"Map":         `.convertRESP({ reference: 3, candidate: 2 }).map(command => command)`,
		"Ignore":      `.convertRESP({ reference: 3, candidate: 2 }).ignore()`,
		"Unfinished":  `.convertRESP({ reference: 3, candidate: 2 })`,
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := load(t, `egress.redis("GET")`+rule+`;`)
			assert.Error(t, err)
		})
	}
}
