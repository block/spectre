package authz

import (
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"
	. "github.com/alecthomas/types/optional"
)

func TestParseSPIFFE(t *testing.T) {
	for _, test := range []struct {
		name     string
		uri      string
		expected spiffeID
		valid    bool
	}{
		{
			name:     "Istio",
			uri:      "spiffe://cluster.local/ns/trogdor-ingress/sa/trogdor-ingress",
			expected: spiffeID{TrustDomain: "cluster.local", Path: "/ns/trogdor-ingress/sa/trogdor-ingress", Namespace: Some("trogdor-ingress"), ServiceAccount: Some("trogdor-ingress")},
			valid:    true,
		},
		{name: "OtherPath", uri: "spiffe://squareupstaging.com/trogdor", expected: spiffeID{TrustDomain: "squareupstaging.com", Path: "/trogdor"}, valid: true},
		{name: "LongerThanIstio", uri: "spiffe://a/ns/x/sa/y/z", expected: spiffeID{TrustDomain: "a", Path: "/ns/x/sa/y/z"}, valid: true},
		{name: "TrustDomainOnly", uri: "spiffe://example.org", expected: spiffeID{TrustDomain: "example.org"}, valid: true},
		{name: "OtherScheme", uri: "https://example.org/a"},
		{name: "UppercaseScheme", uri: "SPIFFE://example.org/a"},
		{name: "UppercaseTrustDomain", uri: "spiffe://Example.org/a"},
		{name: "NoTrustDomain", uri: "spiffe:///a"},
		{name: "Port", uri: "spiffe://example.org:443/a"},
		{name: "UserInfo", uri: "spiffe://user@example.org/a"},
		{name: "TrailingSlash", uri: "spiffe://example.org/a/"},
		{name: "EmptySegment", uri: "spiffe://example.org/a//b"},
		{name: "DotSegment", uri: "spiffe://example.org/a/../b"},
		{name: "Query", uri: "spiffe://example.org/a?b=c"},
		{name: "PercentEncoded", uri: "spiffe://example.org/a%2Fb"},
		{name: "TooLong", uri: "spiffe://example.org/" + strings.Repeat("a", spiffeMaxLength)},
	} {
		t.Run(test.name, func(t *testing.T) {
			id, valid := parseSPIFFE(test.uri)
			assert.Equal(t, test.valid, valid)
			assert.Equal(t, test.expected, id)
		})
	}
}
