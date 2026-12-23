package command

import (
	"github.com/alecthomas/errors"

	"github.com/block/spectre/internal/protocols/redis/resp"
)

// Reply is the shape of the reply that a spelling of a command gets, so a reply to one spelling
// can answer another.
type Reply int

const (
	// Native is the reply that every spelling of the command gets alike.
	Native Reply = iota
	// Flag is 1 when the command changed the key and 0 when it did not, as SETNX replies.
	Flag
	// Applied is OK when the command changed the key and null when it did not, as SET with NX replies.
	Applied
	// Status is OK, as HMSET replies.
	Status
	// Count is how many fields the command added, as HSET replies.
	Count
	// ScoredPairs is flat in RESP2 and an array of member/score pairs in RESP3.
	ScoredPairs
	// FlatScores keeps a flat member/score pair in both protocols, changing only the score's type.
	FlatScores
	// FieldPairs is flat in RESP2 and an array of field/value pairs in RESP3.
	FieldPairs
	// HashReply is a flat array in RESP2 and a map in RESP3.
	HashReply
	// MembersReply is an array in RESP2 and a set in RESP3.
	MembersReply
	// StreamReply is an array of stream/entries pairs in RESP2 and a map in RESP3.
	StreamReply
	// ScoreReply is a bulk string in RESP2 and a double in RESP3.
	ScoreReply
	// ScoresReply holds one nullable score per requested member.
	ScoresReply
	// BlockReply is EXEC's array, which is a null array when WATCH aborts it in RESP2.
	BlockReply
	// OpaqueReply cannot safely change protocol without understanding a script or module's result.
	OpaqueReply
)

// Translate turns the reply to one spelling into the reply that another would have got. Errors
// read alike in every spelling.
func Translate(reply resp.Value, from, to Reply) (resp.Value, error) {
	if from == to || reply.IsError() {
		return reply, nil
	}
	translate, ok := translations[translation{from: from, to: to}]
	if !ok {
		return resp.Value{}, errors.New("the reference's reply does not say what the candidate's spelling of the command replies")
	}
	return translate(reply), nil
}

// ReplyFormat describes a command's spelling and the RESP version that encodes its reply.
type ReplyFormat struct {
	Shape    Reply
	Protocol resp.Version
}

// Replay adapts a reply from this format to the candidate's.
func (f ReplyFormat) Replay(reply resp.Value, to ReplyFormat) (resp.Value, error) {
	translated, err := Translate(reply, f.Shape, to.Shape)
	if err != nil {
		return resp.Value{}, err
	}
	return ProtocolReply(translated, to.Shape, f.Protocol, to.Protocol)
}

// translation is a change of spelling, from the reference's to the candidate's.
type translation struct{ from, to Reply }

// translations turn replies between the spellings that say enough to answer each other.
var translations = map[translation]func(reply resp.Value) resp.Value{ //nolint:gochecknoglobals // A fixed table.
	{from: Flag, to: Applied}: func(reply resp.Value) resp.Value {
		if reply.Kind == resp.Integer && reply.Integer == 1 {
			return resp.OK()
		}
		return resp.NilBulk()
	},
	{from: Applied, to: Flag}: func(reply resp.Value) resp.Value {
		if reply.IsNull() {
			return resp.Int(0)
		}
		return resp.Int(1)
	},
	{from: Count, to: Status}: func(resp.Value) resp.Value { return resp.OK() },
}
