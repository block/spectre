package redis

import (
	"sync"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/protocols/redis/command"
	"github.com/block/spectre/internal/protocols/redis/resp"
	"github.com/block/spectre/internal/protocols/redis/scripted"
	"github.com/block/spectre/internal/proxy"
)

// savedReply is a reference unit's reply, kept for a candidate claim within the saved replies budget.
type savedReply struct {
	reply       resp.Value
	protocol    resp.Version
	origin      Option[resp.Version]
	conversion  Option[scripted.Conversion]
	shapes      []command.Reply
	commands    []command.Command
	transaction bool
	budget      *proxy.Budget
	size        int
	once        sync.Once
}

// reserveReply saves a unit's reply, if the budget has room for it.
func reserveReply(budget *proxy.Budget, offered unit) (*savedReply, bool) {
	size := offered.reply.Size()
	if !budget.Reserve(size) {
		return nil, false
	}
	return &savedReply{
		reply: offered.reply, protocol: offered.protocol, shapes: offered.shapes, commands: offered.commands,
		origin: offered.origin, conversion: offered.conversion, transaction: offered.transaction, budget: budget, size: size,
	}, true
}

// Release returns the reply's memory to the budget. It is safe to call more than once.
func (s *savedReply) Release() {
	s.once.Do(func() { s.budget.Release(s.size) })
}

// referenceCommands are the reference's commands, once mapped, that the reply answered.
func (s *savedReply) referenceCommands() []command.Command {
	return s.commands
}

// ranCommands reports whether a MULTI block's reply holds the replies of count commands, rather
// than saying the block was aborted or failed.
func (s *savedReply) ranCommands(count int) bool {
	if s.reply.IsNull() || s.reply.IsError() {
		return false
	}
	return len(s.reply.Elements) == count
}

// answer authorizes replay and adapts the reply to the candidate's command spellings and protocol.
func (s *savedReply) answer(shapes []command.Reply, protocol resp.Version, candidates []scripted.Resolved) (resp.Value, error) {
	if err := s.checkProtocol(protocol, candidates); err != nil {
		return resp.Value{}, err
	}
	return s.adapt(shapes, protocol)
}

// adapt also bridges replies to the script representation after connection protocols have been checked.
func (s *savedReply) adapt(shapes []command.Reply, protocol resp.Version) (resp.Value, error) {
	if len(shapes) != len(s.shapes) {
		return resp.Value{}, errors.New("the candidate's commands do not match the reference's")
	}
	if !s.transaction {
		from := command.ReplyFormat{Shape: s.shapes[0], Protocol: s.protocol}
		return errors.WithStack2(from.Replay(s.reply, command.ReplyFormat{Shape: shapes[0], Protocol: protocol}))
	}
	if s.reply.IsNull() || s.reply.IsError() {
		return errors.WithStack2(command.ProtocolReply(s.reply, command.BlockReply, s.protocol, protocol))
	}
	if !s.ranCommands(len(shapes)) {
		return resp.Value{}, errors.New("EXEC did not reply to every queued command")
	}
	elements := make([]resp.Value, len(shapes))
	for index, element := range s.reply.Elements {
		from := command.ReplyFormat{Shape: s.shapes[index], Protocol: s.protocol}
		adapted, err := from.Replay(element, command.ReplyFormat{Shape: shapes[index], Protocol: protocol})
		if err != nil {
			return resp.Value{}, errors.WithStack(err)
		}
		elements[index] = adapted
	}
	return resp.Value{Kind: s.reply.Kind, Elements: elements}, nil
}

// checkProtocol authorizes replay using connection versions, even when replacements use script encoding.
func (s *savedReply) checkProtocol(protocol resp.Version, candidates []scripted.Resolved) error {
	from := s.origin.Default(s.protocol)
	if len(candidates) == 0 {
		return errors.WithStack(scripted.CheckConversion(None[scripted.Conversion](), from, protocol))
	}
	for _, candidate := range candidates {
		policy := candidate.Conversion
		if !policy.Ok() {
			policy = s.conversion
		}
		if err := scripted.CheckConversion(policy, from, protocol); err != nil {
			return errors.WithStack(err)
		}
	}
	return nil
}
