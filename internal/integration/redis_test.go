//go:build integration

package integration_test

import (
	"testing"

	"github.com/alecthomas/assert/v2"
	goredis "github.com/redis/go-redis/v9"

	"github.com/block/spectre/internal/integration/it"
	"github.com/block/spectre/internal/model"
)

// redisScript names fee plan reads by their pattern, so keys never reach routes.
const redisScript = `
	import { egress } from "spectre";

	egress.redis("GET fee_plan:{merchant}").match();
`

const feePlanRoute = "GET fee_plan:{merchant}"

func redisMirror(t *testing.T) *it.Mirror {
	t.Helper()
	return redisMirrorWith(t, redisScript)
}

func redisMirrorWith(t *testing.T, script string) *it.Mirror {
	t.Helper()
	return it.Start(t,
		it.Scripts(script),
		it.WithRedis(),
		it.Reference(sampleService()),
		it.Candidate(sampleService()),
	)
}

func TestRedisCandidateGetsTheReferenceReply(t *testing.T) {
	m := redisMirror(t)
	redis := m.Redis("cache")
	redis.Server.Set("fee_plan:7", "flat")

	reply, err := redis.Reference.Do(t.Context(), it.InTestRedisRequest("GET", "fee_plan:7")...).Text()
	assert.NoError(t, err)
	assert.Equal(t, "flat", reply)
	// The candidate's command never reaches Redis, so it reads what the reference read.
	redis.Server.Set("fee_plan:7", "tiered")
	reply, err = redis.Candidate.Do(t.Context(), it.InTestRedisRequest("GET", "fee_plan:7")...).Text()
	assert.NoError(t, err)
	assert.Equal(t, "flat", reply)
}

func TestRedisSpellingsOfOneCommandPair(t *testing.T) {
	for name, test := range map[string]struct {
		reference, candidate []any
		expected             any
	}{
		"SetWithExpiry": {reference: []any{"SETEX", "k", "60", "v"}, candidate: []any{"SET", "k", "v", "EX", "60"}, expected: "OK"},
		"SetIfAbsent":   {reference: []any{"SETNX", "k", "v"}, candidate: []any{"SET", "k", "v", "NX"}, expected: "OK"},
		"SetIfAbsentAs": {reference: []any{"SET", "k", "v", "NX"}, candidate: []any{"SETNX", "k", "v"}, expected: int64(1)},
	} {
		t.Run(name, func(t *testing.T) {
			redis := redisMirror(t).Redis("cache")

			assert.NoError(t, redis.Reference.Do(t.Context(), it.InTestRedisRequest(test.reference...)...).Err())
			reply, err := redis.Candidate.Do(t.Context(), it.InTestRedisRequest(test.candidate...)...).Result()
			assert.NoError(t, err)
			assert.Equal(t, test.expected, reply)
		})
	}
}

func TestRedisConflictingSetOptionsCannotClaimSuccessfulReplies(t *testing.T) {
	for name, test := range map[string]struct {
		reference []any
		candidate []any
	}{
		"Conditions": {reference: []any{"SET", "k", "v", "XX"}, candidate: []any{"SET", "k", "v", "NX", "XX"}},
		"Expiries":   {reference: []any{"SET", "k", "v", "PX", "1000"}, candidate: []any{"SET", "k", "v", "EX", "1", "PX", "1000"}},
	} {
		t.Run(name, func(t *testing.T) {
			redis := redisMirror(t).Redis("cache")
			assert.NoError(t, redis.Server.Set("k", "previous"))
			reply, err := redis.Reference.Do(t.Context(), it.InTestRedisRequest(test.reference...)...).Text()
			assert.NoError(t, err)
			assert.Equal(t, "OK", reply)
			err = redis.Candidate.Do(t.Context(), it.InTestRedisRequest(test.candidate...)...).Err()
			assert.EqualError(t, err, "ERR SPECTRE: no matching reference reply")
		})
	}
}

