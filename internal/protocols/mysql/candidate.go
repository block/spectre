package mysql

import (
	"context"
	"encoding/binary"
	"strings"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"github.com/go-mysql-org/go-mysql/mysql"
	"github.com/go-mysql-org/go-mysql/server"

	"github.com/block/spectre/internal/engine"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols/mysql/normaliser"
	"github.com/block/spectre/internal/protocols/mysql/session"
)

// unsupportedRoute names candidate commands that the proxy does not hand to the normaliser.
const unsupportedRoute = model.Route("command")

// candidateConn answers one candidate connection's commands from reference replies
// that its normaliser claims. It has no connection to a database.
type candidateConn struct {
	ctx          context.Context //nolint:containedctx // The wire library's handler methods take no context.
	server       *Server
	session      normaliser.Session
	transactions *candidateTransactions
	// state is the connection's session, which the wire library's handler calls use one at a time.
	state *session.Session
	// wire is the connection once its handshake is done. A command's results before its last are written
	// to it directly, because the wire library writes only one.
	wire *server.Conn
	// serving is whether the handshake is done. The handshake selects its database before the session starts,
	// so database is where the session starts.
	serving  bool
	database Option[string]
}

func newCandidateConn(ctx context.Context, server *Server, normalising normaliser.Session) *candidateConn {
	return &candidateConn{ctx: ctx, server: server, session: normalising, transactions: newCandidateTransactions()}
}

// serve answers the commands of a connection whose handshake is done, until it closes. The session starts
// from the handshake's collation.
func (c *candidateConn) serve(wire *server.Conn, defaults session.Defaults) {
	c.wire, c.state, c.serving = wire, session.New(defaults, wire.Charset(), c.database), true
	for c.ctx.Err() == nil && !wire.Closed() {
		if err := wire.HandleCommand(); err != nil {
			return
		}
	}
}

// UseDB selects the default database through the session and the normaliser. It needs no reference
// reply, so it is not admitted as candidate work.
func (c *candidateConn) UseDB(database string) error {
	use := normaliser.UseDatabase{Name: strings.Clone(database)}
	if !c.serving {
		c.database = Some(use.Name)
		return c.use(use)
	}
	_, err := c.state.Execute(use, func(session.Statement) (normaliser.Reply, error) {
		return normaliser.OK{}, c.use(use)
	})
	return err //nolint:wrapcheck // use's errors are the client's replies, which go-mysql reads unwrapped.
}

// use selects the default database through the normaliser.
func (c *candidateConn) use(use normaliser.UseDatabase) error {
	_, err := c.session.Candidate(c.ctx, use, unclaimed)
	if unsupported, ok := errors.AsType[normaliser.UnsupportedError](err); ok {
		c.server.unable(c.ctx, unsupported.Route, unsupported.Reason)
		return refusal(unsupported.Reason)
	}
	return errors.WithStack(err)
}

