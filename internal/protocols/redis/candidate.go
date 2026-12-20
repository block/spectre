package redis

import (
	"bufio"
	"context"
	"net"
	"strings"

	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/engine"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols/redis/command"
	"github.com/block/spectre/internal/protocols/redis/resp"
	"github.com/block/spectre/internal/protocols/redis/scripted"
)

// serverVersion is the Redis version the proxy reports to the candidate.
const serverVersion = "7.2.0"

// newCandidateConn starts the session of candidate connection id of server, in RESP2.
func newCandidateConn(ctx context.Context, server *Server, id int64) *candidateConn {
	return &candidateConn{ctx: ctx, server: server, protocol: 2, id: id}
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
	db       int
	protocol int
	name     Option[string]
	multi    Option[*block]
}

// handle answers a command, and reports whether the connection ends after the reply.
func (c *candidateConn) handle(sent command.Sent) (reply resp.Value, quit bool) {
	class, unsupported := command.Classify(sent.Arguments)
	switch class {
	case command.Connection:
		return c.connection(sent.Arguments)
	case command.Transaction:
		return c.transaction(sent), false
	case command.Unsupported, command.Paired:
	}
	read, shape := command.Read(sent.Arguments)
	route, _ := c.server.route(read)
	if class == command.Unsupported {
		c.server.unable(c.ctx, route, unsupported)
		return refusal(unsupported), false
	}
	if opened, ok := c.multi.Get(); ok {
		opened.queue(sent, read, shape)
		return resp.SimpleText("QUEUED"), false
	}
	pairing := command.Pairing{DB: c.db, Command: Some(read)}
	return c.claim(route, sent.RequestID, sent.Malformed, pairing, []command.Reply{shape}), false
}

// claim answers a command or MULTI block with the reply of its reference pair, as admitted candidate work.
func (c *candidateConn) claim(route model.Route, requestID Option[engine.RequestID], malformed Option[error],
	pairing command.Pairing, shapes []command.Reply,
) resp.Value {
	ctx, cancel := context.WithCancel(c.ctx)
	defer cancel()
	finish, admitted := c.server.admit(ctx, cancel)
	if !admitted {
		return refusal("candidate commands are refused")
	}
	defer finish()
	if invalid, ok := malformed.Get(); ok {
		c.server.unpaired(ctx, route, invalid)
		return refusal("request ID is invalid")
	}
	saved, err := c.server.claim(ctx, requestID, route, pairing)
	if err != nil {
		return refusal("no matching reference reply")
	}
	defer saved.Release()
	reply, err := saved.answer(shapes, c.protocol)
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
	return c.claim(scripted.TransactionRoute, requestID, malformed, opened.pairing(c.db), opened.shapes())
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
	case "HELLO":
		return c.hello(arguments), false
	case "CLIENT":
		return c.client(arguments), false
	case "QUIT":
		return resp.OK(), true
	case "RESET":
		c.db, c.protocol, c.name, c.multi = 0, 2, None[string](), None[*block]()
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
	c.db = db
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
		resp.Bulk([]byte("proto")), resp.Int(int64(c.protocol)),
		resp.Bulk([]byte("id")), resp.Int(c.id),
		resp.Bulk([]byte("mode")), resp.Bulk([]byte("standalone")),
		resp.Bulk([]byte("role")), resp.Bulk([]byte("master")),
		resp.Bulk([]byte("modules")), resp.List(),
	}}
	if c.protocol < 3 {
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
		if c.protocol < 3 {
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
func helloProtocol(arguments [][]byte) (protocol int, ok bool) {
	protocol, ok = integerArgument(arguments)
	if !ok {
		return 0, false
	}
	return protocol, protocol == 2 || protocol == 3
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
