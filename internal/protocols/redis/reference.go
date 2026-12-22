package redis

import (
	"bufio"
	"context"
	"io"
	"net"
	"strconv"

	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/comparison/rules"
	"github.com/block/spectre/internal/engine"
	"github.com/block/spectre/internal/logger"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols/redis/command"
	"github.com/block/spectre/internal/protocols/redis/resp"
	"github.com/block/spectre/internal/protocols/redis/scripted"
)

// pendingCommands bounds the commands relayed ahead of their replies, as a pipeline sends them.
const pendingCommands = 4096

// referenceConn follows one reference connection as the relay passes it.
type referenceConn struct {
	ctx     context.Context //nolint:containedctx // The relay's goroutines share the connection's context.
	server  *Server
	pending chan pending
	// Only the observation worker reads or changes the session below.
	scope    command.Scope
	protocol resp.Version
	multi    Option[*block]
}

// newReferenceConn follows a reference connection of server that starts in RESP2.
func newReferenceConn(ctx context.Context, server *Server, socket string) *referenceConn {
	return &referenceConn{ctx: ctx, server: server, pending: make(chan pending, pendingCommands), scope: command.Scope{Socket: socket}, protocol: resp.Version2}
}

// serve relays the connection to the socket's Redis server, and offers the reply of each paired
// command once the reference has it.
func (r *referenceConn) serve(conn net.Conn, target upstream) {
	server, err := r.server.dial(r.ctx, target)
	if err != nil {
		logger.FromContext(r.ctx).WarnContext(r.ctx, "Reference connection has no Redis server", "error", err)
		return
	}
	defer server.Close()
	relayCtx, cancel := context.WithCancel(r.ctx)
	defer cancel()
	observations := newObservations(r.server, r.follow)
	observed := make(chan struct{})
	go func() {
		defer close(observed)
		observations.run()
	}()
	replies := make(chan struct{})
	go func() {
		defer close(replies)
		// The reference cannot use a connection whose replies stopped.
		defer conn.Close()
		defer cancel()
		r.relayReplies(server, conn, observations)
	}()
	r.relayCommands(relayCtx, conn, server)
	_ = server.Close()
	<-replies
	observations.close()
	<-observed
}

// pending is a command relayed to Redis whose reply has not been read.
type pending struct {
	sent  command.Sent
	class command.Class
	// stops reports whether the replies after this command's are no longer one for each command.
	stops bool
}

// relayCommands sends the reference's commands to Redis without their envelopes, and queues them for
// their replies, until the reference or Redis closes.
func (r *referenceConn) relayCommands(ctx context.Context, from io.Reader, to io.Writer) {
	reader, writer := resp.NewReader(from), bufio.NewWriter(to)
	following := true
	for {
		arguments, raw, err := reader.ReadCommand()
		if err != nil {
			return
		}
		sent := command.Unwrap(arguments)
		if following {
			if !r.track(ctx, sent) {
				return
			}
			following = !command.StopsReplies(sent.Arguments)
		}
		if sent.Wrapped {
			raw = resp.Command(sent.Arguments)
		}
		if !forward(raw, reader.Buffered(), writer) {
			return
		}
	}
}

// track registers the command before Redis can answer it, until the connection ends.
func (r *referenceConn) track(ctx context.Context, sent command.Sent) (queued bool) {
	class, _ := command.Classify(sent.Arguments)
	select {
	case r.pending <- pending{sent: sent, class: class, stops: command.StopsReplies(sent.Arguments)}:
		return true
	case <-ctx.Done():
		return false
	}
}

// relayReplies passes Redis's replies to the reference, then follows the command each answers.
func (r *referenceConn) relayReplies(from io.Reader, to io.Writer, observations *observations) {
	reader, writer := resp.NewReader(from), bufio.NewWriter(to)
	for {
		reply, raw, err := reader.Read()
		if err != nil {
			return
		}
		// The reference never waits for SPECTRE to follow a reply.
		if !forward(raw, reader.Buffered(), writer) {
			return
		}
		if reply.Kind == resp.Push {
			continue
		}
		answered, ok := r.answered()
		if !ok || answered.stops {
			r.passThrough(reader.Remaining(), writer)
			return
		}
		observations.add(r.ctx, answered, reply)
	}
}

// forward writes a reply to the reference, flushing unless Redis has sent more. It reports
// whether the reference can still be written to.
func forward(raw []byte, more bool, writer *bufio.Writer) (open bool) {
	if _, err := writer.Write(raw); err != nil {
		return false
	}
	return more || writer.Flush() == nil
}

// answered is the pending command that a reply answers, if any is pending.
func (r *referenceConn) answered() (pending, bool) {
	select {
	case answered := <-r.pending:
		return answered, true
	default:
		logger.FromContext(r.ctx).WarnContext(r.ctx, "Redis replied to no pending command, so the connection is not followed")
		return pending{}, false
	}
}

