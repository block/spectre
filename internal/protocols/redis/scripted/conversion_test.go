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
		"BeforeOptional": `.convertRESP({ from: 3, to: 2 }).optional()`,
		"AfterOptional":  `.optional().convertRESP({ from: 3, to: 2 })`,
	} {
		t.Run(name, func(t *testing.T) {
			routes := newRoutes(t, `egress.redis("GET")`+chain+`.match();`)
			resolved := resolve(t, routes, model.Candidate, "GET", "key")
			assert.Equal(t, Some(scripted.Conversion{From: resp.Version3, To: resp.Version2}), resolved.Conversion)
			assert.True(t, resolved.Optional)
		})
	}
}

func TestRedisRejectsInvalidConversionPolicies(t *testing.T) {
	for name, rule := range map[string]string{
		"Missing":     `.convertRESP({ from: 3 } as never).match()`,
		"Extra":       `.convertRESP({ from: 3, to: 2, extra: true } as never).match()`,
		"String":      `.convertRESP({ from: "3", to: 2 } as never).match()`,
		"Null":        `.convertRESP(null as never).match()`,
		"Unsupported": `.convertRESP({ from: 4, to: 2 } as never).match()`,
		"Fraction":    `.convertRESP({ from: 2.5, to: 2 } as never).match()`,
		"SameVersion": `.convertRESP({ from: 2, to: 2 }).match()`,
		"Repeated":    `.convertRESP({ from: 3, to: 2 }).convertRESP({ from: 2, to: 3 }).match()`,
		"Map":         `.convertRESP({ from: 3, to: 2 }).map(command => command)`,
		"Ignore":      `.convertRESP({ from: 3, to: 2 }).ignore()`,
		"Unfinished":  `.convertRESP({ from: 3, to: 2 })`,
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := load(t, `egress.redis("GET")`+rule+`;`)
			assert.Error(t, err)
		})
	}
}
