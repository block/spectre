package redis

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"maps"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/engine"
	"github.com/block/spectre/internal/httpservice/health"
	"github.com/block/spectre/internal/logger"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/netaddr"
	"github.com/block/spectre/internal/protocols"
	"github.com/block/spectre/internal/protocols/redis/command"
	"github.com/block/spectre/internal/protocols/redis/resp"
	"github.com/block/spectre/internal/protocols/redis/scripted"
	"github.com/block/spectre/internal/proxy"
	"github.com/block/spectre/internal/schema"
)

// dialTimeout limits connecting to Redis when a reference connection opens.
const dialTimeout = 10 * time.Second

// Server serves the reference and candidate connections of each paired Redis socket.
// Candidate commands never reach Redis under any condition.
type Server struct {
	sockets    map[string]upstream
	candidates *proxy.Candidates
	// health is the egress readiness, which Serve sets once the listeners are served.
	health    *health.Handler
	reference engine.Acceptor
	candidate engine.Acceptor
	budget    *proxy.Budget
	routes    *scripted.Routes
	// schema types the pairings egress hashes.
	schema *schema.Schema
	// connections numbers candidate connections, for CLIENT ID.
	connections atomic.Int64
}

// upstream is the Redis server a socket's reference connections reach.
type upstream struct {
	address string
	tls     Option[*tls.Config]
}

// New returns a Redis proxy that pairs commands on the egress side of every socket of the runtime,
// as the rules that scripts declared through the handle name them. The mirror owns the side's candidates and engine.
func New(config Config, handle scripted.Handle, runtime protocols.Runtime) (*Server, error) {
	if err := config.Validate(); err != nil {
		return nil, err
	}
	side, err := egressSide(runtime)
	if err != nil {
		return nil, err
	}
	routes, err := scripted.NewRoutes(handle.Declared(runtime.Scripts.Program()).Rules)
	if err != nil {
		return nil, errors.Wrap(err, "read Redis rules")
	}
	sockets, err := upstreams(config, runtime.Sockets)
	if err != nil {
		return nil, err
	}
	return &Server{
		sockets:    sockets,
		candidates: side.Candidates,
		health:     side.Health,
		reference:  side.Reference,
		candidate:  side.Candidate,
		budget:     proxy.NewBudget(config.SavedRepliesBytes),
		routes:     routes,
		schema:     runtime.Schema,
	}, nil
}

// egressSide is the runtime's egress side, once the runtime has everything the proxy needs.
func egressSide(runtime protocols.Runtime) (protocols.Side, error) {
	side, hasEgress := runtime.Egress.Get()
	if !hasEgress {
		return protocols.Side{}, errors.New("Redis needs an egress side")
	}
	if runtime.Scripts == nil || runtime.Schema == nil {
		return protocols.Side{}, errors.New("scripts and schema are required")
	}
	if side.Candidates == nil || side.Health == nil {
		return protocols.Side{}, errors.New("candidates and health are required")
	}
	return side, nil
}

// upstreams are the Redis servers of each socket.
func upstreams(config Config, sockets map[string]protocols.Socket) (map[string]upstream, error) {
	read := map[string]upstream{}
	for name, socket := range sockets {
		// The candidate listener replays the reference's replies to any client, and the
		// reference's credentials cross the plaintext hop to the proxy.
		if !socket.ListensLocally() {
			return nil, errors.Errorf("Redis socket %s must listen on a loopback IP address or a unix socket", name)
		}
		target, err := config.upstream(socket.Target.Address)
		if err != nil {
			return nil, errors.Wrapf(err, "socket %s", name)
		}
		read[name] = target
	}
	return read, nil
}

// Serve accepts the reference and candidate connections of every socket until the context is
// cancelled, then closes them and waits for their handlers. Egress is ready once it serves.
func (s *Server) Serve(ctx context.Context, listeners protocols.Listeners) error {
	all := []served{}
	for _, name := range slices.Sorted(maps.Keys(s.sockets)) {
		reference, candidate := listeners.Streams[protocols.ReferenceListener(name)], listeners.Streams[protocols.CandidateListener(name)]
		if reference == nil || candidate == nil {
			return errors.Errorf("Redis listeners of socket %s are not open", name)
		}
		target := s.sockets[name]
		all = append(all,
			newServed(reference, func(ctx context.Context, conn net.Conn) { newReferenceConn(ctx, s).serve(conn, target) }),
			newServed(candidate, func(ctx context.Context, conn net.Conn) {
				newCandidateConn(ctx, s, s.connections.Add(1)).serve(conn)
			}))
	}
	closeAll := func() {
		for _, each := range all {
			each.close()
		}
	}
	stop := context.AfterFunc(ctx, closeAll)
	defer stop()
	connections := sync.WaitGroup{}
	defer connections.Wait()
	failures := make(chan error, len(all))
	for _, each := range all {
		go func() { failures <- each.accept(ctx, &connections) }()
	}
	s.health.SetReady(true)
	first := <-failures
	// One listener failing stops the others, so every accept loop finishes.
	closeAll()
	errs := []error{first}
	for range len(all) - 1 {
		errs = append(errs, <-failures)
	}
	return errors.Join(errs...)
}

