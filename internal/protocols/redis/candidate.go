package redis

import (
	"bufio"
	"context"
	"net"
	"strings"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/comparison/rules"
	"github.com/block/spectre/internal/engine"
	"github.com/block/spectre/internal/logger"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols/redis/command"
	"github.com/block/spectre/internal/protocols/redis/resp"
	"github.com/block/spectre/internal/protocols/redis/scripted"
)

// serverVersion is the Redis version the proxy reports to the candidate.
const serverVersion = "7.2.0"

const helloCommand = "HELLO"

// newCandidateConn starts the session of candidate connection id of server, in RESP2.
func newCandidateConn(ctx context.Context, server *Server, socket string, id int64) *candidateConn {
	return &candidateConn{ctx: ctx, server: server, scope: command.Scope{Socket: socket}, protocol: resp.Version2, id: id}
}

// serve answers the connection without Redis, in order, until it closes.
func (c *candidateConn) serve(conn net.Conn) {
	reader, writer := resp.NewReader(conn), bufio.NewWriter(conn)
	for {
		arguments, _, err := reader.ReadCommand()
		if err != nil {
			return
		}
		reply, quit := c.handle(command.Unwrap(arguments))
		if _, err := writer.Write(reply.Bytes()); err != nil {
			return
		}
		if quit {
			_ = writer.Flush()
			return
		}
		if !reader.Buffered() && writer.Flush() != nil {
			return
		}
	}
}

// candidateConn is the session of one candidate connection, which the proxy answers itself.
type candidateConn struct {
	ctx      context.Context //nolint:containedctx // The connection's commands share its context.
	server   *Server
	id       int64
	scope    command.Scope
	protocol resp.Version
	name     Option[string]
	multi    Option[*block]
}

// handle answers a command, and reports whether the connection ends after the reply.
func (c *candidateConn) handle(sent command.Sent) (reply resp.Value, quit bool) {
	class, unsupported := command.Classify(sent.Arguments)
	if queuedReply, queued := c.queue(sent, class).Get(); queued {
		return queuedReply, false
	}
	switch class {
	case command.Connection:
		return c.connection(sent.Arguments)
	case command.Transaction:
		return c.transaction(sent), false
	case command.Unsupported, command.Paired:
	}
	read, shape := command.Read(sent.Arguments)
	resolved, ok := c.server.resolve(c.ctx, model.Candidate, read)
	if !ok {
		return refusal("a Redis rule failed"), false
	}
	if class == command.Unsupported {
		c.server.unable(c.ctx, resolved.Route, unsupported)
		return refusal(unsupported), false
	}
	return c.answer(sent, resolved, shape), false
}

// queue answers a command queued inside MULTI, without changing the connection until EXEC.
func (c *candidateConn) queue(sent command.Sent, class command.Class) Option[resp.Value] {
	if class == command.Unsupported {
		return None[resp.Value]()
	}
	opened, open := c.multi.Get()
	if !open || !command.QueuesInMulti(sent.Arguments) {
		return None[resp.Value]()
	}
	if sent.Name() == helloCommand {
		c.server.unable(c.ctx, scripted.TransactionRoute, "HELLO inside MULTI is not supported")
		return Some(refusal("HELLO inside MULTI is not supported"))
	}
	read, shape := command.Read(sent.Arguments)
	opened.queue(sent, read, shape)
	return Some(resp.SimpleText("QUEUED"))
}

// answer answers a command as the rule that resolved it says: from the reference's reply to the
// same command, or from a replacement's. A command whose rule ignores the reference's has no answer.
func (c *candidateConn) answer(sent command.Sent, resolved scripted.Resolved, shape command.Reply) resp.Value {
	switch action := resolved.Action.(type) {
	case rules.ActionIgnore:
		c.server.quarantine(c.ctx, model.QuarantineUnmatched, resolved.Route, "candidate sent a command whose rule ignores the reference's")
		return refusal("the reference's commands are ignored")
	case rules.ActionCombine:
		return c.combine(sent, action, resolved, shape)
	case rules.ActionMatch, rules.ActionMap, rules.ActionCompare, rules.ActionSplit:
	}
	pairing := c.scope.Pair(resolved.Pairing)
	return c.claim(resolved.Route, sent.RequestID, sent.Malformed, pairing, []command.Reply{shape}, []scripted.Resolved{resolved})
}

