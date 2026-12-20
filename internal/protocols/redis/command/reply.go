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
