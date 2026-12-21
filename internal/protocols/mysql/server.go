package mysql

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"maps"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"github.com/go-mysql-org/go-mysql/client"
	"github.com/go-mysql-org/go-mysql/mysql"
	"github.com/go-mysql-org/go-mysql/server"
	"github.com/pingcap/tidb/pkg/parser/charset"
	parsermysql "github.com/pingcap/tidb/pkg/parser/mysql"

	"github.com/block/spectre/internal/engine"
	"github.com/block/spectre/internal/httpservice/health"
	"github.com/block/spectre/internal/logger"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols"
	"github.com/block/spectre/internal/protocols/mysql/exact"
	"github.com/block/spectre/internal/protocols/mysql/normaliser"
	"github.com/block/spectre/internal/protocols/mysql/scripted"
	"github.com/block/spectre/internal/protocols/mysql/session"
	"github.com/block/spectre/internal/proxy"
	"github.com/block/spectre/internal/schema"
)

// dialTimeout limits connecting to the database when a reference connection authenticates.
const dialTimeout = 10 * time.Second

// factsLifetime is how long connections start from facts read from the database, which others may change.
const factsLifetime = time.Minute

// fallbackVersion is the MySQL version the proxy reports while it cannot reach the database.
const fallbackVersion = "8.0.0"

// Server serves reference and candidate MySQL connections on separate listeners.
// Candidate statements never reach a database under any condition.
type Server struct {
	// socket names the listeners of the paired socket.
	socket string
	// upstream is the database that reference connections reach.
	upstream string
	// user and passwordFile are the proxy's credentials for the database.
	user         string
	passwordFile string
	upstreamTLS  Option[*tls.Config]
	candidates   *proxy.Candidates
	// health is the egress readiness, which Serve sets once the listeners are served.
	health     *health.Handler
	threads    *threads
	reference  engine.Acceptor
	candidate  engine.Acceptor
	budget     *proxy.Budget
	normaliser *scripted.Normaliser
	parser     *normaliser.Parser
	// schema types the pairings egress hashes.
	schema *schema.Schema
	// facts are what the proxy last read from the database, until they expire or are forgotten.
	factsMu sync.Mutex
	facts   Option[upstreamFacts]
}

// New returns a MySQL proxy that pairs statements on the socket's egress side, as the replacements
// that scripts declared through the handle say. The mirror owns the side's candidates and engine.
func New(config Config, handle scripted.Handle, runtime protocols.Runtime, socket protocols.NamedSocket) (*Server, error) {
	if err := config.Validate(); err != nil {
		return nil, err
	}
	if err := config.validateListens(socket.Socket.Reference, socket.Socket.Candidate); err != nil {
		return nil, err
	}
	upstreamTLS, err := upstreamTLS(config.UpstreamCA)
	if err != nil {
		return nil, err
	}
	side, hasEgress := runtime.Egress.Get()
	if !hasEgress {
		return nil, errors.New("MySQL needs an egress side")
	}
	if runtime.Scripts == nil || runtime.Schema == nil || side.Candidates == nil || side.Health == nil {
		return nil, errors.New("scripts, schema, candidates and health are required")
	}
	statements, err := scripted.New(runtime.Scripts, handle, exact.New())
	if err != nil {
		return nil, errors.Wrap(err, "configure MySQL statement replacements")
	}
	parser := normaliser.NewParser()
	return &Server{
		socket:       socket.Name,
		upstream:     socket.Socket.Target.Address,
		user:         config.UpstreamUser,
		passwordFile: config.UpstreamPasswordFile,
		upstreamTLS:  upstreamTLS,
		candidates:   side.Candidates,
		health:       side.Health,
		threads:      newThreads(parser),
		reference:    side.Reference,
		candidate:    side.Candidate,
		budget:       proxy.NewBudget(config.SavedRepliesBytes),
		normaliser:   statements,
		parser:       parser,
		schema:       runtime.Schema,
	}, nil
}

