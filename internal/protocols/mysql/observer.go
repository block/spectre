package mysql

import (
	"context"
	"sync"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"github.com/go-mysql-org/go-mysql/mysql"

	"github.com/block/spectre/internal/engine"
	"github.com/block/spectre/internal/logger"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols/mysql/normaliser"
	"github.com/block/spectre/internal/protocols/mysql/session"
)

// observer follows a reference connection as the relay passes it, and reads the reply
// of each text statement and database selection. It never changes what is relayed.
type observer struct {
	ctx    context.Context //nolint:containedctx // The relay's goroutines share the connection's context.
	server *Server
	// transactions is only used by the connection's offers, which run in order, so it needs no lock.
	transactions *referenceTransactions
	// capability is what the reference and the database agreed on, which shapes replies.
	capability uint32
	mu         sync.Mutex
	session    normaliser.Session
	// state is the connection's session, which only the connection's offers use, in order.
	state *session.Session
	// reading is the reply of the command sent, if it is being observed.
	reading Option[*replyReader]
	pending sentCommand
	framer  *framer
	// held is what the reply being read holds of the saved replies budget.
	held int
}

// newObserver observes a reference connection whose statements the normaliser pairs, under the session state.
func newObserver(ctx context.Context, server *Server, statements normaliser.Normaliser, state *session.Session, capability uint32,
) *observer {
	return &observer{
		ctx: ctx, server: server, capability: capability, session: statements.NewSession(),
		state: state, framer: newFramer(),
		transactions: newReferenceTransactions(),
	}
}

// loggedIn follows the database that the reference logged in with, which the database accepted as its default.
func (o *observer) loggedIn(database string) {
	if _, err := o.session.Reference(o.ctx, normaliser.UseDatabase{Name: database}, normaliser.OK{}); err != nil {
		logger.FromContext(o.ctx).WarnContext(o.ctx, "Reference database is not followed", "error", err)
	}
}

// sent starts a command, whose reply is everything the database sends until the next.
// A command that is not whole is never observed.
func (o *observer) sent(payload []byte, whole bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.stop()
	if !whole || len(payload) == 0 || !o.server.offering() {
		return
	}
	switch payload[0] {
	case mysql.COM_QUERY, mysql.COM_INIT_DB, mysql.COM_RESET_CONNECTION:
		o.reading, o.pending = Some(newReplyReader(o.capability)), sentCommand{code: payload[0], text: string(payload[1:])}
	case mysql.COM_STMT_PREPARE, mysql.COM_STMT_EXECUTE:
		// The candidate cannot send prepared statements, so the reference's would never be matched.
		o.server.unable(o.ctx, unsupportedRoute, "prepared statements are not supported")
	}
}

// received reads data the database sent, before the relay passes it on. When the data
// finishes a reply, it returns the offer to run once the reference has it too.
func (o *observer) received(data []byte) (offer Option[func()]) {
	o.mu.Lock()
	defer o.mu.Unlock()
	reader, reading := o.reading.Get()
	if !reading {
		return None[func()]()
	}
	o.framer.write(data)
	if o.pending.code == mysql.COM_RESET_CONNECTION {
		// The database accepts a reset with one OK packet, after which the connection has no transaction.
		payload, framed := o.framer.next()
		if !framed {
			return None[func()]()
		}
		o.stop()
		if len(payload) == 0 || payload[0] != mysql.OK_HEADER {
			return None[func()]()
		}
		return Some(o.reset)
	}
	for {
		payload, framed := o.framer.next()
		results := None[[]normaliser.Reply]()
		if framed {
			var err error
			if results, err = reader.read(payload); err != nil {
				o.stop()
				logger.FromContext(o.ctx).WarnContext(o.ctx, "MySQL reply is not offered", "event", logger.EventCorrelation, "reason", err)
				return Some(o.follow(o.pending))
			}
			if !reader.offerable() {
				o.stop()
				return Some(o.follow(o.pending))
			}
		}
		if !o.hold(reader.size() + o.framer.pending()) {
			o.stop()
			return Some(o.units(o.pending, None[[]normaliser.Reply](), None[uint16](), func(ctx context.Context, units []scopedUnit) {
				o.server.exceed(ctx, units)
			}))
		}
		finished, ok := results.Get()
		if !framed {
			return None[func()]()
		}
		if !ok {
			continue
		}
		// The saved replies take over what the reply held once they are offered.
		held := o.held
		o.held = 0
		o.stop()
		return Some(o.units(o.pending, Some(finished), reader.finalStatus(), func(ctx context.Context, units []scopedUnit) {
			o.server.release(held)
			o.server.offer(ctx, units)
		}))
	}
}

