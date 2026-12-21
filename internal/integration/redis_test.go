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
	redis := m.Redis()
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
			redis := redisMirror(t).Redis()

			assert.NoError(t, redis.Reference.Do(t.Context(), it.InTestRedisRequest(test.reference...)...).Err())
			reply, err := redis.Candidate.Do(t.Context(), it.InTestRedisRequest(test.candidate...)...).Result()
			assert.NoError(t, err)
			assert.Equal(t, test.expected, reply)
		})
	}
}

func TestRedisRESP2CandidateReadsTheReferenceRESP3Reply(t *testing.T) {
	redis := redisMirror(t).Redis()
	redis.Server.HSet("fee_plans", "7", "flat")

	assert.NoError(t, redis.Reference.Do(t.Context(), it.InTestRedisRequest("HGETALL", "fee_plans")...).Err())
	reply, err := redis.Candidate.Do(t.Context(), it.InTestRedisRequest("HGETALL", "fee_plans")...).Result()
	assert.NoError(t, err)
	assert.Equal(t, any([]any{"7", "flat"}), reply)
}

func TestRedisTransactionsPairAsOne(t *testing.T) {
	redis := redisMirror(t).Redis()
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

func TestRedisCandidateCommandTheReferenceNeverSentQuarantines(t *testing.T) {
	m := redisMirror(t)

	err := m.Redis().Candidate.Do(t.Context(), it.InTestRedisRequest("GET", "fee_plan:99")...).Err()
	assert.EqualError(t, err, "ERR SPECTRE: no matching reference reply")
	m.ExpectQuarantine(it.RedisQuarantine(model.QuarantineUnmatched, feePlanRoute, "no matching reference request within 500ms"))
}

func TestRedisCandidateCommandWithoutRequestIDQuarantines(t *testing.T) {
	m := redisMirror(t)

	assert.Error(t, m.Redis().Candidate.Do(t.Context(), "GET", "fee_plan:7").Err())
	m.ExpectQuarantine(it.RedisQuarantine(model.QuarantinePairing, feePlanRoute, "candidate request carries no SPECTRE request ID"))
}

func TestRedisBlockingCommandQuarantines(t *testing.T) {
	m := redisMirror(t)

	err := m.Redis().Candidate.Do(t.Context(), it.InTestRedisRequest("BLPOP", "queue", "0")...).Err()
	assert.EqualError(t, err, "ERR SPECTRE: BLPOP is not supported, because it blocks")
	m.ExpectQuarantine(it.RedisQuarantine(model.QuarantineUnable, "BLPOP", "BLPOP is not supported, because it blocks"))
}

func TestRedisMapRulesPairRenamedKeys(t *testing.T) {
	redis := redisMirrorWith(t, `
		import { egress } from "spectre";

		egress.redis("GET feeplan:*").map((command) =>
			command.kind === "generic" ? { ...command, arguments: [command.arguments[0].replace("feeplan:", "fee_plan:")] } : command);
		egress.redis("GET fee_plan:{merchant}").match();
	`).Redis()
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
	`).Redis()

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
	redis := redisMirrorWith(t, sessionScript).Redis()

	assert.NoError(t, redis.Reference.Do(t.Context(), it.InTestRedisRequest("SET", "session:1", "v", "PX", "60000")...).Err())
	reply, err := redis.Candidate.Do(t.Context(), it.InTestRedisRequest("SETEX", "session:1", "59", "v")...).Text()
	assert.NoError(t, err)
	assert.Equal(t, "OK", reply)
}

func TestRedisCompareRulesQuarantineExpiriesBeyondTolerance(t *testing.T) {
	m := redisMirrorWith(t, sessionScript)
	redis := m.Redis()

	assert.NoError(t, redis.Reference.Do(t.Context(), it.InTestRedisRequest("SET", "session:1", "v", "PX", "60000")...).Err())
	assert.Error(t, redis.Candidate.Do(t.Context(), it.InTestRedisRequest("SET", "session:1", "v", "PX", "50000")...).Err())
	m.ExpectQuarantine(it.RedisQuarantine(model.QuarantineDivergent, "SET session:*", "candidate command differs from the reference command it pairs with"))
}

func TestRedisIgnoredCommandsAreNeverPaired(t *testing.T) {
	m := redisMirrorWith(t, `
		import { egress } from "spectre";

		egress.redis("INCR hits").ignore();
	`)
	redis := m.Redis()

	assert.NoError(t, redis.Reference.Do(t.Context(), it.InTestRedisRequest("INCR", "hits")...).Err())
	assert.Error(t, redis.Candidate.Do(t.Context(), it.InTestRedisRequest("INCR", "hits")...).Err())
	m.ExpectQuarantine(it.RedisQuarantine(model.QuarantineUnmatched, "INCR hits", "candidate sent a command whose rule ignores the reference's"))
}

func TestRedisCandidateCommandCombinesReferenceReplies(t *testing.T) {
	redis := redisMirrorWith(t, `
		import { egress } from "spectre";

		egress.redis("MGET").replaces("GET fee_plan:*").using((command, [get]) =>
			command.kind === "generic" ? command.arguments.map((key) => get(key)) : null);
	`).Redis()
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

		egress.redis.commands("GET fee_plan:*").replaces("MGET").using((command, reply, [get]) => {
			if (command.kind === "generic" && Array.isArray(reply)) {
				command.arguments.forEach((key, index) => get(key, reply[index]));
			}
		});
	`).Redis()
	redis.Server.Set("fee_plan:7", "flat")

	assert.NoError(t, redis.Reference.Do(t.Context(), it.InTestRedisRequest("MGET", "fee_plan:7", "fee_plan:8")...).Err())
	reply, err := redis.Candidate.Do(t.Context(), it.InTestRedisRequest("GET", "fee_plan:7")...).Text()
	assert.NoError(t, err)
	assert.Equal(t, "flat", reply)
	assert.IsError(t, redis.Candidate.Do(t.Context(), it.InTestRedisRequest("GET", "fee_plan:8")...).Err(), goredis.Nil)
}
