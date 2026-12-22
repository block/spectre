package command_test

import (
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/block/spectre/internal/protocols/redis/command"
	"github.com/block/spectre/internal/protocols/redis/resp"
)

func TestCommandRepliesKeepTheirStructureAcrossProtocols(t *testing.T) {
	key, value := resp.Bulk([]byte("key")), resp.Bulk([]byte("value"))
	score := resp.Value{Kind: resp.Double, Text: []byte("1.5")}
	for name, test := range map[string]struct {
		arguments []string
		resp3     resp.Value
		resp2     resp.Value
	}{
		"ScoredRange":    {arguments: []string{"ZRANGE", "key", "0", "-1", "WITHSCORES"}, resp3: resp.List(resp.List(key, score)), resp2: resp.List(key, resp.Bulk([]byte("1.5")))},
		"ScoredPopCount": {arguments: []string{"ZPOPMIN", "key", "1"}, resp3: resp.List(resp.List(key, score)), resp2: resp.List(key, resp.Bulk([]byte("1.5")))},
		"ScoredPop":      {arguments: []string{"ZPOPMAX", "key"}, resp3: resp.List(key, score), resp2: resp.List(key, resp.Bulk([]byte("1.5")))},
		"Hash":           {arguments: []string{"HGETALL", "key"}, resp3: resp.Value{Kind: resp.Map, Elements: []resp.Value{key, value}}, resp2: resp.List(key, value)},
		"Fields":         {arguments: []string{"HRANDFIELD", "key", "1", "WITHVALUES"}, resp3: resp.List(resp.List(key, value)), resp2: resp.List(key, value)},
		"Set":            {arguments: []string{"SMEMBERS", "key"}, resp3: resp.Value{Kind: resp.Set, Elements: []resp.Value{value}}, resp2: resp.List(value)},
		"Streams":        {arguments: []string{"XREAD", "STREAMS", "key", "0"}, resp3: resp.Value{Kind: resp.Map, Elements: []resp.Value{key, resp.List(value)}}, resp2: resp.List(resp.List(key, resp.List(value)))},
		"EmptyStreams":   {arguments: []string{"XREAD", "STREAMS", "key", "0"}, resp3: resp.Value{Kind: resp.Null}, resp2: resp.Value{Kind: resp.Array, Nil: true}},
		"Score":          {arguments: []string{"ZSCORE", "key", "member"}, resp3: score, resp2: resp.Bulk([]byte("1.5"))},
		"Scores":         {arguments: []string{"ZMSCORE", "key", "a", "b"}, resp3: resp.List(score, resp.Value{Kind: resp.Null}), resp2: resp.List(resp.Bulk([]byte("1.5")), resp.NilBulk())},
	} {
		t.Run(name, func(t *testing.T) {
			_, shape := command.Read(arguments(test.arguments...))
			resp2, err := command.ProtocolReply(test.resp3, shape, resp.Version3, resp.Version2)
			assert.NoError(t, err)
			assert.Equal(t, test.resp2, resp2)
			resp3, err := command.ProtocolReply(test.resp2, shape, resp.Version2, resp.Version3)
			assert.NoError(t, err)
			assert.Equal(t, test.resp3, resp3)
		})
	}
}

func TestOpaqueRepliesRefuseToChangeProtocol(t *testing.T) {
	_, shape := command.Read(arguments("EVAL", "return redis.call('GET', KEYS[1])", "1", "key"))
	_, err := command.ProtocolReply(resp.List(resp.Int(1)), shape, resp.Version3, resp.Version2)
	assert.EqualError(t, err, "the command's reply cannot safely change RESP protocol")
}

func TestReplyOptionsDoNotMatchKeysOrMembers(t *testing.T) {
	for name, words := range map[string][]string{
		"RangeKey":   {"ZRANGE", "WITHSCORES", "0", "-1"},
		"UnionKey":   {"ZUNION", "1", "WITHSCORES"},
		"RankMember": {"ZRANK", "key", "WITHSCORE"},
		"HashKey":    {"HRANDFIELD", "WITHVALUES", "1"},
	} {
		t.Run(name, func(t *testing.T) {
			_, shape := command.Read(arguments(words...))
			assert.Equal(t, command.Native, shape)
		})
	}
}

func TestScriptArgumentsRestoreTheirWireBytes(t *testing.T) {
	for name, key := range map[string]string{"Text": "key", "Binary": "\xff\x00", "LeadingNul": "\x00key"} {
		t.Run(name, func(t *testing.T) {
			read, _ := command.Read(arguments("GET", key))
			generic := read.(command.Generic)
			restored, err := command.Arguments(generic.Name, generic.Arguments)
			assert.NoError(t, err)
			assert.Equal(t, arguments("GET", key), restored)
		})
	}
}