// served is a listener and how each of its connections is served.
type served struct {
	listener net.Listener
	serve    func(ctx context.Context, conn net.Conn)
}

// newServed serves each connection of listener with serve.
func newServed(listener net.Listener, serve func(ctx context.Context, conn net.Conn)) served {
	return served{listener: listener, serve: serve}
}

// close stops the listener, which ends accept.
func (s served) close() {
	_ = s.listener.Close()
}

// accept serves each connection of the listener in the background until it closes.
func (s served) accept(ctx context.Context, connections *sync.WaitGroup) error {
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil //nolint:nilerr // A closed listener is how serving ends.
			}
			return errors.Wrapf(err, "accept on %s", s.listener.Addr())
		}
		connections.Go(func() {
			// Closing the connection unblocks a handler that is reading from it.
			stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
			defer stop()
			defer conn.Close()
			s.serve(ctx, conn)
		})
	}
}

// dial connects to a socket's Redis server.
func (s *Server) dial(ctx context.Context, target upstream) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	conn, err := netaddr.ParseListen(target.address).Dial(ctx)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	config, secure := target.tls.Get()
	if !secure {
		return conn, nil
	}
	client := tls.Client(conn, config)
	if err := client.HandshakeContext(ctx); err != nil {
		_ = conn.Close()
		return nil, errors.Wrap(err, "Redis TLS handshake")
	}
	return client, nil
}

// offering reports whether the candidate still takes units, so reference replies are worth
// keeping. A quarantine in either direction stops it taking them.
func (s *Server) offering() bool {
	return !s.candidates.QuarantineStatus().Ok()
}

// unit is a reference command or MULTI block that a candidate may pair with, and its reply.
type unit struct {
	requestID engine.RequestID
	route     model.Route
	optional  bool
	pairing   command.Pairing
	reply     resp.Value
	// protocol is the RESP version the reply was read in.
	protocol int
	// shapes are the reply shapes of each command's spelling.
	shapes []command.Reply
	// transaction reports whether the unit is a MULTI block, whose reply holds one for each command.
	transaction bool
}

// offer hands a reference unit to the engine, which keeps it for candidate claims. Replies beyond the
// budget quarantine the candidate.
func (s *Server) offer(ctx context.Context, offered unit) {
	if !s.offering() {
		return
	}
	saved, reserved := reserveReply(s.budget, offered)
	if !reserved {
		s.candidates.Quarantine(ctx, model.QuarantineReason{
			Kind:    model.QuarantineCapacity,
			Traffic: Some(model.Traffic{Direction: model.Egress, Protocol: scripted.Protocol, Route: offered.route}),
			Detail:  "saved reference replies exceed the Redis saved replies size",
		})
		return
	}
	unitCtx := ctx
	if offered.optional {
		unitCtx = engine.WithOptionalRequest(ctx)
	}
	decision, err := s.reference.ProcessRequest(unitCtx, Some(offered.requestID), offered.route, None[string](), s.request(offered.pairing))
	forward, ok := decision.(engine.DecisionForward)
	if err != nil || !ok {
		saved.Release()
		logger.FromContext(ctx).ErrorContext(ctx, "Reference Redis command was not recorded", "route", offered.route, "error", err)
		return
	}
	s.reference.ProcessResponse(ctx, forward.Exchange, engine.Response{Raw: saved, Decode: undecoded})
}

// claim waits for the saved reply of an equivalent reference unit of the same request. The engine
// quarantines the candidate when there is none, or no request. The caller releases the reply.
func (s *Server) claim(ctx context.Context, requestID Option[engine.RequestID], route model.Route, pairing command.Pairing) (*savedReply, error) {
	decision, err := s.candidate.ProcessRequest(ctx, requestID, route, None[string](), s.request(pairing))
	if err != nil {
		return nil, errors.WithStack(err)
	}
	intercept, ok := decision.(engine.DecisionIntercept)
	if !ok {
		return nil, errors.Errorf("engine decided %T for a candidate Redis command", decision)
	}
	saved, ok := intercept.Raw.(*savedReply)
	if !ok {
		intercept.Raw.Release()
		return nil, errors.Errorf("engine replayed %T for a candidate Redis command", intercept.Raw)
	}
	return saved, nil
}