// Serve accepts reference and candidate connections until the context is cancelled,
// then closes them and waits for their handlers. Egress is ready once it serves.
func (s *Server) Serve(ctx context.Context, listeners protocols.Listeners) error {
	reference, candidate := listeners.Streams[protocols.ReferenceListener(s.socket)], listeners.Streams[protocols.CandidateListener(s.socket)]
	if reference == nil || candidate == nil {
		return errors.New("MySQL listeners are not open")
	}
	stop := context.AfterFunc(ctx, func() {
		_ = reference.Close()
		_ = candidate.Close()
	})
	defer stop()
	connections := sync.WaitGroup{}
	defer connections.Wait()
	failures := make(chan error, 2)
	go func() { failures <- s.accept(ctx, reference, &connections, s.serveReference) }()
	go func() { failures <- s.accept(ctx, candidate, &connections, s.serveCandidate) }()
	s.health.SetReady(true)
	first := <-failures
	// One listener failing stops the other, so both accept loops always finish.
	_ = reference.Close()
	_ = candidate.Close()
	return errors.Join(first, <-failures)
}

// accept serves each connection of listener in the background until it closes.
func (s *Server) accept(ctx context.Context, listener net.Listener, connections *sync.WaitGroup,
	serve func(ctx context.Context, conn net.Conn),
) error {
	for {
		conn, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil //nolint:nilerr // A closed listener is how serving ends.
			}
			return errors.Wrapf(err, "accept on %s", listener.Addr())
		}
		connections.Go(func() {
			// Closing the connection unblocks a handler that is reading from it.
			stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
			defer stop()
			defer conn.Close()
			// A malformed packet ends its own connection, never the proxy.
			defer func() {
				if failure := recover(); failure != nil {
					logger.FromContext(ctx).ErrorContext(ctx, "MySQL connection failed", "panic", failure)
				}
			}()
			serve(ctx, conn)
		})
	}
}

// serveReference accepts a reference connection with any credentials, connects to
// the database with the proxy's own, and then relays between them.
func (s *Server) serveReference(ctx context.Context, conn net.Conn) {
	from := bufio.NewReader(conn)
	thread := s.threads.reserve()
	facts := s.upstreamFacts(ctx)
	asked, err := greet(conn, from, facts.version, thread)
	if err != nil {
		if ctx.Err() == nil {
			logger.FromContext(ctx).WarnContext(ctx, "MySQL reference handshake failed", "error", err)
		}
		return
	}
	upstream, err := s.connect(ctx, asked)
	if err != nil {
		logger.FromContext(ctx).WarnContext(ctx, "Reference connection has no database", "error", err)
		if err := writePacket(conn, asked.sequence, errorPayload(refusedConnection(err))); err != nil {
			logger.FromContext(ctx).DebugContext(ctx, "Reference left before its refusal", "error", err)
		}
		return
	}
	defer upstream.Close()
	if err := writePacket(conn, asked.sequence, okPayload(asked.capability)); err != nil {
		return
	}
	release := s.threads.connect(thread, upstream.GetConnectionID())
	defer release()
	database := None[string]()
	if asked.database != "" {
		database = Some(asked.database)
	}
	observer := newObserver(ctx, s, s.normaliser, session.New(facts.defaults, asked.collation, database), asked.capability)
	if asked.database != "" {
		observer.loggedIn(asked.database)
	}
	relay(ctx, s.threads, observer, conn, from, upstream.Conn.Conn)
}

// refusedConnection is the error a reference gets when the proxy cannot connect it:
// the database's own, or one that says the proxy failed.
func refusedConnection(err error) error {
	if reported, ok := errors.AsType[*mysql.MyError](err); ok {
		return reported
	}
	return mysql.NewError(mysql.ER_UNKNOWN_ERROR, "SPECTRE: the proxy cannot connect to the database")
}

