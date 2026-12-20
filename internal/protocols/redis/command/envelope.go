package command

import (
	"bytes"
	"strings"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"go.jetify.com/typeid"

	"github.com/block/spectre/internal/engine"
)

// envelope is the command that carries a mirrored request's ID: SPECTRE.EXEC <id> <command> <arguments...>.
const envelope = "SPECTRE.EXEC"

// Sent is a command as a client sent it, with any envelope removed.
type Sent struct {
	// Arguments are the command's name and arguments, without the envelope.
	Arguments [][]byte
	// RequestID is the request the envelope named.
	RequestID Option[engine.RequestID]
	// Malformed explains why the envelope is unreadable. Its text never quotes the ID.
	Malformed Option[error]
	// Wrapped reports whether the command came in an envelope, so it cannot be relayed as sent.
	Wrapped bool
}

// Unwrap removes the envelope from a command's arguments, if it has one.
func Unwrap(arguments [][]byte) Sent {
	if len(arguments) == 0 || !strings.EqualFold(string(arguments[0]), envelope) {
		return Sent{Arguments: arguments}
	}
	if len(arguments) < 3 {
		// Relayed as sent, Redis refuses it as an unknown command.
		return Sent{Arguments: arguments, Malformed: Some(errors.New("SPECTRE.EXEC needs a request ID and a command"))}
	}
	sent := Sent{Arguments: arguments[2:], Wrapped: true}
	id, err := typeid.Parse[engine.RequestID](string(bytes.TrimSpace(arguments[1])))
	if err != nil {
		sent.Malformed = Some(errors.New("command carries a malformed SPECTRE request ID"))
		return sent
	}
	sent.RequestID = Some(id)
	return sent
}

// Name is the command's name in upper case.
func (s Sent) Name() string {
	return Name(s.Arguments)
}

// Name is the upper-case name of the command whose arguments are given.
func Name(arguments [][]byte) string {
	if len(arguments) == 0 {
		return ""
	}
	return strings.ToUpper(string(arguments[0]))
}