func TestRedisRESP2CandidateReadsTheReferenceRESP3Reply(t *testing.T) {
	redis := redisMirrorWith(t, `import { egress } from "spectre";
        egress.redis.convertRESP({ reference: 3, candidate: 2 });
        egress.redis("HGETALL").match();`).Redis("cache")
	redis.UseRESP(t, 3, 2)
	redis.Server.HSet("fee_plans", "7", "flat")

	assert.NoError(t, redis.Reference.Do(t.Context(), it.InTestRedisRequest("HGETALL", "fee_plans")...).Err())
	reply, err := redis.Candidate.Do(t.Context(), it.InTestRedisRequest("HGETALL", "fee_plans")...).Result()
	assert.NoError(t, err)
	assert.Equal(t, any([]any{"7", "flat"}), reply)
}

func TestRedisScoredRepliesChangeProtocol(t *testing.T) {
	redis := redisMirrorWith(t, `import { egress } from "spectre";
        egress.redis.convertRESP({ reference: 3, candidate: 2 });`).Redis("cache")
	redis.UseRESP(t, 3, 2)
	redis.Server.ZAdd("scores", 1.5, "member")
	assert.NoError(t, redis.Reference.Do(t.Context(), it.InTestRedisRequest("ZRANGE", "scores", "0", "-1", "WITHSCORES")...).Err())
	reply, err := redis.Candidate.Do(t.Context(), it.InTestRedisRequest("ZRANGE", "scores", "0", "-1", "WITHSCORES")...).Result()
	assert.NoError(t, err)
	assert.Equal(t, any([]any{"member", "1.5"}), reply)
}

func TestRedisSocketRepliesStayWithTheirDependency(t *testing.T) {
	for name, script := range map[string]string{
		"Commands": redisScript + `egress.redis.convertRESP({ reference: 3, candidate: 2 });`,
		"Replacements": `import { egress } from "spectre";
			egress.redis.convertRESP({ reference: 3, candidate: 2 });
			egress.redis("MGET").replaces("GET").using((command, [get]) =>
				command.kind === "generic" ? command.arguments.map((key) => get(key)) : null);`,
	} {
		t.Run(name, func(t *testing.T) {
			m := it.Start(t, it.Scripts(script), it.WithRedisSocket("primary"), it.WithRedisSocket("replica"), it.Reference(sampleService()), it.Candidate(sampleService()))
			primary, replica := m.Redis("primary"), m.Redis("replica")
			primary.UseRESP(t, 3, 2)
			replica.UseRESP(t, 3, 2)
			primary.Server.Set("key", "fresh")
			replica.Server.Set("key", "stale")
			assert.NoError(t, primary.Reference.Do(t.Context(), it.InTestRedisRequest("GET", "key")...).Err())
			assert.NoError(t, replica.Reference.Do(t.Context(), it.InTestRedisRequest("GET", "key")...).Err())
			candidate := "GET"
			var stale, fresh any = "stale", "fresh"
			if name == "Replacements" {
				candidate, stale, fresh = "MGET", []any{"stale"}, []any{"fresh"}
			}
			reply, err := replica.Candidate.Do(t.Context(), it.InTestRedisRequest(candidate, "key")...).Result()
			assert.NoError(t, err)
			assert.Equal(t, stale, reply)
			reply, err = primary.Candidate.Do(t.Context(), it.InTestRedisRequest(candidate, "key")...).Result()
			assert.NoError(t, err)
			assert.Equal(t, fresh, reply)
		})
	}
}