// connect connects to the database with the reference's collation, database and
// features, and checks that the database uses the same features.
func (s *Server) connect(ctx context.Context, login login) (*client.Conn, error) {
	collation, err := charset.GetCollationByID(int(login.collation))
	if err != nil {
		return nil, errors.Errorf("the proxy does not know MySQL collation %d", login.collation)
	}
	upstream, err := s.dial(ctx, login.database, func(c *client.Conn) error {
		for feature := uint32(1); feature != 0; feature <<= 1 {
			switch {
			case passedCapabilities&feature == 0:
			case login.capability&feature == 0:
				c.UnsetCapability(feature)
			case feature != mysql.CLIENT_DEPRECATE_EOF:
				// The client asks for end-of-file deprecation unless it is unset.
				if err := c.SetCapability(feature); err != nil {
					return errors.Wrapf(err, "ask for MySQL capability %s", mysql.CapNames[feature])
				}
			}
		}
		c.UnsetCapability(heldBackCapabilities)
		c.SetAttributes(login.attributes)
		return errors.WithStack(c.SetCollation(collation.Name))
	})
	if err != nil {
		return nil, err
	}
	used := negotiated(upstream) & (passedCapabilities | heldBackCapabilities)
	if used != login.capability&passedCapabilities {
		_ = upstream.Close()
		return nil, errors.Errorf("the database uses MySQL capabilities %#x where the reference asked for %#x",
			used, login.capability&passedCapabilities)
	}
	return upstream, nil
}

// negotiated returns the capabilities that a database connection uses.
func negotiated(upstream *client.Conn) uint32 {
	used := uint32(0)
	names := strings.Split(upstream.CapabilityString(), "|")
	for capability, name := range mysql.CapNames {
		if slices.Contains(names, name) {
			used |= capability
		}
	}
	return used
}

// dial connects to the database with the proxy's credentials, and selects database
// if one is named. The password file is read for every connection, so it can be rotated.
func (s *Server) dial(ctx context.Context, database string, options ...client.Option) (*client.Conn, error) {
	password, err := os.ReadFile(s.passwordFile)
	if err != nil {
		return nil, errors.Wrap(err, "read the MySQL password file")
	}
	if config, ok := s.upstreamTLS.Get(); ok {
		options = append(options, func(c *client.Conn) error {
			c.SetTLSConfig(config)
			return nil
		})
	}
	upstream, err := client.ConnectWithContext(ctx, s.upstream, s.user, strings.TrimRight(string(password), "\r\n"), database,
		dialTimeout, options...)
	return upstream, errors.WithStack(err)
}

// upstreamFacts are what the proxy reads from the database: its version, which clients adapt their
// statements to, and the defaults that a connection's session starts from. A session keeps the defaults it started from.
type upstreamFacts struct {
	version  string
	defaults session.Defaults
	read     time.Time
}

// upstreamFacts returns what the proxy last read from the database, reading it again once it expires. While it
// cannot read them, it reports a fallback version and defaults that leave every setting unknown.
func (s *Server) upstreamFacts(ctx context.Context) upstreamFacts {
	s.factsMu.Lock()
	defer s.factsMu.Unlock()
	if facts, ok := s.facts.Get(); ok && time.Since(facts.read) < factsLifetime {
		return facts
	}
	upstream, err := s.dial(ctx, "")
	if err != nil {
		return upstreamFacts{version: fallbackVersion, defaults: session.UnreadDefaults()}
	}
	defer upstream.Close()
	defaults, err := readDefaults(upstream)
	if err != nil {
		logger.FromContext(ctx).WarnContext(ctx, "MySQL session defaults are not read", "error", err)
		return upstreamFacts{version: upstream.GetServerVersion(), defaults: session.UnreadDefaults()}
	}
	facts := upstreamFacts{version: upstream.GetServerVersion(), defaults: defaults, read: time.Now()}
	s.facts = Some(facts)
	return facts
}

// forgetFacts makes the next connection read the database's facts again, after a reference changed them.
func (s *Server) forgetFacts() {
	s.factsMu.Lock()
	defer s.factsMu.Unlock()
	s.facts = None[upstreamFacts]()
}