// hold keeps size bytes of the budget for the reply being read, and reports whether
// they fit.
func (o *observer) hold(size int) (held bool) {
	switch {
	case size > o.held && !o.server.reserve(size-o.held):
		return false
	case size < o.held:
		o.server.release(o.held - size)
	}
	o.held = size
	return true
}

// close stops observing when the connection ends.
func (o *observer) close() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.stop()
}

// stop ignores the rest of the command's reply, and returns what it held.
func (o *observer) stop() {
	o.server.release(o.held)
	o.reading, o.framer, o.held = None[*replyReader](), newFramer(), 0
}

// units returns what turns a finished command into units for use, queued so normalising never delays the reply.
// Without results, statements offer empty rows. The reply's final status checks the session's transaction state.
func (o *observer) units(sent sentCommand, results Option[[]normaliser.Reply], status Option[uint16],
	use func(ctx context.Context, units []scopedUnit),
) (deliver func()) {
	return func() {
		// A connection's offers run in order on one goroutine, so the session sees commands in order.
		commands := o.server.commands(sent.code, sent.text, o.state.ParserMode())
		named, malformed := o.requestID(sent)
		replies, read := results.Get()
		if read && !ranInOrder(commands, replies) {
			// The results are not one for each statement that ran, such as those of a procedure.
			o.followCommands(sent.text, commands, named, malformed)
			o.check(status, unsupportedRoute)
			use(o.ctx, nil)
			return
		}
		units, route := []scopedUnit{}, unsupportedRoute
		o.server.eachStatement(o.state.ParserMode, sent.text, commands, func(index int, command normaliser.Command) bool {
			reply := normaliser.Reply(normaliser.Rows{})
			if read {
				if index >= len(replies) {
					// The statements after one that failed did not run.
					return false
				}
				reply = replies[index]
			}
			var offered []scopedUnit
			offered, route = o.statementUnits(command, reply, named, malformed)
			units = append(units, offered...)
			return true
		})
		o.check(status, route)
		use(o.ctx, units)
	}
}

// check compares the session's transaction state with the server's, which the status flags of a reply
// report. Statements that the session does not follow, such as LOCK TABLES, change it unseen.
func (o *observer) check(status Option[uint16], route model.Route) {
	flags, ok := status.Get()
	if !ok || o.state.Agrees(flags) {
		return
	}
	logger.FromContext(o.ctx).WarnContext(o.ctx, "MySQL session model disagrees with the server", "event", logger.EventCorrelation, "route", route)
	o.server.unable(o.ctx, route, "session model disagrees with the server")
}

// ranInOrder reports whether replies are the results of the statements that ran: each statement's
// in order, up to and including the first that failed.
func ranInOrder(commands []normaliser.Command, replies []normaliser.Reply) bool {
	if len(replies) == len(commands) {
		return true
	}
	if len(replies) == 0 || len(replies) > len(commands) {
		return false
	}
	_, failed := replies[len(replies)-1].(normaliser.Error)
	return failed
}

// reset returns the connection's session to a fresh one's, once the database has reset the connection.
func (o *observer) reset() {
	o.state.Reset()
}

// statementUnits runs one statement through the connection's session with its result, and returns the
// units it offers, if it is paired, and its route.
func (o *observer) statementUnits(command normaliser.Command, reply normaliser.Reply, named Option[engine.RequestID],
	malformed Option[error],
) (units []scopedUnit, route model.Route) {
	//nolint:errcheck // run never fails, so neither does Execute.
	_, _ = o.state.Execute(command, func(statement session.Statement) (normaliser.Reply, error) {
		if _, failed := reply.(normaliser.Error); statement.ChangesDefaults && !failed {
			o.server.forgetFacts()
		}
		units, route = o.offered(command, statement, reply, named, malformed)
		return reply, nil
	})
	return units, route
}

// offered returns the units that one statement and its result offer, if it is paired, and its route.
func (o *observer) offered(command normaliser.Command, statement session.Statement, reply normaliser.Reply,
	named Option[engine.RequestID], malformed Option[error],
) ([]scopedUnit, model.Route) {
	route, pairs := normaliser.CommandRoute(command), false
	requestID, units, conflict := o.transactions.scope(statement.Span, named, func(requestID Option[engine.RequestID]) []normaliser.Unit {
		var units []normaliser.Unit
		var offeredRoute Option[model.Route]
		units, offeredRoute, pairs = o.referenceUnits(command, statement, reply, requestID)
		route = offeredRoute.Default(route)
		return units
	})
	route = routeOf(statement.Ends, route)
	unknown, isUnknown := statement.Unknown.Get()
	switch {
	case o.invalid(malformed, conflict, route):
		return nil, route
	case statement.Kind == session.Unsupported:
		o.server.unable(o.ctx, unsupportedRoute, statement.Unsupported)
		return nil, route
	case !pairs:
		return nil, route
	case isUnknown:
		o.server.unable(o.ctx, route, unknown.String())
		return nil, route
	case !o.pairs(requestID, route):
		return nil, route
	}
	for index := range units {
		units[index].Route, units[index].pairing = routeOf(statement.Ends, units[index].Route), pairedBy(statement, units[index].pairing)
	}
	return units, route
}

