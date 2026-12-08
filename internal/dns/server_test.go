package dns_test

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/netip"
	"testing"

	"github.com/alecthomas/assert/v2"
	"golang.org/x/net/dns/dnsmessage"

	"github.com/block/spectre/internal/dns"
)

// serve answers queries on a free loopback port with config's records and upstreamHosts', until the test ends.
func serve(t *testing.T, config dns.Config, upstreamHosts ...string) dns.Listeners {
	t.Helper()
	listeners, err := dns.Listen(t.Context(), "127.0.0.1:0")
	assert.NoError(t, err)
	config.CandidateListen = listeners.Packets.LocalAddr().String()
	server, err := dns.New(config, upstreamHosts)
	assert.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	served := make(chan error, 1)
	go func() { served <- server.Serve(ctx, listeners) }()
	t.Cleanup(func() {
		cancel()
		assert.NoError(t, <-served)
	})
	return listeners
}

// resolver queries address over network, as the Go resolver does, without the host's configuration.
func resolver(network string, address net.Addr) *net.Resolver {
	return &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _ string, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, address.String())
	}}
}

func TestServerAnswersRecordsAndUpstreams(t *testing.T) {
	listeners := serve(t, dns.Config{CandidateRecords: []dns.Record{
		{Name: "db.example.com.", Address: netip.MustParseAddr("127.0.0.10")},
		{Name: "v6.example.com.", Address: netip.MustParseAddr("::1")},
	}}, "mysql.example.com", "db.example.com", "10.0.0.1")
	for _, test := range []struct {
		name     string
		host     string
		family   string
		expected []netip.Addr
	}{
		{name: "Record", host: "db.example.com.", family: "ip4", expected: []netip.Addr{netip.MustParseAddr("127.0.0.10")}},
		{name: "CaseInsensitive", host: "DB.Example.COM.", family: "ip4", expected: []netip.Addr{netip.MustParseAddr("127.0.0.10")}},
		{name: "Upstream", host: "mysql.example.com.", family: "ip", expected: []netip.Addr{netip.MustParseAddr("127.0.0.1")}},
		{name: "IPv6", host: "v6.example.com.", family: "ip6", expected: []netip.Addr{netip.MustParseAddr("::1")}},
	} {
		for _, network := range []struct {
			name    string
			network string
			address net.Addr
		}{{"UDP", "udp", listeners.Packets.LocalAddr()}, {"TCP", "tcp", listeners.Streams.Addr()}} {
			t.Run(test.name+network.name, func(t *testing.T) {
				addresses, err := resolver(network.network, network.address).LookupNetIP(t.Context(), test.family, test.host)
				assert.NoError(t, err)
				assert.Equal(t, test.expected, addresses)
			})
		}
	}
}

func TestServerRecordsPreferConfiguredAddresses(t *testing.T) {
	config := dns.Config{CandidateListen: "127.0.0.1:50053", CandidateRecords: []dns.Record{
		{Name: "db.example.com.", Address: netip.MustParseAddr("127.0.0.10")},
	}}
	server, err := dns.New(config, []string{"mysql.example.com", "DB.example.com", "10.0.0.1"})
	assert.NoError(t, err)
	assert.Equal(t, []dns.Record{
		{Name: "db.example.com.", Address: netip.MustParseAddr("127.0.0.10")},
		{Name: "mysql.example.com.", Address: netip.MustParseAddr("127.0.0.1")},
	}, server.Records())
}