// passThrough relays the rest of the connection's replies without following them.
func (r *referenceConn) passThrough(remaining io.Reader, writer *bufio.Writer) {
	if writer.Flush() != nil {
		return
	}
	if _, err := io.Copy(writer, remaining); err != nil {
		return
	}
	_ = writer.Flush()
}

// follow updates the connection's session after a command's reply, and offers a paired command's.
func (r *referenceConn) follow(answered pending, reply resp.Value) {
	if opened, ok := r.multi.Get(); ok && command.QueuesInMulti(answered.sent.Arguments) {
		read, shape := command.Read(answered.sent.Arguments)
		opened.queue(answered.sent, read, shape)
		return
	}
	switch answered.class {
	case command.Connection:
		r.followConnection(answered.sent.Arguments, !reply.IsError())
	case command.Transaction:
		r.followTransaction(answered.sent, reply)
	case command.Paired:
		r.followPaired(answered.sent, reply)
	case command.Unsupported:
		// The candidate is quarantined if it sends such a command, so nothing is offered.
	}
}

// followConnection follows the database and protocol a connection selects, once Redis accepts them.
func (r *referenceConn) followConnection(arguments [][]byte, accepted bool) {
	if !accepted {
		return
	}
	switch command.Name(arguments) {
	case "SELECT":
		if db, ok := integerArgument(arguments); ok {
			r.scope.DB = db
		}
	case helloCommand:
		if protocol, ok := helloProtocol(arguments); ok {
			r.protocol = protocol
		}
	case "RESET":
		r.scope.DB, r.protocol, r.multi = 0, resp.Version2, None[*block]()
	}
}

// followTransaction opens, drops or offers the connection's MULTI block.
func (r *referenceConn) followTransaction(sent command.Sent, reply resp.Value) {
	switch sent.Name() {
	case "MULTI":
		if !reply.IsError() {
			r.multi = Some(newBlock(sent))
		}
	case "DISCARD":
		r.multi = None[*block]()
	case "EXEC":
		opened, ok := r.multi.Get()
		r.multi = None[*block]()
		if !ok {
			return
		}
		defer opened.followConnections(reply.Elements, func(arguments [][]byte) { r.followConnection(arguments, true) })
		opened.note(sent)
		named, malformed := opened.requestID()
		requestID, ok := r.requestID(scripted.TransactionRoute, named, malformed)
		if !ok {
			return
		}
		resolved, ok := r.server.resolveAll(r.ctx, model.Reference, opened.queued())
		if !ok {
			return
		}
		r.server.offer(r.ctx, unit{
			requestID: requestID, route: scripted.TransactionRoute, pairing: transactionPairing(r.scope, resolved), reply: reply,
			protocol: r.protocol, shapes: opened.shapes(), commands: commandsOf(resolved), transaction: true,
		})
	}
}

// followPaired queues a command in the open MULTI block, or else offers its reply.
func (r *referenceConn) followPaired(sent command.Sent, reply resp.Value) {
	if !r.server.offering() {
		return
	}
	read, shape := command.Read(sent.Arguments)
	resolved, ok := r.server.resolve(r.ctx, model.Reference, read)
	if !ok {
		return
	}
	if _, ignored := resolved.Action.(rules.ActionIgnore); ignored {
		return
	}
	requestID, ok := r.requestID(resolved.Route, sent.RequestID, sent.Malformed)
	if !ok {
		return
	}
	offered := unit{
		requestID: requestID, route: resolved.Route, optional: resolved.Optional, reply: reply, protocol: r.protocol,
		pairing: r.scope.Pair(resolved.Pairing), shapes: []command.Reply{shape},
		commands: []command.Command{resolved.Command},
	}
	if split, splits := resolved.Action.(rules.ActionSplit); splits {
		r.server.split(r.ctx, split.Callback, split.Targets, offered)
		return
	}
	r.server.offer(r.ctx, offered)
}

// requestID returns the request a reference command names, if it names a valid one. A malformed ID
// quarantines the candidate. Commands of no request pass through unpaired.
func (r *referenceConn) requestID(route model.Route, named Option[engine.RequestID], malformed Option[error]) (engine.RequestID, bool) {
	if invalid, ok := malformed.Get(); ok {
		r.server.unpaired(r.ctx, route, invalid)
		return engine.RequestID{}, false
	}
	return named.Get()
}

// integerArgument reads a command's first argument as an integer.
func integerArgument(arguments [][]byte) (int, bool) {
	if len(arguments) < 2 {
		return 0, false
	}
	value, err := strconv.Atoi(string(arguments[1]))
	return value, err == nil
}
