package dns_test

import (
	"net/netip"
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/block/spectre/internal/dns"
)

func TestRecordParses(t *testing.T) {
	for _, test := range []struct {
		name     string
		text     string
		expected dns.Record
		err      string
	}{
		{name: "IPv4", text: "DB.Example.com=127.0.0.10", expected: dns.Record{Name: "db.example.com.", Address: netip.MustParseAddr("127.0.0.10")}},
		{name: "FullyQualified", text: "db.example.com.=::1", expected: dns.Record{Name: "db.example.com.", Address: netip.MustParseAddr("::1")}},
		{name: "MappedIPv4", text: "db=::ffff:127.0.0.10", expected: dns.Record{Name: "db.", Address: netip.MustParseAddr("127.0.0.10")}},
		{name: "NoAddress", text: "db.example.com", err: `DNS record "db.example.com" is not NAME=ADDRESS`},
		{name: "EmptyName", text: "=127.0.0.10", err: `DNS record "=127.0.0.10" has an invalid name`},
		{name: "EmptyLabel", text: "db..example.com=127.0.0.10", err: `DNS record "db..example.com=127.0.0.10" has an invalid name`},
		{name: "InvalidAddress", text: "db=localhost", err: `DNS record "db=localhost" has an invalid IP address`},
	} {
		t.Run(test.name, func(t *testing.T) {
			var record dns.Record
			err := record.UnmarshalText([]byte(test.text))
			if test.err != "" {
				assert.EqualError(t, err, test.err)
				return
			}
			assert.NoError(t, err)
			assert.Equal(t, test.expected, record)
		})
	}
}

func TestConfigValidates(t *testing.T) {
	record := dns.Record{Name: "db.example.com.", Address: netip.MustParseAddr("127.0.0.10")}
	for _, test := range []struct {
		name   string
		config dns.Config
		err    string
	}{
		{name: "Off", config: dns.NewConfig()},
		{name: "Loopback", config: dns.Config{CandidateListen: "127.0.0.1:50053", CandidateRecords: []dns.Record{record}}},
		{name: "IPv6Loopback", config: dns.Config{CandidateListen: "[::1]:50053"}},
		{name: "RecordsWithoutListener", config: dns.Config{CandidateRecords: []dns.Record{record}},
			err: "candidate DNS records need --candidate-dns-listen"},
		{name: "NotLoopback", config: dns.Config{CandidateListen: "0.0.0.0:50053"},
			err: `candidate DNS listener "0.0.0.0:50053" must be a loopback IP address and port`},
		{name: "UnixSocket", config: dns.Config{CandidateListen: "unix:@dns.sock"},
			err: `candidate DNS listener "unix:@dns.sock" must be a loopback IP address and port`},
		{name: "RepeatedName", config: dns.Config{CandidateListen: "127.0.0.1:50053", CandidateRecords: []dns.Record{record, record}},
			err: "candidate DNS record db.example.com.=127.0.0.10 repeats a name"},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := test.config.Validate()
			if test.err != "" {
				assert.EqualError(t, err, test.err)
				return
			}
			assert.NoError(t, err)
		})
	}
}