func TestRedisTransactionsPairAsOne(t *testing.T) {
	redis := redisMirror(t).Redis("cache")
	transaction := func(client *goredis.Client) []any {
		// The candidate's WATCH needs no request, as it is answered without pairing.
		assert.NoError(t, client.Do(t.Context(), "WATCH", "counter").Err())
		commands, err := client.TxPipelined(t.Context(), func(pipe goredis.Pipeliner) error {
			pipe.Do(t.Context(), it.InTestRedisRequest("SET", "counter", "1")...)
			pipe.Do(t.Context(), it.InTestRedisRequest("INCR", "counter")...)
			return nil
		})
		assert.NoError(t, err)
		replies := make([]any, len(commands))
		for index, sent := range commands {
			replies[index] = sent.(*goredis.Cmd).Val()
		}
		return replies
	}

	assert.Equal(t, []any{"OK", int64(2)}, transaction(redis.Reference))
	redis.Server.Set("counter", "40")
	assert.Equal(t, []any{"OK", int64(2)}, transaction(redis.Candidate))
}

func TestRedisTransactionsQueueConnectionCommands(t *testing.T) {
	redis := redisMirror(t).Redis("cache")
	redis.Server.Select(1)
	redis.Server.Set("key", "database one")
	transaction := func(client *goredis.Client) []any {
		t.Helper()
		session := client.Conn()
		defer session.Close()
		commands, err := session.TxPipelined(t.Context(), func(pipe goredis.Pipeliner) error {
			pipe.Do(t.Context(), "PING")
			pipe.Do(t.Context(), "ECHO", "echo")
			pipe.Do(t.Context(), "UNWATCH")
			pipe.Do(t.Context(), "SELECT", "1")
			pipe.Do(t.Context(), it.InTestRedisRequest("GET", "key")...)
			return nil
		})
		assert.NoError(t, err)
		replies := make([]any, len(commands))
		for index, sent := range commands {
			replies[index] = sent.(*goredis.Cmd).Val()
		}
		reply, err := session.Do(t.Context(), it.InTestRedisRequest("GET", "key")...).Text()
		assert.NoError(t, err)
		assert.Equal(t, "database one", reply)
		return replies
	}
	assert.Equal(t, []any{"PONG", "echo", "OK", "OK", "database one"}, transaction(redis.Reference))
	assert.Equal(t, []any{"PONG", "echo", "OK", "OK", "database one"}, transaction(redis.Candidate))
}

func TestRedisTransactionsRefuseUnsupportedRules(t *testing.T) {
	for name, action := range map[string]string{
		"Ignore":   `.ignore()`,
		"Optional": `.optional().match()`,
		"Combine":  `.replaces("GET source:*").using(() => null)`,
		"Split":    `.replacedBy("GET target:*").using(() => {})`,
	} {
		t.Run(name, func(t *testing.T) {
			m := redisMirrorWith(t, `import { egress } from "spectre"; egress.redis("GET")`+action+`;`)
			transaction := func(client *goredis.Client) error {
				_, err := client.TxPipelined(t.Context(), func(pipe goredis.Pipeliner) error {
					pipe.Do(t.Context(), it.InTestRedisRequest("GET", "key")...)
					return nil
				})
				return err
			}
			m.Redis("cache").Server.Set("key", "value")
			assert.NoError(t, transaction(m.Redis("cache").Reference))
			assert.Error(t, transaction(m.Redis("cache").Candidate))
			m.ExpectQuarantine(it.RedisQuarantine(model.QuarantineUnable, "GET", "optional, ignore and replacement rules inside MULTI are not supported"))
		})
	}
}

func TestRedisReplacementsRestoreBinaryKeys(t *testing.T) {
	for name, script := range map[string]string{
		"Combine": `egress.redis("MGET").replaces("GET").using((command, [get]) =>
			command.kind === "generic" ? command.arguments.map((key) => get(key)) : null);`,
		"Split": `egress.redis("MGET").replacedBy("GET").using((command, reply, [get]) => {
			if (command.kind === "generic" && Array.isArray(reply)) command.arguments.forEach((key, index) => get(key, reply[index]));
		});`,
	} {
		t.Run(name, func(t *testing.T) {
			redis := redisMirrorWith(t, `import { egress } from "spectre";`+script).Redis("cache")
			redis.Server.Set("\xff\x00", "binary")
			redis.Server.Set("\x00key", "nul")
			reference, candidate := "GET", "MGET"
			if name == "Split" {
				reference, candidate = candidate, reference
			}
			for key, value := range map[string]string{"\xff\x00": "binary", "\x00key": "nul"} {
				assert.NoError(t, redis.Reference.Do(t.Context(), it.InTestRedisRequest(reference, key)...).Err())
				reply, err := redis.Candidate.Do(t.Context(), it.InTestRedisRequest(candidate, key)...).Result()
				assert.NoError(t, err)
				var expected any = value
				if candidate == "MGET" {
					expected = []any{value}
				}
				assert.Equal(t, expected, reply)
			}
		})
	}
}