// HandleQuery answers each statement of a command through the normaliser, in order, until one fails,
// as the database runs them. One that cannot be answered quarantines the candidate.
func (c *candidateConn) HandleQuery(query string) (*mysql.Result, error) {
	// The statement outlives the wire library's buffer, as do the parts parsed from it.
	query = strings.Clone(query)
	commands := c.server.commands(mysql.COM_QUERY, query, c.state.ParserMode())
	if len(commands) > 1 && !c.wire.HasCapability(mysql.CLIENT_MULTI_STATEMENTS) {
		// The database reads several statements only from a client that asked to send them.
		return nil, mysql.NewError(mysql.ER_PARSE_ERROR, "You have an error in your SQL syntax")
	}
	named, err := statementRequestID(query, c.state.ParserMode())
	malformed := None[error]()
	if err != nil {
		malformed = Some(err)
	}
	var result *mysql.Result
	c.server.eachStatement(c.state.ParserMode, query, commands, func(index int, command normaliser.Command) bool {
		if index > 0 {
			if err = c.writeBeforeLast(result); err != nil {
				return false
			}
		}
		result, err = c.answer(command, named, malformed)
		return err == nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// writeBeforeLast writes a result that more results of the same command follow.
func (c *candidateConn) writeBeforeLast(result *mysql.Result) error {
	c.wire.SetStatus(mysql.SERVER_MORE_RESULTS_EXISTS)
	defer c.wire.UnsetStatus(mysql.SERVER_MORE_RESULTS_EXISTS)
	return errors.WithStack(c.wire.WriteValue(result))
}

// HandleFieldList is refused, because it reads the database's schema.
func (c *candidateConn) HandleFieldList(_ string, _ string) ([]*mysql.Field, error) {
	return nil, c.unsupported("column listings are not supported")
}

// HandleStmtPrepare is refused, because only text statements are answered.
func (c *candidateConn) HandleStmtPrepare(_ string) (params int, columns int, prepared any, err error) {
	return 0, 0, nil, c.unsupported("prepared statements are not supported")
}

// HandleStmtExecute is never reached, because no statement is prepared.
func (c *candidateConn) HandleStmtExecute(_ any, _ string, _ []any) (*mysql.Result, error) {
	return nil, c.unsupported("prepared statements are not supported")
}

// HandleStmtClose has nothing to close.
func (c *candidateConn) HandleStmtClose(_ any) error {
	return nil
}

// HandleOtherCommand resets the connection, and turns sending several statements in one command on or off,
// as Rails does around a transaction's isolation. It refuses every other command.
func (c *candidateConn) HandleOtherCommand(code byte, data []byte) error {
	if code == mysql.COM_RESET_CONNECTION {
		// The reference's reset ends its transaction and returns its session to a fresh one's, as this does.
		c.state.Reset()
		c.transactions = newCandidateTransactions()
		return nil
	}
	if code != mysql.COM_SET_OPTION || len(data) != 2 {
		return c.unsupported("command is not supported")
	}
	switch binary.LittleEndian.Uint16(data) {
	case mysql.MYSQL_OPTION_MULTI_STATEMENTS_ON:
		c.wire.SetCapability(mysql.CLIENT_MULTI_STATEMENTS)
	case mysql.MYSQL_OPTION_MULTI_STATEMENTS_OFF:
		c.wire.UnsetCapability(mysql.CLIENT_MULTI_STATEMENTS)
	default:
		return mysql.NewError(mysql.ER_UNKNOWN_COM_ERROR, "Unknown command")
	}
	return nil
}

// answer runs a statement whose command names a request, if any, through the connection's session, and
// replies with what the normaliser claimed.
func (c *candidateConn) answer(command normaliser.Command, named Option[engine.RequestID], malformed Option[error],
) (*mysql.Result, error) {
	reply, err := c.state.Execute(command, func(statement session.Statement) (normaliser.Reply, error) {
		return c.run(command, statement, named, malformed)
	})
	if err != nil {
		return nil, err //nolint:wrapcheck // run's errors are the client's replies, which go-mysql reads unwrapped.
	}
	return resultOf(reply)
}

// run claims a statement's reply as admitted candidate work, and errors are the client's.
func (c *candidateConn) run(command normaliser.Command, statement session.Statement, named Option[engine.RequestID],
	malformed Option[error],
) (normaliser.Reply, error) {
	switch statement.Kind {
	case session.Unsupported, session.Unanswerable:
		return nil, c.unsupported(statement.Unsupported)
	case session.Data, session.Setting, session.SettingsRead, session.Begin, session.End, session.Savepoint:
	}
	ctx, cancel := context.WithCancel(c.ctx)
	defer cancel()
	finish, admitted := c.server.admit(ctx, cancel)
	if !admitted {
		return nil, refusal("candidate commands are refused")
	}
	defer finish()
	return c.claimReply(ctx, command, statement, named, malformed)
}

// claimReply claims a statement's reply from the reference. Claimed replies are released once converted.
func (c *candidateConn) claimReply(ctx context.Context, command normaliser.Command, statement session.Statement, named Option[engine.RequestID],
	malformed Option[error],
) (normaliser.Reply, error) {
	if conflict := c.transactions.next(statement.Span, named); conflict != nil {
		malformed = Some(conflict)
	}
	candidate := newCandidateStatement(c, c.server, c.transactions, statement, malformed)
	defer candidate.release()
	if c.refusesSelection(ctx, command, malformed) {
		return nil, refusal("request ID is invalid")
	}
	reply, err := c.session.Candidate(ctx, command, candidate.claim)
	return candidate.settle(ctx, reply, err)
}

// candidateStatement is a statement that a candidate sent, with the replies it claimed from the
// reference, and the refusal that an unknown statement earned.
type candidateStatement struct {
	conn         *candidateConn
	server       *Server
	transactions *candidateTransactions
	statement    session.Statement
	malformed    Option[error]
	claimed      []*savedReply
	refused      Option[error]
}

func newCandidateStatement(conn *candidateConn, server *Server, transactions *candidateTransactions, statement session.Statement, malformed Option[error],
) *candidateStatement {
	return &candidateStatement{conn: conn, server: server, transactions: transactions, statement: statement, malformed: malformed}
}

// release releases the replies that the statement claimed.
func (s *candidateStatement) release() {
	for _, saved := range s.claimed {
		saved.Release()
	}
}

// local answers a statement that needs no reference reply, if it is one.
func (s *candidateStatement) local(ctx context.Context, route model.Route) (Option[normaliser.Reply], error) {
	if invalid, ok := s.malformed.Get(); ok {
		s.server.unpaired(ctx, route, invalid)
		return None[normaliser.Reply](), errors.WithStack(invalid)
	}
	if fails, ok := s.statement.Fails.Get(); ok {
		// The database would refuse the statement, as the reference's refused it.
		return Some[normaliser.Reply](fails), nil
	}
	if unknown, ok := s.statement.Unknown.Get(); ok {
		s.server.unable(ctx, route, unknown.String())
		s.refused = Some(refusal(unknown.String()))
		return None[normaliser.Reply](), errors.New(unknown.String())
	}
	if answer, ok := s.statement.Answer.Get(); ok {
		return Some[normaliser.Reply](answer), nil
	}
	if !s.statement.Paired(s.transactions.requestID()) {
		// The reference's unpaired statements are never offered, so the proxy accepts the candidate's.
		return Some[normaliser.Reply](normaliser.OK{}), nil
	}
	return None[normaliser.Reply](), nil
}

// claim is the reference's reply that the statement pairs with, unless it needs none.
func (s *candidateStatement) claim(ctx context.Context, route model.Route, key normaliser.Key) (normaliser.Claimed, error) {
	route = routeOf(s.statement.Ends, route)
	answered, err := s.local(ctx, route)
	if err != nil {
		return normaliser.Claimed{}, err
	}
	if reply, ok := answered.Get(); ok {
		return normaliser.Claimed{Reply: reply}, nil
	}
	saved, err := s.server.claim(ctx, &s.claimed, s.transactions.requestID(), route, pairedBy(s.statement, s.transactions.key(key)))
	if err != nil {
		return normaliser.Claimed{}, err
	}
	s.transactions.claimed(saved.names())
	return saved.claimed(), nil
}

// settle is the reply to the statement, or the refusal that the session's error earns.
func (s *candidateStatement) settle(ctx context.Context, reply normaliser.Reply, err error) (normaliser.Reply, error) {
	server := s.server
	if unmatched, ok := errors.AsType[normaliser.UnmatchedError](err); ok {
		// Rules ignore the reference's statement, so only a statement that needs no reference reply is answered.
		route := routeOf(s.statement.Ends, unmatched.Route)
		answered, localErr := s.local(ctx, route)
		if localErr == nil && !answered.Ok() {
			server.unmatched(ctx, route, unmatched.Reason)
			return nil, refusal(unmatched.Reason)
		}
		reply, err = answered.Default(nil), localErr
	}
	if divergent, ok := errors.AsType[normaliser.DivergentError](err); ok {
		server.divergent(ctx, divergent.Route, divergent.Reason)
		return nil, refusal("statement differs from the reference's")
	}
	if err, ok := s.refused.Get(); ok {
		return nil, err //nolint:wrapcheck // A refusal is the client's reply, which go-mysql reads unwrapped.
	}
	return s.conn.answered(ctx, reply, err, s.malformed)
}

// answered is the reply to a candidate statement, or the refusal that its failure earns.
func (c *candidateConn) answered(ctx context.Context, reply normaliser.Reply, err error, malformed Option[error],
) (normaliser.Reply, error) { //nolint:ireturn // Replies are the contract's sum type.
	if unsupported, ok := errors.AsType[normaliser.UnsupportedError](err); ok {
		c.server.unable(ctx, unsupported.Route, unsupported.Reason)
		return nil, refusal(unsupported.Reason)
	}
	if invalid, ok := malformed.Get(); ok && errors.Is(err, invalid) {
		return nil, refusal("request ID is invalid")
	}
	if err != nil {
		return nil, refusal("no matching reference reply")
	}
	return reply, nil
}

// refusesSelection quarantines the candidate for a database selection with a malformed request ID.
// A selection claims no reply, so the claim never sees its ID, and the reference's has no route either.
func (c *candidateConn) refusesSelection(ctx context.Context, command normaliser.Command, malformed Option[error]) bool {
	invalid, ok := malformed.Get()
	if _, selects := normaliser.SelectedDatabase(command); !ok || !selects {
		return false
	}
	c.server.unpaired(ctx, normaliser.CommandRoute(command), invalid)
	return true
}

// unsupported quarantines the candidate for a command the proxy cannot answer.
func (c *candidateConn) unsupported(reason string) error {
	c.server.unable(c.ctx, unsupportedRoute, reason)
	return refusal(reason)
}

// refusal is the error a candidate command gets instead of a reply.
func refusal(reason string) error {
	return mysql.NewError(mysql.ER_UNKNOWN_ERROR, "SPECTRE: "+reason)
}

// unclaimed is the claim of a command that needs no reference reply.
func unclaimed(_ context.Context, route model.Route, _ normaliser.Key) (normaliser.Claimed, error) {
	return normaliser.Claimed{}, errors.Errorf("%s needs no reference reply", route)
}