// readDefaults reads a fresh session's settings from the database, how reads of every setting describe it,
// and each database's character set.
func readDefaults(upstream *client.Conn) (session.Defaults, error) {
	sessionQuery, globalQuery := session.DefaultsQueries()
	nameAndValue := func(result *mysql.Result, row int) (string, Option[string], error) {
		return textPair(result, row, 0, 1)
	}
	sessionRows, err := queried(upstream, sessionQuery, nameAndValue)
	if err != nil {
		return session.Defaults{}, err
	}
	globalRows, err := queried(upstream, globalQuery, nameAndValue)
	if err != nil {
		return session.Defaults{}, err
	}
	read := session.Read{Session: sessionRows, Global: globalRows}
	read.Variables, err = readVariables(upstream, slices.Collect(maps.Keys(sessionRows)))
	if err != nil {
		return session.Defaults{}, err
	}
	read.Schemas, err = queried(upstream, session.SchemasQuery(), func(result *mysql.Result, row int) (string, session.Schema, error) {
		name, characterSet, nameErr := textPair(result, row, 0, 1)
		collation, collationErr := result.GetString(row, 2)
		if err := errors.Join(nameErr, collationErr); err != nil {
			return "", session.Schema{}, errors.WithStack(err)
		}
		return name, session.Schema{CharacterSet: characterSet.Default(""), Collation: strings.Clone(collation)}, nil
	})
	if err != nil {
		return session.Defaults{}, err
	}
	read.Collations, err = queried(upstream, session.CollationsQuery(), collationRow)
	if err != nil {
		return session.Defaults{}, err
	}
	return session.NewDefaults(read), nil
}

// collationRow reads a row of the statement from session.CollationsQuery.
func collationRow(result *mysql.Result, row int) (string, session.Collation, error) {
	name, nameErr := result.GetString(row, 0)
	characterSet, characterSetErr := result.GetString(row, 1)
	id, idErr := result.GetUint(row, 2)
	isDefault, defaultErr := result.GetInt(row, 3)
	width, widthErr := result.GetUint(row, 4)
	if err := errors.Join(nameErr, characterSetErr, idErr, defaultErr, widthErr); err != nil {
		return "", session.Collation{}, errors.WithStack(err)
	}
	return strings.Clone(name), session.Collation{
		ID: uint16(id), CharacterSet: strings.Clone(characterSet), Default: isDefault == 1, Width: uint32(width), //nolint:gosec // IDs and widths are small.
	}, nil
}

// readVariables reads every named setting in one row, as a client reads them, with the columns that describe them.
func readVariables(upstream *client.Conn, names []string) (map[string]session.Variable, error) {
	query, read := session.VariablesQuery(names)
	result, err := upstream.Execute(query)
	if err != nil {
		return nil, errors.Wrap(err, "read settings")
	}
	defer result.Close()
	if result.RowNumber() != 1 || len(result.Fields) != len(read) {
		return nil, errors.New("read settings: the reply is not one row of the settings")
	}
	variables := make(map[string]session.Variable, len(read))
	for index, name := range read {
		text, err := result.GetString(0, index)
		null, nullErr := result.IsNull(0, index)
		if err := errors.Join(err, nullErr); err != nil {
			return nil, errors.Wrap(err, "read settings")
		}
		value := Some(strings.Clone(text))
		if null {
			value = None[string]()
		}
		variables[name] = session.Variable{Column: columnOf(result.Fields[index]), Value: value}
	}
	return variables, nil
}

// queried runs a statement and keys each of its rows by what read returns.
func queried[V any](upstream *client.Conn, query string, read func(result *mysql.Result, row int) (string, V, error)) (map[string]V, error) {
	result, err := upstream.Execute(query)
	if err != nil {
		return nil, errors.Wrap(err, "read session defaults")
	}
	defer result.Close()
	rows := map[string]V{}
	for row := range result.RowNumber() {
		key, value, err := read(result, row)
		if err != nil {
			return nil, errors.Wrap(err, "read session defaults")
		}
		rows[key] = value
	}
	return rows, nil
}

// textPair returns the text of two columns of a row, the second of which may be NULL. The strings share the
// result's buffer, which Close returns for reuse, so they are copied.
func textPair(result *mysql.Result, row, name, value int) (string, Option[string], error) {
	key, keyErr := result.GetString(row, name)
	text, textErr := result.GetString(row, value)
	null, nullErr := result.IsNull(row, value)
	if err := errors.Join(keyErr, textErr, nullErr); err != nil {
		return "", None[string](), errors.WithStack(err)
	}
	if null {
		return strings.Clone(key), None[string](), nil
	}
	return strings.Clone(key), Some(strings.Clone(text)), nil
}