// start admits a command of a request as candidate work that stop cancels, or returns the refusal
// it gets instead. finish ends the command.
func (c *candidateConn) start(ctx context.Context, stop context.CancelFunc, route model.Route, malformed Option[error]) (finish func(), refused Option[resp.Value]) {
	finish, admitted := c.server.admit(ctx, stop)
	if !admitted {
		return finish, Some(refusal("candidate commands are refused"))
	}
	if invalid, ok := malformed.Get(); ok {
		c.server.unpaired(ctx, route, invalid)
		return finish, Some(refusal("request ID is invalid"))
	}
	return finish, None[resp.Value]()
}

// combine answers a command with the reply a replacement builds from the reference replies it claims.
//
//nolint:narrowdeps // The action is the replacement that the command's rule declares.
func (c *candidateConn) combine(sent command.Sent, action rules.ActionCombine, resolved scripted.Resolved, shape command.Reply) resp.Value {
	route := resolved.Route
	ctx, cancel := context.WithCancel(c.ctx)
	defer cancel()
	finish, refused := c.start(ctx, cancel, route, sent.Malformed)
	defer finish()
	if refusing, ok := refused.Get(); ok {
		return refusing
	}
	claims := make([]scripted.Claim, 0, len(action.Sources))
	for _, source := range action.Sources {
		claims = append(claims, func(arguments []string) (resp.Value, error) {
			return c.server.claimSource(ctx, claimTarget{requestID: sent.RequestID, scope: c.scope, protocol: c.protocol, conversion: resolved.Conversion}, source, arguments)
		})
	}
	reply, err := c.server.combine(ctx, action.Callback, resolved.Command, claims)
	if failed, claimFailed := errors.AsType[claimError](err); claimFailed {
		logger.FromContext(ctx).DebugContext(ctx, "Candidate Redis replacement claimed no reference reply", "error", failed)
		return refusal("no matching reference reply")
	}
	if err != nil {
		c.server.unable(ctx, route, "Redis replacement failed: "+err.Error())
		return refusal("the replacement failed")
	}
	adapted, err := command.ProtocolReply(reply, shape, resp.Version2, c.protocol)
	if err != nil {
		c.server.unable(ctx, route, err.Error())
		return refusal(err.Error())
	}
	return adapted
}

// claim answers a command or MULTI block with the reply of its reference pair, as admitted candidate work.
func (c *candidateConn) claim(route model.Route, requestID Option[engine.RequestID], malformed Option[error],
	pairing command.Pairing, shapes []command.Reply, resolved []scripted.Resolved,
) resp.Value {
	ctx, cancel := context.WithCancel(c.ctx)
	defer cancel()
	finish, refused := c.start(ctx, cancel, route, malformed)
	defer finish()
	if refusing, ok := refused.Get(); ok {
		return refusing
	}
	saved, err := c.server.claim(ctx, requestID, route, pairing)
	if err != nil {
		return refusal("no matching reference reply")
	}
	defer saved.Release()
	if !c.server.compare(ctx, saved.referenceCommands(), resolved) {
		return refusal("candidate command differs from the reference's")
	}
	reply, err := saved.answer(shapes, c.protocol, resolved)
	if err != nil {
		c.server.unable(ctx, route, err.Error())
		return refusal(err.Error())
	}
	return reply
}

// transaction watches keys, or opens, drops or runs the connection's MULTI block, as Redis would.
// Watching needs no keys, as the reference's EXEC reply says whether its block ran.
func (c *candidateConn) transaction(sent command.Sent) resp.Value {
	opened, open := c.multi.Get()
	switch sent.Name() {
	case "WATCH", "UNWATCH":
		return watched(sent.Name(), open)
	case "MULTI":
		if open {
			return resp.Failure("ERR MULTI calls can not be nested")
		}
		c.multi = Some(newBlock(sent))
		return resp.OK()
	case "DISCARD":
		if !open {
			return resp.Failure("ERR DISCARD without MULTI")
		}
		c.multi = None[*block]()
		return resp.OK()
	}
	if !open {
		return resp.Failure("ERR EXEC without MULTI")
	}
	c.multi = None[*block]()
	opened.note(sent)
	requestID, malformed := opened.requestID()
	resolved, ok := c.server.resolveAll(c.ctx, model.Candidate, opened.queued())
	if !ok {
		return refusal("a Redis rule failed")
	}
	reply := c.claim(scripted.TransactionRoute, requestID, malformed, transactionPairing(c.scope, resolved), opened.shapes(), resolved)
	opened.followConnections(reply.Elements, func(arguments [][]byte) { _, _ = c.connection(arguments) })
	return reply
}

