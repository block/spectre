package redis

import (
	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/engine"
	"github.com/block/spectre/internal/protocols/redis/command"
	"github.com/block/spectre/internal/protocols/redis/resp"
)

// block is a MULTI block that a connection has opened, whose commands pair as one.
type block struct {
	requestIDs  []engine.RequestID
	malformed   Option[error]
	commands    []command.Command
	replies     []command.Reply
	connections []queuedConnection
}

// queuedConnection is a connection change and the position of its EXEC result.
type queuedConnection struct {
	index     int
	arguments [][]byte
}

// newBlock opens a block with the MULTI command that opened it.
func newBlock(opened command.Sent) *block {
	b := &block{}
	b.note(opened)
	return b
}

// note keeps the request ID that a command of the block names, from MULTI to EXEC.
func (b *block) note(sent command.Sent) {
	if malformed, ok := sent.Malformed.Get(); ok {
		b.malformed = Some(malformed)
	}
	if requestID, ok := sent.RequestID.Get(); ok {
		b.requestIDs = append(b.requestIDs, requestID)
	}
}

// queue adds a command to the block.
func (b *block) queue(sent command.Sent, read command.Command, shape command.Reply) {
	b.note(sent)
	if class, _ := command.Classify(sent.Arguments); class == command.Connection {
		b.connections = append(b.connections, queuedConnection{index: len(b.commands), arguments: sent.Arguments})
	}
	b.commands = append(b.commands, read)
	b.replies = append(b.replies, shape)
}

// shapes are the reply shapes of the spellings of the block's commands.
func (b *block) shapes() []command.Reply {
	return b.replies
}

// queued are the block's commands, as read.
func (b *block) queued() []command.Command {
	return b.commands
}

// followConnections applies successful queued connection commands only after EXEC has run them.
func (b *block) followConnections(replies []resp.Value, follow func(arguments [][]byte)) {
	if len(replies) != len(b.commands) {
		return
	}
	for _, connection := range b.connections {
		if !replies[connection.index].IsError() {
			follow(connection.arguments)
		}
	}
}

// requestID is the request that the block's commands name, or why they name no valid one.
func (b *block) requestID() (Option[engine.RequestID], Option[error]) {
	if b.malformed.Ok() {
		return None[engine.RequestID](), b.malformed
	}
	if len(b.requestIDs) == 0 {
		return None[engine.RequestID](), None[error]()
	}
	for _, requestID := range b.requestIDs[1:] {
		if requestID != b.requestIDs[0] {
			return None[engine.RequestID](), Some(errors.New("MULTI block carries conflicting SPECTRE request IDs"))
		}
	}
	return Some(b.requestIDs[0]), None[error]()
}
