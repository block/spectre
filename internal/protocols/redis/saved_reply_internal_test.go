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
	policy := Some(scripted.Conversion{Reference: resp.Version3, Candidate: resp.Version2})
	for name, test := range map[string]struct {
		reply    resp.Value
		shapes   []command.Reply
		expected resp.Value
	}{
		"Aborted": {reply: resp.Value{Kind: resp.Null}, shapes: []command.Reply{command.Native}, expected: resp.Value{Kind: resp.Array, Nil: true}},
		"Failed":  {reply: resp.Failure("EXECABORT"), shapes: []command.Reply{command.Native}, expected: resp.Failure("EXECABORT")},
		"Empty":   {reply: resp.List(), expected: resp.List()},
	} {
		t.Run(name, func(t *testing.T) {
			saved := savedReply{reply: test.reply, protocol: resp.Version3, shapes: test.shapes, transaction: true}
			_, err := (&Server{}).answer(&saved, test.shapes, resp.Version2)
			assert.Error(t, err)
			reply, err := (&Server{conversion: policy}).answer(&saved, test.shapes, resp.Version2)
			assert.NoError(t, err)
			assert.Equal(t, test.expected, reply)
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
			_, err := (&Server{}).answer(&saved, []command.Reply{command.Native}, resp.Version2)
			assert.EqualError(t, err, "RESP3 reference reply requires egress.redis.convertRESP({ reference: 3, candidate: 2 }) for a RESP2 candidate")
		})
	}
}