func TestRedisCandidateCommandTheReferenceNeverSentQuarantines(t *testing.T) {
	m := redisMirror(t)

	err := m.Redis("cache").Candidate.Do(t.Context(), it.InTestRedisRequest("GET", "fee_plan:99")...).Err()
	assert.EqualError(t, err, "ERR SPECTRE: no matching reference reply")
	m.ExpectQuarantine(it.RedisQuarantine(model.QuarantineUnmatched, feePlanRoute, "no matching reference request within 500ms"))
}

func TestRedisCandidateCommandWithoutRequestIDQuarantines(t *testing.T) {
	m := redisMirror(t)

	assert.Error(t, m.Redis("cache").Candidate.Do(t.Context(), "GET", "fee_plan:7").Err())
	m.ExpectQuarantine(it.RedisQuarantine(model.QuarantinePairing, feePlanRoute, "candidate request carries no SPECTRE request ID"))
}

func TestRedisBlockingCommandQuarantines(t *testing.T) {
	m := redisMirror(t)

	err := m.Redis("cache").Candidate.Do(t.Context(), it.InTestRedisRequest("BLPOP", "queue", "0")...).Err()
	assert.EqualError(t, err, "ERR SPECTRE: BLPOP is not supported, because it blocks")
	m.ExpectQuarantine(it.RedisQuarantine(model.QuarantineUnable, "BLPOP", "BLPOP is not supported, because it blocks"))
}

func TestRedisMapRulesPairRenamedKeys(t *testing.T) {
	redis := redisMirrorWith(t, `
		import { egress } from "spectre";

		egress.redis("GET feeplan:*").map((command) =>
			command.kind === "generic" ? { ...command, arguments: [command.arguments[0].replace("feeplan:", "fee_plan:")] } : command);
		egress.redis("GET fee_plan:{merchant}").match();
	`).Redis("cache")
	redis.Server.Set("fee_plan:7", "flat")

	assert.NoError(t, redis.Reference.Do(t.Context(), it.InTestRedisRequest("GET", "fee_plan:7")...).Err())
	reply, err := redis.Candidate.Do(t.Context(), it.InTestRedisRequest("GET", "feeplan:7")...).Text()
	assert.NoError(t, err)
	assert.Equal(t, "flat", reply)
}

func TestRedisMatchRulesPairNormalisedCommands(t *testing.T) {
	redis := redisMirrorWith(t, `
		import { egress } from "spectre";

		egress.redis("SET fee_plan:*").match((command) =>
			command.kind === "set" ? { ...command, value: JSON.stringify(JSON.parse(command.value), ["a", "b"]) } : command);
	`).Redis("cache")

	assert.NoError(t, redis.Reference.Do(t.Context(), it.InTestRedisRequest("SET", "fee_plan:7", `{"b":1,"a":2}`)...).Err())
	reply, err := redis.Candidate.Do(t.Context(), it.InTestRedisRequest("SET", "fee_plan:7", `{"a":2,"b":1}`)...).Text()
	assert.NoError(t, err)
	assert.Equal(t, "OK", reply)
}

const sessionScript = `
	import { egress } from "spectre";

	egress.redis("SET session:*").compare({ expireMs: 1000 });
`