// serveCandidate answers a candidate connection without a database. It accepts any
// credentials, and reports the version the reference sees.
func (s *Server) serveCandidate(ctx context.Context, conn net.Conn) {
	facts := s.upstreamFacts(ctx)
	wireServer := server.NewServerWithAuth(facts.version, mysql.DEFAULT_COLLATION_ID, mysql.AUTH_NATIVE_PASSWORD, nil, nil, acceptAny{})
	candidate := newCandidateConn(ctx, s, s.normaliser.NewSession())
	wire, err := wireServer.NewCustomizedConn(newMultiStatementHandshake(conn), anyUser{}, candidate)
	if err != nil {
		if ctx.Err() == nil {
			logger.FromContext(ctx).WarnContext(ctx, "MySQL handshake failed", "error", err)
		}
		return
	}
	candidate.serve(wire, facts.defaults)
}

// multiStatementHandshake advertises CLIENT_MULTI_STATEMENTS in the handshake, its connection's
// first write, as the wire library offers no way to. Drivers send several statements only if offered.
type multiStatementHandshake struct {
	net.Conn
	written bool
}

func newMultiStatementHandshake(conn net.Conn) *multiStatementHandshake {
	return &multiStatementHandshake{Conn: conn}
}

func (c *multiStatementHandshake) Write(data []byte) (n int, err error) {
	if !c.written {
		c.written = true
		// The flag is bit 16, in the upper capability bytes 19 bytes past the server version's end.
		if end := bytes.IndexByte(data[5:], 0); end >= 0 && 5+end+19 < len(data) {
			data[5+end+19] |= byte(mysql.CLIENT_MULTI_STATEMENTS >> 16)
		}
	}
	return errors.WithStack2(c.Conn.Write(data))
}

// offering reports whether the candidate still takes units, so reference replies
// are worth reading. A quarantine in either direction stops it taking them.
func (s *Server) offering() bool {
	return !s.candidates.QuarantineStatus().Ok()
}

// commands is what a normaliser sees of a database selection, or of each statement of a text command, read
// under the session's SQL mode.
func (s *Server) commands(code byte, text string, mode parsermysql.SQLMode) []normaliser.Command {
	if code == mysql.COM_INIT_DB {
		return []normaliser.Command{normaliser.UseDatabase{Name: text}}
	}
	return s.parser.ParseInMode(text, mode)
}

// eachStatement runs the commands of a text in turn until run returns false. The database reads each
// statement only once those before it ran, so one that changes the SQL mode changes how the rest read.
func (s *Server) eachStatement(sessionMode func() parsermysql.SQLMode, text string, commands []normaliser.Command,
	run func(index int, command normaliser.Command) (more bool),
) {
	for index := 0; index < len(commands); index++ {
		mode := sessionMode()
		if !run(index, commands[index]) {
			return
		}
		if changed := sessionMode(); changed != mode && index+1 < len(commands) {
			remaining := s.parser.Remaining(text, commands, index+1, changed)
			commands = append(slices.Clip(commands[:index+1]), remaining...)
		}
	}
}

// reserve claims size bytes of the saved replies budget, and reports whether they fit.
func (s *Server) reserve(size int) (reserved bool) {
	return s.budget.Reserve(size)
}

// release returns size bytes that reserve claimed.
func (s *Server) release(size int) {
	s.budget.Release(size)
}

// offer hands the units of one reference command to the engine, which keeps them for
// candidate claims. Replies beyond the budget quarantine the candidate.
func (s *Server) offer(ctx context.Context, units []scopedUnit) {
	if !s.offering() {
		return
	}
	for _, unit := range units {
		requestID, ok := unit.requestID.Get()
		if !ok {
			// The observer quarantines the candidate for units of no request instead of offering them.
			continue
		}
		saved, reserved := reserveReply(s.budget, unit.Reply, unit.Statement)
		if !reserved {
			s.exceed(ctx, []scopedUnit{unit})
			return
		}
		saved.name(unit.names)
		unitCtx := ctx
		if unit.Optional {
			unitCtx = engine.WithOptionalRequest(ctx)
		}
		decision, err := s.reference.ProcessRequest(unitCtx, Some(requestID), unit.Route, None[string](), s.request(unit.pairing))
		forward, ok := decision.(engine.DecisionForward)
		if err != nil || !ok {
			saved.Release()
			logger.FromContext(ctx).ErrorContext(ctx, "Reference unit was not recorded", "route", unit.Route, "error", err)
			continue
		}
		s.reference.ProcessResponse(ctx, forward.Exchange, engine.Response{Raw: saved, Decode: undecoded})
	}
}

