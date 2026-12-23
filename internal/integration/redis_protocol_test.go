//go:build integration

package integration_test

import (
	"fmt"
	"testing"

	"github.com/alecthomas/assert/v2"
	goredis "github.com/redis/go-redis/v9"

	"github.com/block/spectre/internal/integration/it"
	"github.com/block/spectre/internal/model"
)

func TestRedisConnectionProtocolsRequireExplicitConversion(t *testing.T) {
	for name, test := range map[string]struct {
		reference, candidate int
		modifier             string
		allowed              bool
	}{
		"SameRESP2":        {reference: 2, candidate: 2, allowed: true},
		"SameRESP3":        {reference: 3, candidate: 3, allowed: true},
		"SameWithPolicy":   {reference: 3, candidate: 3, modifier: `.convertRESP({ reference: 3, candidate: 2 })`, allowed: true},
		"StrictRESP3To2":   {reference: 3, candidate: 2},
		"StrictRESP2To3":   {reference: 2, candidate: 3},
		"WrongDirection":   {reference: 3, candidate: 2, modifier: `.convertRESP({ reference: 2, candidate: 3 })`},
		"ExplicitRESP3To2": {reference: 3, candidate: 2, modifier: `.convertRESP({ reference: 3, candidate: 2 })`, allowed: true},
		"ExplicitRESP2To3": {reference: 2, candidate: 3, modifier: `.convertRESP({ reference: 2, candidate: 3 })`, allowed: true},
	} {
		t.Run(name, func(t *testing.T) {
			m := redisMirrorWith(t, `import { egress } from "spectre"; egress.redis("GET")`+test.modifier+`.match();`)
			redis := m.Redis("cache")
			redis.UseRESP(t, test.reference, test.candidate)
			redis.Server.Set("key", "saved")
			assert.NoError(t, redis.Reference.Do(t.Context(), it.InTestRedisRequest("GET", "key")...).Err())
			reply, err := redis.Candidate.Do(t.Context(), it.InTestRedisRequest("GET", "key")...).Text()
			if test.allowed {
				assert.NoError(t, err)
				assert.Equal(t, "saved", reply)
				return
			}
			detail := fmt.Sprintf("RESP%d reference reply requires convertRESP({ reference: %d, candidate: %d }) for a RESP%d candidate", test.reference, test.reference, test.candidate, test.candidate)
			assert.EqualError(t, err, "ERR SPECTRE: "+detail)
			m.ExpectQuarantine(it.RedisQuarantine(model.QuarantineUnable, "GET", detail))
		})
	}
}

func TestRedisReplayTracksHelloChangesPerReply(t *testing.T) {
	redis := redisMirror(t).Redis("cache")
	redis.Server.Set("key", "saved")
	reference, candidate := redis.Reference.Conn(), redis.Candidate.Conn()
	t.Cleanup(func() { _ = reference.Close(); _ = candidate.Close() })
	assert.NoError(t, reference.Do(t.Context(), it.InTestRedisRequest("GET", "key")...).Err())
	assert.NoError(t, reference.Do(t.Context(), "HELLO", "3").Err())
	assert.NoError(t, reference.Do(t.Context(), it.InTestRedisRequest("GET", "key")...).Err())
	// The first saved reply belongs to RESP2 even though the reference has since switched to RESP3.
	reply, err := candidate.Do(t.Context(), it.InTestRedisRequest("GET", "key")...).Text()
	assert.NoError(t, err)
	assert.Equal(t, "saved", reply)
	assert.NoError(t, candidate.Do(t.Context(), "HELLO", "3").Err())
	reply, err = candidate.Do(t.Context(), it.InTestRedisRequest("GET", "key")...).Text()
	assert.NoError(t, err)
	assert.Equal(t, "saved", reply)
}

func TestRedisTransactionConversionRequiresEveryCommandsPolicy(t *testing.T) {
	for name, second := range map[string]string{
		"EveryCommand":  `egress.redis("HGETALL").convertRESP({ reference: 3, candidate: 2 }).match();`,
		"MissingPolicy": `egress.redis("HGETALL").match();`,
	} {
		t.Run(name, func(t *testing.T) {
			redis := redisMirrorWith(t, `import { egress } from "spectre";
				egress.redis("GET").convertRESP({ reference: 3, candidate: 2 }).match();`+second).Redis("cache")
			redis.UseRESP(t, 3, 2)
			redis.Server.Set("key", "saved")
			redis.Server.HSet("hash", "field", "value")
			transaction := func(client *goredis.Client) ([]goredis.Cmder, error) {
				return client.TxPipelined(t.Context(), func(pipe goredis.Pipeliner) error {
					pipe.Do(t.Context(), it.InTestRedisRequest("GET", "key")...)
					pipe.Do(t.Context(), it.InTestRedisRequest("HGETALL", "hash")...)
					return nil
				})
			}
			_, err := transaction(redis.Reference)
			assert.NoError(t, err)
			commands, err := transaction(redis.Candidate)
			if name == "MissingPolicy" {
				assert.Error(t, err)
				return
			}
			assert.NoError(t, err)
			assert.Equal(t, any("saved"), commands[0].(*goredis.Cmd).Val())
			assert.Equal(t, any([]any{"field", "value"}), commands[1].(*goredis.Cmd).Val())
		})
	}
}

func TestRedisReplacementConversionUsesNegotiatedProtocols(t *testing.T) {
	for name, replacement := range map[string]struct {
		script               string
		reference, candidate string
	}{
		"Combine": {reference: "GET", candidate: "MGET", script: `
			egress.redis("MGET")%s.replaces("GET").using((command, [get]) =>
				command.kind === "generic" ? command.arguments.map((key) => get(key)) : null);`},
		"Split": {reference: "MGET", candidate: "GET", script: `
			egress.redis("MGET")%s.replacedBy("GET").using((command, reply, [get]) => {
				if (command.kind === "generic" && Array.isArray(reply)) command.arguments.forEach((key, index) => get(key, reply[index]));
			});`},
	} {
		t.Run(name, func(t *testing.T) {
			for version, test := range map[string]struct {
				reference, candidate int
				modifier             string
				allowed              bool
			}{
				"SameRESP3": {reference: 3, candidate: 3, allowed: true},
				"Strict":    {reference: 3, candidate: 2},
				"Wrong":     {reference: 3, candidate: 2, modifier: `.convertRESP({ reference: 2, candidate: 3 })`},
				"Explicit":  {reference: 3, candidate: 2, modifier: `.convertRESP({ reference: 3, candidate: 2 })`, allowed: true},
				"Reverse":   {reference: 2, candidate: 3, modifier: `.convertRESP({ reference: 2, candidate: 3 })`, allowed: true},
			} {
				t.Run(version, func(t *testing.T) {
					redis := redisMirrorWith(t, `import { egress } from "spectre";`+fmt.Sprintf(replacement.script, test.modifier)).Redis("cache")
					redis.UseRESP(t, test.reference, test.candidate)
					redis.Server.Set("key", "saved")
					assert.NoError(t, redis.Reference.Do(t.Context(), it.InTestRedisRequest(replacement.reference, "key")...).Err())
					reply, err := redis.Candidate.Do(t.Context(), it.InTestRedisRequest(replacement.candidate, "key")...).Result()
					if !test.allowed {
						assert.Error(t, err)
						return
					}
					assert.NoError(t, err)
					var expected any = "saved"
					if name == "Combine" {
						expected = []any{"saved"}
					}
					assert.Equal(t, expected, reply)
				})
			}
		})
	}
}
