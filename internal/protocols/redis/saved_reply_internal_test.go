package redis

import (
	"testing"

	"github.com/alecthomas/assert/v2"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/protocols/redis/command"
	"github.com/block/spectre/internal/protocols/redis/resp"
	"github.com/block/spectre/internal/protocols/redis/scripted"
)

func TestRedisTransactionProtocolPolicyChecksAbortedAndEmptyBlocks(t *testing.T) {
	allowed := scripted.Resolved{Conversion: Some(scripted.Conversion{Reference: resp.Version3, Candidate: resp.Version2})}
	for name, test := range map[string]struct {
		reply      resp.Value
		shapes     []command.Reply
		candidates []scripted.Resolved
	}{
		"AbortedWithoutPolicy": {reply: resp.Value{Kind: resp.Null}, shapes: []command.Reply{command.Native}, candidates: []scripted.Resolved{{}}},
		"AbortedWithPolicy":    {reply: resp.Value{Kind: resp.Null}, shapes: []command.Reply{command.Native}, candidates: []scripted.Resolved{allowed}},
		"FailedWithoutPolicy":  {reply: resp.Failure("EXECABORT"), shapes: []command.Reply{command.Native}, candidates: []scripted.Resolved{{}}},
		"FailedWithPolicy":     {reply: resp.Failure("EXECABORT"), shapes: []command.Reply{command.Native}, candidates: []scripted.Resolved{allowed}},
		"Empty":                {reply: resp.List()},
	} {
		t.Run(name, func(t *testing.T) {
			saved := savedReply{reply: test.reply, protocol: resp.Version3, shapes: test.shapes, transaction: true}
			_, err := saved.answer(test.shapes, resp.Version2, test.candidates)
			if len(test.candidates) == 0 || !test.candidates[0].Conversion.Ok() {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestRedisReplayChecksProtocolBeforeTheReplyForm(t *testing.T) {
	for name, reply := range map[string]resp.Value{
		"Scalar": resp.Bulk([]byte("saved")),
		"Null":   {Kind: resp.Null},
		"Error":  resp.Failure("WRONGTYPE"),
	} {
		t.Run(name, func(t *testing.T) {
			saved := savedReply{reply: reply, protocol: resp.Version3, shapes: []command.Reply{command.Native}}
			_, err := saved.answer([]command.Reply{command.Native}, resp.Version2, []scripted.Resolved{{}})
			assert.EqualError(t, err, "RESP3 reference reply requires convertRESP({ reference: 3, candidate: 2 }) for a RESP2 candidate")
		})
	}
}