// exceed quarantines the candidate for units whose replies are beyond the budget.
func (s *Server) exceed(ctx context.Context, units []scopedUnit) {
	for _, unit := range units {
		s.candidates.Quarantine(ctx, model.QuarantineReason{
			Kind:    model.QuarantineCapacity,
			Traffic: Some(model.Traffic{Direction: model.Egress, Protocol: scripted.Protocol, Route: unit.Route}),
			Detail:  "saved reference replies exceed the MySQL saved replies size",
		})
	}
}

// admit starts a candidate command that stop cancels, unless candidate work is
// refused. finish ends an admitted command.
func (s *Server) admit(ctx context.Context, stop context.CancelFunc) (finish func(), admitted bool) {
	run, ok := s.candidates.Start(ctx, stop).Get()
	if !ok {
		return func() {}, false
	}
	return func() { s.candidates.Finish(run) }, true
}

// claim waits for the reply of an equivalent reference unit of the same request, and keeps it in
// claimed until released. The engine quarantines the candidate when there is none, or no request.
func (s *Server) claim(ctx context.Context, claimed *[]*savedReply, requestID Option[engine.RequestID], route model.Route,
	by pairing,
) (*savedReply, error) {
	decision, err := s.candidate.ProcessRequest(ctx, requestID, route, None[string](), s.request(by))
	if err != nil {
		return nil, errors.WithStack(err)
	}
	intercept, ok := decision.(engine.DecisionIntercept)
	if !ok {
		return nil, errors.Errorf("engine decided %T for a candidate unit", decision)
	}
	saved, ok := intercept.Raw.(*savedReply)
	if !ok {
		intercept.Raw.Release()
		return nil, errors.Errorf("engine replayed %T for a candidate unit", intercept.Raw)
	}
	*claimed = append(*claimed, saved)
	return saved, nil
}

// unable quarantines the candidate for a command that cannot be answered.
func (s *Server) unable(ctx context.Context, route model.Route, reason string) {
	s.quarantine(ctx, model.QuarantineUnable, route, reason)
}

// unpaired quarantines the candidate for a statement that names no valid request.
func (s *Server) unpaired(ctx context.Context, route model.Route, err error) {
	s.quarantine(ctx, model.QuarantinePairing, route, err.Error())
}

// unmatched quarantines the candidate for a statement that no reference reply answers.
func (s *Server) unmatched(ctx context.Context, route model.Route, reason string) {
	s.quarantine(ctx, model.QuarantineUnmatched, route, reason)
}

// divergent quarantines the candidate for a statement that differs from the reference's it pairs with.
func (s *Server) divergent(ctx context.Context, route model.Route, reason string) {
	s.quarantine(ctx, model.QuarantineDivergent, route, reason)
}

func (s *Server) quarantine(ctx context.Context, kind model.QuarantineKind, route model.Route, detail string) {
	s.candidates.Quarantine(ctx, model.QuarantineReason{
		Kind:    kind,
		Traffic: Some(model.Traffic{Direction: model.Egress, Protocol: scripted.Protocol, Route: route}),
		Detail:  detail,
	})
}

// request is the payload egress hashes to pair a unit.
func (s *Server) request(by pairing) func(ctx context.Context) (schema.Value, error) {
	return func(context.Context) (schema.Value, error) {
		declared, err := s.schema.Type(scripted.Pairing)
		if err != nil {
			return nil, errors.WithStack(err)
		}
		data, err := json.Marshal(by)
		if err != nil {
			return nil, errors.Wrap(err, "encode pairing")
		}
		return errors.WithStack2(schema.Decode(declared, data))
	}
}

// undecoded is the content of saved replies, which only replay and are never compared.
func undecoded(context.Context) engine.Content {
	return engine.Content{Failure: Some(errors.New("MySQL replies are not decoded"))}
}
