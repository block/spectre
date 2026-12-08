package dns

import (
	"context"
	"encoding/binary"
	"io"
	"maps"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"golang.org/x/net/dns/dnsmessage"

	"github.com/block/spectre/internal/logger"
)

// ttl is how long resolvers may cache an answer. Records change only when the proxy restarts.
const ttl = 60

// idleTimeout closes a TCP connection that sends no query for this long.
const idleTimeout = 10 * time.Second

// maxMessage is the largest DNS message, which bounds TCP and UDP queries alike.
const maxMessage = 65535

// Listeners are the UDP and TCP listeners of one address, which a resolver queries alike.
type Listeners struct {
	Packets net.PacketConn
	Streams net.Listener
}

// Listen opens UDP and TCP listeners on address. With port 0, both share the port UDP is given.
func Listen(ctx context.Context, address string) (Listeners, error) {
	config := net.ListenConfig{}
	packets, err := config.ListenPacket(ctx, "udp", address)
	if err != nil {
		return Listeners{}, errors.Wrapf(err, "listen for DNS on udp %s", address)
	}
	streams, err := config.Listen(ctx, "tcp", packets.LocalAddr().String())
	if err != nil {
		return Listeners{}, errors.Join(errors.Wrapf(err, "listen for DNS on tcp %s", address), packets.Close())
	}
	return Listeners{Packets: packets, Streams: streams}, nil
}

// Close closes both listeners, ignoring those already closed.
func (l Listeners) Close() error {
	closeErrors := []error{}
	for _, closer := range []io.Closer{l.Packets, l.Streams} {
		if err := closer.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			closeErrors = append(closeErrors, err)
		}
	}
	return errors.Join(closeErrors...)
}

// Server answers the candidate's DNS queries from its records.
type Server struct {
	// records are each name's address, by canonical name.
	records map[string]netip.Addr
}

// New returns a server whose records are config's, and each upstream host's. An upstream host
// resolves to the listener's IP, unless a record names it.
func New(config Config, upstreamHosts []string) (*Server, error) {
	if err := config.Validate(); err != nil {
		return nil, err
	}
	if !config.Enabled() {
		return nil, errors.New("candidate DNS needs --candidate-dns-listen")
	}
	listen, err := netip.ParseAddrPort(config.CandidateListen)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	records := map[string]netip.Addr{}
	for _, host := range upstreamHosts {
		if _, err := netip.ParseAddr(host); err == nil {
			continue
		}
		if name, ok := canonicalName(host); ok {
			records[name] = listen.Addr().Unmap()
		}
	}
	for _, record := range config.CandidateRecords {
		records[record.Name] = record.Address
	}
	return &Server{records: records}, nil
}

// Records returns the records the server answers with, by name.
func (s *Server) Records() []Record {
	records := make([]Record, 0, len(s.records))
	for _, name := range slices.Sorted(maps.Keys(s.records)) {
		records = append(records, Record{Name: name, Address: s.records[name]})
	}
	return records
}

// Serve answers queries on both listeners until ctx is cancelled or one fails,
// then closes them and waits for open TCP connections to finish.
func (s *Server) Serve(ctx context.Context, listeners Listeners) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = listeners.Close() })
	defer stop()
	connections := sync.WaitGroup{}
	defer connections.Wait()
	failures := make(chan error, 2)
	go func() { failures <- s.servePackets(ctx, listeners.Packets) }()
	go func() { failures <- s.serveStreams(ctx, listeners.Streams, &connections) }()
	first := <-failures
	cancel()
	return errors.Join(first, <-failures)
}

// servePackets answers each UDP query with one datagram.
func (s *Server) servePackets(ctx context.Context, conn net.PacketConn) error {
	buffer := make([]byte, maxMessage)
	for {
		n, from, err := conn.ReadFrom(buffer)
		if err != nil {
			if ctx.Err() != nil {
				return nil //nolint:nilerr // A closed listener is how serving ends.
			}
			return errors.Wrap(err, "read a DNS query")
		}
		reply, ok := s.answer(ctx, buffer[:n])
		if !ok {
			continue
		}
		if _, err := conn.WriteTo(reply, from); err != nil {
			logger.FromContext(ctx).DebugContext(ctx, "DNS reply was not sent", "error", err)
		}
	}
}

