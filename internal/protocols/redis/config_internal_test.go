package redis

import (
	"crypto/tls"
	"testing"

	"github.com/alecthomas/assert/v2"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/protocols"
)

func TestTargetsSayWhetherTheProxyConnectsWithTLS(t *testing.T) {
	for name, test := range map[string]struct {
		target   string
		expected upstream
	}{
		"HostPort":      {target: "cache.example:6380", expected: upstream{address: "cache.example:6380"}},
		"UnixSocket":    {target: "unix:/run/redis.sock", expected: upstream{address: "unix:/run/redis.sock"}},
		"Plain":         {target: "redis://cache.example:6380", expected: upstream{address: "cache.example:6380"}},
		"DefaultPort":   {target: "redis://cache.example", expected: upstream{address: "cache.example:6379"}},
		"IPv6":          {target: "redis://[::1]", expected: upstream{address: "[::1]:6379"}},
		"TrailingSlash": {target: "redis://cache.example:6380/", expected: upstream{address: "cache.example:6380"}},
		"TLS": {target: "rediss://cache.example", expected: upstream{
			address: "cache.example:6379", tls: Some(&tls.Config{MinVersion: tls.VersionTLS12, ServerName: "cache.example"}),
		}},
	} {
		t.Run(name, func(t *testing.T) {
			read, err := NewConfig().upstream(test.target)
			assert.NoError(t, err)
			assert.Equal(t, test.expected, read)
		})
	}
}

func TestTargetsMayHoldNoCredentialsOrDatabase(t *testing.T) {
	for name, test := range map[string]struct {
		target string
		err    string
	}{
		"Credentials": {target: "rediss://user:secret@cache.example:6380", err: "Redis target URL must be only a host and port, without credentials or a database"},
		"Database":    {target: "redis://cache.example:6379/2", err: "Redis target URL must be only a host and port, without credentials or a database"},
		"Query":       {target: "rediss://cache.example?ssl_cert_reqs=none", err: "Redis target URL must be only a host and port, without credentials or a database"},
		"Scheme":      {target: "http://cache.example", err: `Redis target scheme "http" must be redis or rediss`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := NewConfig().upstream(test.target)
			assert.EqualError(t, err, test.err)
		})
	}
}

func TestSocketsMustListenLocally(t *testing.T) {
	_, err := upstreams(NewConfig(), map[string]protocols.Socket{"cache": {
		Reference: "127.0.0.1:50072", Candidate: "0.0.0.0:50073", Target: protocols.Target{Address: "cache.example:6379"},
	}})
	assert.EqualError(t, err, "Redis socket cache must listen on a loopback IP address or a unix socket")
}