// referenceUnits are the units that the session offers a reference statement, if requestID pairs it, with
// the route of the first and whether the statement pairs.
func (o *observer) referenceUnits(command normaliser.Command, statement session.Statement, reply normaliser.Reply, requestID Option[engine.RequestID],
) (units []normaliser.Unit, route Option[model.Route], pairs bool) {
	offer, err := o.session.Reference(o.ctx, command, reply)
	paired := statement.Paired(requestID)
	pairs = paired && !offer.Ignored
	if unsupported, ok := errors.AsType[normaliser.UnsupportedError](err); ok && paired {
		o.server.unable(o.ctx, unsupported.Route, unsupported.Reason)
	}
	if err != nil {
		logger.FromContext(o.ctx).WarnContext(o.ctx, "Reference command is not offered", "event", logger.EventCorrelation, "reason", err)
		// use still gets no units, so the reply's hold on the budget is returned.
		return nil, None[model.Route](), pairs
	}
	if len(offer.Units) > 0 {
		route = Some(offer.Units[0].Route)
	}
	if !pairs {
		// The session follows it, but it offers nothing, so it cannot open a transaction's pairing.
		return nil, route, pairs
	}
	return offer.Units, route, pairs
}

// follow returns what follows a command whose reply is not offered through the connection's transactions.
func (o *observer) follow(sent sentCommand) (deliver func()) {
	return func() {
		named, malformed := o.requestID(sent)
		o.followCommands(sent.text, o.server.commands(sent.code, sent.text, o.state.ParserMode()), named, malformed)
	}
}

// followCommands follows statements whose replies are not offered, as if they succeeded, and quarantines the
// candidate for those it cannot answer: ones with an invalid request ID, unsupported ones, and paired ones that name no request.
func (o *observer) followCommands(text string, commands []normaliser.Command, named Option[engine.RequestID], malformed Option[error]) {
	o.server.eachStatement(o.state.ParserMode, text, commands, func(_ int, command normaliser.Command) bool {
		//nolint:errcheck // run never fails, so neither does Execute.
		_, _ = o.state.Execute(command, func(statement session.Statement) (normaliser.Reply, error) {
			requestID, conflict := o.transactions.follow(statement.Span, named)
			if statement.ChangesDefaults {
				// Whether it succeeded is not read, so the facts are read again in case it did.
				o.server.forgetFacts()
			}
			switch {
			case o.invalid(malformed, conflict, unsupportedRoute):
			case statement.Kind == session.Unsupported:
				o.server.unable(o.ctx, unsupportedRoute, statement.Unsupported)
			case statement.Paired(requestID) && !o.ignores(command):
				o.pairs(requestID, unsupportedRoute)
			}
			return normaliser.OK{}, nil
		})
		return true
	})
}

// invalid reports whether a statement's request ID is malformed or conflicts with its transaction's. Either
// quarantines the candidate even if the statement pairs nothing.
func (o *observer) invalid(malformed Option[error], conflict error, route model.Route) bool {
	if conflict != nil {
		malformed = Some(conflict)
	}
	if invalid, ok := malformed.Get(); ok {
		o.server.unpaired(o.ctx, route, invalid)
		return true
	}
	return false
}

// ignores reports whether the rules never pair a statement, whether or not it names a request.
func (o *observer) ignores(command normaliser.Command) bool {
	ignored, err := o.session.Ignores(o.ctx, command)
	if err != nil {
		logger.FromContext(o.ctx).WarnContext(o.ctx, "Reference command is not checked against the rules", "event", logger.EventCorrelation, "reason", err)
	}
	return ignored
}

// pairs reports whether a paired statement names a request. One that names none quarantines
// the candidate, because no candidate statement can pair with it.
func (o *observer) pairs(requestID Option[engine.RequestID], route model.Route) (valid bool) {
	if !requestID.Ok() {
		o.server.unpaired(o.ctx, route, errors.New("reference statement carries no SPECTRE request ID"))
		return false
	}
	return true
}

// requestID returns the request that a statement names, if any, or why its ID is malformed.
func (o *observer) requestID(sent sentCommand) (named Option[engine.RequestID], malformed Option[error]) {
	if sent.code != mysql.COM_QUERY {
		return None[engine.RequestID](), None[error]()
	}
	named, err := statementRequestID(sent.text, o.state.ParserMode())
	if err != nil {
		return named, Some(err)
	}
	return named, None[error]()
}

// sentCommand is a command the reference sent, before it is parsed.
type sentCommand struct {
	code byte
	text string
}