// watched answers WATCH and UNWATCH, inside or outside a MULTI block.
func watched(name string, open bool) resp.Value {
	switch {
	case !open:
		return resp.OK()
	case name == "WATCH":
		return resp.Failure("ERR WATCH inside MULTI is not allowed")
	}
	return resp.SimpleText("QUEUED")
}

// connection answers a command that only changes or asks about the connection.
func (c *candidateConn) connection(arguments [][]byte) (reply resp.Value, quit bool) {
	switch command.Name(arguments) {
	case "PING", "ECHO":
		return echo(arguments), false
	case "SELECT":
		return c.selectDB(arguments), false
	case helloCommand:
		return c.hello(arguments), false
	case "CLIENT":
		return c.client(arguments), false
	case "QUIT":
		return resp.OK(), true
	case "RESET":
		c.scope.DB, c.protocol, c.name, c.multi = 0, resp.Version2, None[string](), None[*block]()
		return resp.SimpleText("RESET"), false
	}
	// AUTH, READONLY and READWRITE succeed, as no Redis server is reached.
	return resp.OK(), false
}

// selectDB switches the connection's database.
func (c *candidateConn) selectDB(arguments [][]byte) resp.Value {
	db, ok := integerArgument(arguments)
	if !ok {
		return resp.Failure("ERR value is not an integer or out of range")
	}
	c.scope.DB = db
	return resp.OK()
}

// hello switches the protocol version, and describes the server as Redis does.
func (c *candidateConn) hello(arguments [][]byte) resp.Value {
	if len(arguments) > 1 {
		protocol, ok := helloProtocol(arguments)
		if !ok {
			return resp.Failure("NOPROTO unsupported protocol version")
		}
		c.protocol = protocol
	}
	if name, ok := helloName(arguments); ok {
		c.name = Some(name)
	}
	return c.description()
}

// description is how HELLO describes the server, in the connection's protocol.
func (c *candidateConn) description() resp.Value {
	fields := resp.Value{Kind: resp.Map, Elements: []resp.Value{
		resp.Bulk([]byte("server")), resp.Bulk([]byte("redis")),
		resp.Bulk([]byte("version")), resp.Bulk([]byte(serverVersion)),
		resp.Bulk([]byte("proto")), c.protocol.Value(),
		resp.Bulk([]byte("id")), resp.Int(c.id),
		resp.Bulk([]byte("mode")), resp.Bulk([]byte("standalone")),
		resp.Bulk([]byte("role")), resp.Bulk([]byte("master")),
		resp.Bulk([]byte("modules")), resp.List(),
	}}
	if c.protocol == resp.Version2 {
		return fields.RESP2()
	}
	return fields
}

// client answers the CLIENT subcommands that only change or ask about the connection.
func (c *candidateConn) client(arguments [][]byte) resp.Value {
	switch strings.ToUpper(string(arguments[1])) {
	case "SETNAME":
		if len(arguments) != 3 {
			return wrongArguments("client|setname")
		}
		c.name = Some(string(arguments[2]))
	case "GETNAME":
		if name, ok := c.name.Get(); ok {
			return resp.Bulk([]byte(name))
		}
		if c.protocol == resp.Version2 {
			return resp.NilBulk()
		}
		return resp.Value{Kind: resp.Null}
	case "ID":
		return resp.Int(c.id)
	}
	return resp.OK()
}

// echo answers PING, with or without a message, and ECHO.
func echo(arguments [][]byte) resp.Value {
	switch {
	case len(arguments) == 2:
		return resp.Bulk(arguments[1])
	case command.Name(arguments) == "ECHO":
		return wrongArguments("echo")
	}
	return resp.SimpleText("PONG")
}

// helloProtocol is the protocol version HELLO asks for, if the proxy speaks it.
func helloProtocol(arguments [][]byte) (protocol resp.Version, ok bool) {
	if len(arguments) < 2 {
		return 0, false
	}
	return resp.ParseVersion(string(arguments[1]))
}

// helloName is the connection name HELLO sets with SETNAME, if it sets one.
func helloName(arguments [][]byte) (name string, ok bool) {
	for index := 2; index+1 < len(arguments); index++ {
		if strings.EqualFold(string(arguments[index]), "SETNAME") {
			name, ok = string(arguments[index+1]), true
		}
	}
	return name, ok
}

// refusal is the reply a candidate command gets instead of the reference's.
func refusal(reason string) resp.Value {
	return resp.Failure("ERR SPECTRE: " + reason)
}

func wrongArguments(name string) resp.Value {
	return resp.Failure("ERR wrong number of arguments for '" + name + "' command")
}
