package command

import (
	"bytes"
	"encoding/json"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
)

// Compared is a command that a compare rule pairs by its name and first key, and whose other
// arguments it checks once paired.
type Compared struct {
	Name string         `json:"name"`
	Key  Option[string] `json:"key,omitzero"`
}

// CommandName is the name of the compared command.
func (c Compared) CommandName() string { return c.Name }

// FirstKey is the compared command's first key.
func (c Compared) FirstKey() Option[string] { return c.Key }

func (Compared) command() {}

// MarshalJSON writes the command with its kind.
func (c Compared) MarshalJSON() ([]byte, error) {
	type plain Compared
	return withKind("compared", plain(c))
}

// ComparedOf is what a compare rule pairs a command by.
func ComparedOf(read Command) Compared {
	return Compared{Name: read.CommandName(), Key: read.FirstKey()}
}

// Decode reads a command that a script returned, as Command's JSON writes it.
func Decode(data []byte) (Command, error) {
	var kind struct {
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal(data, &kind); err != nil {
		return nil, errors.New("a Redis command must be an object")
	}
	switch kind.Kind {
	case "set":
		return decodeAs[Set](data)
	case "hset":
		return decodeAs[HSet](data)
	case "del":
		return decodeAs[Del](data)
	case "expire":
		return decodeAs[Expire](data)
	case "generic":
		return decodeAs[Generic](data)
	case "compared":
		return decodeAs[Compared](data)
	}
	return nil, errors.Errorf("a Redis command's kind must be set, hset, del, expire, generic or compared, not %q", kind.Kind)
}

// decodeAs reads a command's fields strictly, without its kind.
func decodeAs[T Command](data []byte) (Command, error) {
	var fields map[string]json.RawMessage //nolint:noany // The kind is removed before the fields are read strictly as T.
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, errors.WithStack(err)
	}
	delete(fields, "kind")
	rest, err := json.Marshal(fields)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(rest))
	decoder.DisallowUnknownFields()
	var read T
	if err := decoder.Decode(&read); err != nil {
		return nil, errors.Wrap(err, "read Redis command")
	}
	return read, nil
}