func TestRedisCompareRulesAllowExpiriesWithinTolerance(t *testing.T) {
	redis := redisMirrorWith(t, sessionScript).Redis("cache")

	assert.NoError(t, redis.Reference.Do(t.Context(), it.InTestRedisRequest("SET", "session:1", "v", "PX", "60000")...).Err())
	reply, err := redis.Candidate.Do(t.Context(), it.InTestRedisRequest("SETEX", "session:1", "59", "v")...).Text()
	assert.NoError(t, err)
	assert.Equal(t, "OK", reply)
}

func TestRedisCompareRulesQuarantineExpiriesBeyondTolerance(t *testing.T) {
	m := redisMirrorWith(t, sessionScript)
	redis := m.Redis("cache")

	assert.NoError(t, redis.Reference.Do(t.Context(), it.InTestRedisRequest("SET", "session:1", "v", "PX", "60000")...).Err())
	assert.Error(t, redis.Candidate.Do(t.Context(), it.InTestRedisRequest("SET", "session:1", "v", "PX", "50000")...).Err())
	m.ExpectQuarantine(it.RedisQuarantine(model.QuarantineDivergent, "SET session:*", "candidate command differs from the reference command it pairs with"))
}

func TestRedisIgnoredCommandsAreNeverPaired(t *testing.T) {
	m := redisMirrorWith(t, `
		import { egress } from "spectre";

		egress.redis("INCR hits").ignore();
	`)
	redis := m.Redis("cache")

	assert.NoError(t, redis.Reference.Do(t.Context(), it.InTestRedisRequest("INCR", "hits")...).Err())
	assert.Error(t, redis.Candidate.Do(t.Context(), it.InTestRedisRequest("INCR", "hits")...).Err())
	m.ExpectQuarantine(it.RedisQuarantine(model.QuarantineUnmatched, "INCR hits", "candidate sent a command whose rule ignores the reference's"))
}

func TestRedisCandidateCommandCombinesReferenceReplies(t *testing.T) {
	redis := redisMirrorWith(t, `
		import { egress } from "spectre";

		egress.redis("MGET").replaces("GET fee_plan:*").using((command, [get]) =>
			command.kind === "generic" ? command.arguments.map((key) => get(key)) : null);
	`).Redis("cache")
	redis.Server.Set("fee_plan:7", "flat")

	assert.NoError(t, redis.Reference.Do(t.Context(), it.InTestRedisRequest("GET", "fee_plan:7")...).Err())
	assert.IsError(t, redis.Reference.Do(t.Context(), it.InTestRedisRequest("GET", "fee_plan:8")...).Err(), goredis.Nil)
	reply, err := redis.Candidate.Do(t.Context(), it.InTestRedisRequest("MGET", "fee_plan:7", "fee_plan:8")...).Result()
	assert.NoError(t, err)
	assert.Equal(t, any([]any{"flat", nil}), reply)
}

func TestRedisReferenceReplySplitsIntoCandidateReplies(t *testing.T) {
	redis := redisMirrorWith(t, `
		import { egress } from "spectre";

		egress.redis("MGET").replacedBy("GET fee_plan:*").using((command, reply, [get]) => {
			if (command.kind === "generic" && Array.isArray(reply)) {
				command.arguments.forEach((key, index) => get(key, reply[index]));
			}
		});
	`).Redis("cache")
	redis.Server.Set("fee_plan:7", "flat")

	assert.NoError(t, redis.Reference.Do(t.Context(), it.InTestRedisRequest("MGET", "fee_plan:7", "fee_plan:8")...).Err())
	reply, err := redis.Candidate.Do(t.Context(), it.InTestRedisRequest("GET", "fee_plan:7")...).Text()
	assert.NoError(t, err)
	assert.Equal(t, "flat", reply)
	assert.IsError(t, redis.Candidate.Do(t.Context(), it.InTestRedisRequest("GET", "fee_plan:8")...).Err(), goredis.Nil)
}