// serveStreams answers the queries of each TCP connection in the background.
func (s *Server) serveStreams(ctx context.Context, listener net.Listener, connections *sync.WaitGroup) error {
	for {
		conn, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil //nolint:nilerr // A closed listener is how serving ends.
			}
			return errors.Wrap(err, "accept a DNS connection")
		}
		connections.Go(func() {
			stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
			defer stop()
			defer conn.Close()
			s.serveStream(ctx, conn)
		})
	}
}

// serveStream answers queries, each preceded by its length, until the connection closes or idles.
func (s *Server) serveStream(ctx context.Context, conn net.Conn) {
	length := make([]byte, 2)
	for {
		if err := conn.SetReadDeadline(time.Now().Add(idleTimeout)); err != nil {
			return
		}
		if _, err := io.ReadFull(conn, length); err != nil {
			return
		}
		query := make([]byte, binary.BigEndian.Uint16(length))
		if _, err := io.ReadFull(conn, query); err != nil {
			return
		}
		reply, ok := s.answer(ctx, query)
		if !ok {
			return
		}
		if _, err := conn.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(reply))), reply...)); err != nil { //nolint:gosec // A reply of one question and answer.
			return
		}
	}
}

// answer replies to a query, or reports that it is not one worth replying to.
func (s *Server) answer(ctx context.Context, query []byte) (reply []byte, ok bool) {
	var parser dnsmessage.Parser
	header, err := parser.Start(query)
	if err != nil || header.Response {
		return nil, false
	}
	replyHeader := dnsmessage.Header{
		ID: header.ID, Response: true, OpCode: header.OpCode, Authoritative: true, RecursionDesired: header.RecursionDesired,
	}
	questions, err := parser.AllQuestions()
	if err != nil || len(questions) != 1 {
		replyHeader.RCode = dnsmessage.RCodeFormatError
		return build(replyHeader, None[dnsmessage.Question](), None[netip.Addr]())
	}
	question := questions[0]
	if header.OpCode != 0 {
		replyHeader.RCode = dnsmessage.RCodeNotImplemented
		return build(replyHeader, Some(question), None[netip.Addr]())
	}
	address, found := s.records[strings.ToLower(question.Name.String())]
	if !found {
		replyHeader.RCode = dnsmessage.RCodeNameError
	}
	logger.FromContext(ctx).DebugContext(ctx, "Answered a candidate DNS query", "name", question.Name.String(),
		"type", question.Type.String(), "found", found)
	if !found || !answers(question, address) {
		return build(replyHeader, Some(question), None[netip.Addr]())
	}
	return build(replyHeader, Some(question), Some(address))
}

// answers reports whether a query for a record's name asks for its address.
func answers(question dnsmessage.Question, address netip.Addr) bool {
	if question.Class != dnsmessage.ClassINET && question.Class != dnsmessage.ClassANY {
		return false
	}
	return question.Type == dnsmessage.TypeALL ||
		(question.Type == dnsmessage.TypeA && address.Is4()) ||
		(question.Type == dnsmessage.TypeAAAA && address.Is6())
}

// build writes a reply with the question, if any, and its answer, if any.
func build(header dnsmessage.Header, asked Option[dnsmessage.Question], answer Option[netip.Addr]) (reply []byte, ok bool) {
	builder := dnsmessage.NewBuilder(nil, header)
	builder.EnableCompression()
	if err := builder.StartQuestions(); err != nil {
		return nil, false
	}
	question, hasQuestion := asked.Get()
	if hasQuestion {
		if err := builder.Question(question); err != nil {
			return nil, false
		}
	}
	if err := builder.StartAnswers(); err != nil {
		return nil, false
	}
	if address, has := answer.Get(); has && hasQuestion {
		resource := dnsmessage.ResourceHeader{Name: question.Name, Class: dnsmessage.ClassINET, TTL: ttl}
		var err error
		if address.Is4() {
			err = builder.AResource(resource, dnsmessage.AResource{A: address.As4()})
		} else {
			err = builder.AAAAResource(resource, dnsmessage.AAAAResource{AAAA: address.As16()})
		}
		if err != nil {
			return nil, false
		}
	}
	message, err := builder.Finish()
	return message, err == nil
}