func TestServerAnswersNoOtherName(t *testing.T) {
	listeners := serve(t, dns.Config{CandidateRecords: []dns.Record{{Name: "db.example.com.", Address: netip.MustParseAddr("127.0.0.10")}}})
	for _, test := range []struct {
		name  string
		query dnsmessage.Question
		rcode dnsmessage.RCode
		count int
	}{
		{name: "UnknownName", query: question("other.example.com.", dnsmessage.TypeA), rcode: dnsmessage.RCodeNameError},
		{name: "SearchDomain", query: question("db.example.com.default.svc.cluster.local.", dnsmessage.TypeA), rcode: dnsmessage.RCodeNameError},
		{name: "OtherFamily", query: question("db.example.com.", dnsmessage.TypeAAAA), rcode: dnsmessage.RCodeSuccess},
		{name: "OtherType", query: question("db.example.com.", dnsmessage.TypeTXT), rcode: dnsmessage.RCodeSuccess},
		{name: "Any", query: question("db.example.com.", dnsmessage.TypeALL), rcode: dnsmessage.RCodeSuccess, count: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			header, answers := exchange(t, listeners.Packets.LocalAddr(), 7, []dnsmessage.Question{test.query})
			assert.Equal(t, dnsmessage.Header{ID: 7, Response: true, Authoritative: true, RecursionDesired: true, RCode: test.rcode}, header)
			assert.Equal(t, test.count, answers)
		})
	}
}

func TestServerRefusesSeveralQuestions(t *testing.T) {
	listeners := serve(t, dns.Config{})
	header, answers := exchange(t, listeners.Packets.LocalAddr(), 9, []dnsmessage.Question{
		question("a.example.com.", dnsmessage.TypeA), question("b.example.com.", dnsmessage.TypeA),
	})
	assert.Equal(t, dnsmessage.Header{ID: 9, Response: true, Authoritative: true, RecursionDesired: true, RCode: dnsmessage.RCodeFormatError}, header)
	assert.Equal(t, 0, answers)
}

func TestServerAnswersSeveralQueriesOnOneConnection(t *testing.T) {
	listeners := serve(t, dns.Config{CandidateRecords: []dns.Record{{Name: "db.example.com.", Address: netip.MustParseAddr("127.0.0.10")}}})
	conn, err := net.Dial("tcp", listeners.Streams.Addr().String())
	assert.NoError(t, err)
	defer conn.Close()
	ids := []uint16{}
	for id := range uint16(3) {
		query := message(t, id, []dnsmessage.Question{question("db.example.com.", dnsmessage.TypeA)})
		_, err := conn.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(query))), query...)) //nolint:gosec // A short query.
		assert.NoError(t, err)
		length := make([]byte, 2)
		_, err = io.ReadFull(conn, length)
		assert.NoError(t, err)
		reply := make([]byte, binary.BigEndian.Uint16(length))
		_, err = io.ReadFull(conn, reply)
		assert.NoError(t, err)
		var parser dnsmessage.Parser
		header, err := parser.Start(reply)
		assert.NoError(t, err)
		ids = append(ids, header.ID)
	}
	assert.Equal(t, []uint16{0, 1, 2}, ids)
}

func question(name string, kind dnsmessage.Type) dnsmessage.Question {
	return dnsmessage.Question{Name: dnsmessage.MustNewName(name), Type: kind, Class: dnsmessage.ClassINET}
}

// message is a query with id that asks questions and desires recursion, as stub resolvers send.
func message(t *testing.T, id uint16, questions []dnsmessage.Question) []byte {
	t.Helper()
	query, err := (&dnsmessage.Message{Header: dnsmessage.Header{ID: id, RecursionDesired: true}, Questions: questions}).Pack()
	assert.NoError(t, err)
	return query
}

// exchange sends a query over UDP and returns its reply's header and number of answers.
func exchange(t *testing.T, address net.Addr, id uint16, questions []dnsmessage.Question) (header dnsmessage.Header, answers int) {
	t.Helper()
	conn, err := net.Dial("udp", address.String())
	assert.NoError(t, err)
	defer conn.Close()
	_, err = conn.Write(message(t, id, questions))
	assert.NoError(t, err)
	buffer := make([]byte, 512)
	n, err := conn.Read(buffer)
	assert.NoError(t, err)
	var reply dnsmessage.Message
	assert.NoError(t, reply.Unpack(buffer[:n]))
	return reply.Header, len(reply.Answers)
}
