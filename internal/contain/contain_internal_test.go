package contain

import (
	"net/netip"
	"os"
	"path/filepath"
	"testing"

	"github.com/alecthomas/assert/v2"
)

func TestNameServersReadsResolvConf(t *testing.T) {
	for _, test := range []struct {
		name     string
		contents string
		expected []netip.Addr
		err      string
	}{
		{name: "Kubernetes", contents: "search default.svc.cluster.local svc.cluster.local\nnameserver 10.100.0.10\noptions ndots:5\n",
			expected: []netip.Addr{netip.MustParseAddr("10.100.0.10")}},
		{name: "Several", contents: "# Generated\nnameserver 10.0.0.2\nnameserver fe80::1%eth0\nnameserver ::ffff:10.0.0.3\n",
			expected: []netip.Addr{netip.MustParseAddr("10.0.0.2"), netip.MustParseAddr("fe80::1"), netip.MustParseAddr("10.0.0.3")}},
		{name: "None", contents: "search example.com\n", err: "lists no name servers"},
		{name: "NotAnAddress", contents: "nameserver dns.example.com\n", err: `has name server "dns.example.com", which is not an IP address`},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "resolv.conf")
			assert.NoError(t, os.WriteFile(path, []byte(test.contents), 0o600))
			servers, err := nameServers(path)
			if test.err != "" {
				assert.EqualError(t, err, path+" "+test.err)
				return
			}
			assert.NoError(t, err)
			assert.Equal(t, test.expected, servers)
		})
	}
}