// admit starts a candidate command that stop cancels, unless candidate work is refused. finish
// ends an admitted command.
func (s *Server) admit(ctx context.Context, stop context.CancelFunc) (finish func(), admitted bool) {
	run, ok := s.candidates.Start(ctx, stop).Get()
	if !ok {
		return func() {}, false
	}
	return func() { s.candidates.Finish(run) }, true
}

// route names a command's traffic, and reports whether the candidate may leave it out.
func (s *Server) route(read command.Command) (model.Route, bool) {
	return s.routes.Route(read)
}

// unable quarantines the candidate for a command that cannot be answered.
func (s *Server) unable(ctx context.Context, route model.Route, reason string) {
	s.quarantine(ctx, model.QuarantineUnable, route, reason)
}

// unpaired quarantines the candidate for a command that names no valid request.
func (s *Server) unpaired(ctx context.Context, route model.Route, err error) {
	s.quarantine(ctx, model.QuarantinePairing, route, err.Error())
}

func (s *Server) quarantine(ctx context.Context, kind model.QuarantineKind, route model.Route, detail string) {
	s.candidates.Quarantine(ctx, model.QuarantineReason{
		Kind:    kind,
		Traffic: Some(model.Traffic{Direction: model.Egress, Protocol: scripted.Protocol, Route: route}),
		Detail:  detail,
	})
}

// request is the payload egress hashes to pair a unit.
func (s *Server) request(pairing command.Pairing) func(ctx context.Context) (schema.Value, error) {
	return func(context.Context) (schema.Value, error) {
		declared, err := s.schema.Type(command.PairingType)
		if err != nil {
			return nil, errors.WithStack(err)
		}
		data, err := json.Marshal(pairing)
		if err != nil {
			return nil, errors.Wrap(err, "encode Redis pairing")
		}
		return errors.WithStack2(schema.Decode(declared, data))
	}
}

// undecoded is the content of saved replies, which only replay and are never compared.
func undecoded(context.Context) engine.Content {
	return engine.Content{Failure: Some(errors.New("Redis replies are not decoded"))}
}

// savedReply is a reference unit's reply, kept for a candidate claim within the saved replies budget.
type savedReply struct {
	reply       resp.Value
	protocol    int
	shapes      []command.Reply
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
		reply: offered.reply, protocol: offered.protocol, shapes: offered.shapes, transaction: offered.transaction, budget: budget, size: size,
	}, true
}

// Release returns the reply's memory to the budget. It is safe to call more than once.
func (s *savedReply) Release() {
	s.once.Do(func() { s.budget.Release(s.size) })
}

// ranCommands reports whether a MULTI block's reply holds the replies of count commands, rather
// than saying the block was aborted or failed.
func (s *savedReply) ranCommands(count int) bool {
	if s.reply.IsNull() || s.reply.IsError() {
		return false
	}
	return len(s.reply.Elements) == count
}

// answer is the reply as a candidate command of the given shapes reads it, in the candidate's protocol.
func (s *savedReply) answer(shapes []command.Reply, protocol int) (resp.Value, error) {
	reply, err := s.translate(shapes)
	if err != nil {
		return resp.Value{}, err
	}
	if protocol < 3 {
		return reply.RESP2(), nil
	}
	return reply, nil
}

// translate turns the reference's reply into the one the candidate's spellings get. A MULTI block's
// reply holds one reply for each of its commands.
func (s *savedReply) translate(shapes []command.Reply) (resp.Value, error) {
	if len(shapes) != len(s.shapes) {
		return resp.Value{}, errors.New("the candidate's commands do not match the reference's")
	}
	if !s.transaction {
		translated, err := command.Translate(s.reply, s.shapes[0], shapes[0])
		return translated, errors.WithStack(err)
	}
	if !s.ranCommands(len(shapes)) {
		return s.reply, nil
	}
	elements := make([]resp.Value, len(shapes))
	for index, element := range s.reply.Elements {
		translated, err := command.Translate(element, s.shapes[index], shapes[index])
		if err != nil {
			return resp.Value{}, errors.WithStack(err)
		}
		elements[index] = translated
	}
	return resp.Value{Kind: s.reply.Kind, Elements: elements}, nil
}
