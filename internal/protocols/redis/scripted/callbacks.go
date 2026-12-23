package scripted

import (
	"github.com/alecthomas/errors"
	"github.com/grafana/sobek"

	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/comparison/rules"
	"github.com/block/spectre/internal/protocols/redis/command"
	"github.com/block/spectre/internal/protocols/redis/resp"
)

// Claim returns the reply of the reference's command with these arguments after the source's name.
type Claim func(arguments []string) (resp.Value, error)

// Replied is a reference command and its reply, which a split splits.
type Replied struct {
	Command command.Command
	Reply   resp.Value
}

// Offer receives a reply that a split offers the candidate's command of the target at index, with its arguments.
type Offer func(index int, arguments []string, reply resp.Value) error

// commandCodec converts commands to and from their payloads.
func commandCodec() rules.Codec[command.Command] {
	return rules.Codec[command.Command]{
		Value: func(scope *javascript.Scope, read command.Command) (sobek.Value, error) {
			return commandValue(scope.Runtime(), read)
		},
		Read: func(scope *javascript.Scope, value sobek.Value) (command.Command, error) {
			return readCommand(scope.Runtime(), value)
		},
	}
}

// replyCodec converts replies to and from RESP2 values.
func replyCodec() rules.Codec[resp.Value] {
	return rules.Codec[resp.Value]{
		Value: func(scope *javascript.Scope, reply resp.Value) (sobek.Value, error) {
			return replyValue(scope.Runtime(), reply), nil
		},
		Read: func(_ *javascript.Scope, value sobek.Value) (resp.Value, error) { return readReply(value) },
	}
}

// scriptClaims are claims as a combine function calls them.
func scriptClaims(claims []Claim) []rules.Claim {
	adapted := make([]rules.Claim, 0, len(claims))
	for _, claim := range claims {
		adapted = append(adapted, func(scope *javascript.Scope, arguments []sobek.Value) (sobek.Value, error) {
			reply, err := claim(texts(arguments))
			if err != nil {
				return nil, err
			}
			return replyValue(scope.Runtime(), reply), nil
		})
	}
	return adapted
}

// scriptOffers are the offers to each target as a split function calls them: arguments, then a reply.
func scriptOffers(targets int, offer Offer) []rules.Offer {
	adapted := make([]rules.Offer, 0, targets)
	for target := range targets {
		adapted = append(adapted, func(_ *javascript.Scope, arguments []sobek.Value) error {
			last := len(arguments) - 1
			if last < 0 {
				return errors.New("an offer requires a reply after its arguments")
			}
			reply, err := readReply(arguments[last])
			if err != nil {
				return err
			}
			return offer(target, texts(arguments[:last]), reply)
		})
	}
	return adapted
}

// texts are a call's arguments as strings.
func texts(arguments []sobek.Value) []string {
	read := make([]string, 0, len(arguments))
	for _, argument := range arguments {
		read = append(read, argument.String())
	}
	return read
}
