package mysql

import (
	"context"
	"strings"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"github.com/go-mysql-org/go-mysql/mysql"

	"github.com/block/spectre/internal/engine"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols/mysql/normaliser"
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
}

func newCandidateConn(ctx context.Context, server *Server, session normaliser.Session) *candidateConn {
	return &candidateConn{ctx: ctx, server: server, session: session, transactions: newCandidateTransactions()}
}

// UseDB selects the default database through the normaliser. It needs no reference
// reply, so it is not admitted as candidate work.
func (c *candidateConn) UseDB(database string) error {
	_, err := c.session.Candidate(c.ctx, normaliser.UseDatabase{Name: strings.Clone(database)}, unclaimed)
	if unsupported, ok := errors.AsType[normaliser.UnsupportedError](err); ok {
		c.server.unable(c.ctx, unsupported.Route, unsupported.Reason)
		return refusal(unsupported.Reason)
	}
	return errors.WithStack(err)
}

// HandleQuery answers a statement through the normaliser. One that cannot be
// answered quarantines the candidate.
func (c *candidateConn) HandleQuery(query string) (*mysql.Result, error) {
	// The statement outlives the wire library's buffer, as do the parts parsed from it.
	query = strings.Clone(query)
	named, err := statementRequestID(query)
	malformed := None[error]()
	if err != nil {
		malformed = Some(err)
	}
	return c.answer(c.server.command(mysql.COM_QUERY, query), named, malformed)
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

// HandleOtherCommand refuses every other command.
func (c *candidateConn) HandleOtherCommand(_ byte, _ []byte) error {
	return c.unsupported("command is not supported")
}

// answer runs a command that names a request, if any, as admitted candidate work, and replies with
// what the normaliser claimed. Claimed replies are released once converted.
func (c *candidateConn) answer(command normaliser.Command, named Option[engine.RequestID], malformed Option[error],
) (*mysql.Result, error) {
	ctx, cancel := context.WithCancelCause(c.ctx)
	defer cancel(nil)
	finish, admitted := c.server.admit(ctx, func() { cancel(engine.ErrCandidateStopped) })
	if !admitted {
		return nil, refusal("candidate commands are refused")
	}
	defer finish()
	claimed := []*savedReply{}
	defer func() {
		for _, saved := range claimed {
			saved.Release()
		}
	}()
	if conflict := c.transactions.next(command, named); conflict != nil {
		malformed = Some(conflict)
	}
	reply, err := c.session.Candidate(ctx, command, func(ctx context.Context, route model.Route, key normaliser.Key) (normaliser.Reply, error) {
		if invalid, ok := malformed.Get(); ok {
			c.server.unpaired(ctx, route, invalid)
			return nil, errors.WithStack(invalid)
		}
		if pairsNothing(command, c.transactions.requestID()) {
			// The reference never offers such commands, so the proxy accepts the candidate's.
			return normaliser.OK{}, nil
		}
		saved, err := c.server.claim(ctx, &claimed, c.transactions.requestID(), route, c.transactions.key(key))
		if err != nil {
			return nil, err
		}
		c.transactions.claimed(saved.names())
		return saved.value(), nil
	})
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
	return resultOf(reply)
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
func unclaimed(_ context.Context, route model.Route, _ normaliser.Key) (normaliser.Reply, error) {
	return nil, errors.Errorf("%s needs no reference reply", route)
}
