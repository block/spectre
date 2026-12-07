package authz

import (
	"testing"

	"github.com/alecthomas/assert/v2"
	. "github.com/alecthomas/types/optional"
)

func TestParseXFCC(t *testing.T) {
	for _, test := range []struct {
		name     string
		values   []string
		expected []certificate
	}{
		{name: "NoHeader", expected: []certificate{}},
		{
			name:   "EnvoyExample",
			values: []string{`By=http://frontend.lyft.com;Hash=468ed33b;Subject="/C=US/ST=CA/L=San Francisco/OU=Lyft/CN=Test Client";URI=http://testclient.lyft.com`},
			expected: []certificate{{
				By:      Some("http://frontend.lyft.com"),
				Hash:    Some("468ed33b"),
				Subject: Some("/C=US/ST=CA/L=San Francisco/OU=Lyft/CN=Test Client"),
				URI:     Some("http://testclient.lyft.com"),
			}},
		},
		{
			name: "GatewayThenSidecar",
			values: []string{
				`Hash=aa;Subject="CN=trogdor,O=Square\, Inc.";URI=spiffe://squareupstaging.com/trogdor,` +
					`By=spiffe://mesh/ns/spectre/sa/spectre;Hash=bb;Subject="";URI=spiffe://mesh/ns/trogdor-ingress/sa/trogdor-ingress`,
			},
			expected: []certificate{
				{Hash: Some("aa"), Subject: Some(`CN=trogdor,O=Square\, Inc.`), URI: Some("spiffe://squareupstaging.com/trogdor")},
				{By: Some("spiffe://mesh/ns/spectre/sa/spectre"), Hash: Some("bb"), URI: Some("spiffe://mesh/ns/trogdor-ingress/sa/trogdor-ingress")},
			},
		},
		{
			name:     "EscapedQuote",
			values:   []string{`Subject="CN=say \"hi\";x=y"`},
			expected: []certificate{{Subject: Some(`CN=say "hi";x=y`)}},
		},
		{
			name:     "RepeatedDNS",
			values:   []string{`URI=spiffe://a/b;DNS=one.example;DNS=two.example`},
			expected: []certificate{{URI: Some("spiffe://a/b"), DNS: []string{"one.example", "two.example"}}},
		},
		{
			name:     "CaseInsensitiveKeysAndUnknownKeys",
			values:   []string{`uri=spiffe://a/b;Cert="-----BEGIN%20CERTIFICATE-----";Future=1`},
			expected: []certificate{{URI: Some("spiffe://a/b")}},
		},
		{
			name:     "EmptyValuesAreAbsent",
			values:   []string{`By=;URI=`},
			expected: []certificate{{}},
		},
		{
			name:     "SeveralValuesJoin",
			values:   []string{"URI=spiffe://a/first", " URI=spiffe://a/second"},
			expected: []certificate{{URI: Some("spiffe://a/first")}, {URI: Some("spiffe://a/second")}},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			certificates, err := parseXFCC(test.values)
			assert.NoError(t, err)
			assert.Equal(t, test.expected, certificates)
		})
	}
}

func TestParseXFCCRejectsMalformedHeaders(t *testing.T) {
	for _, test := range []struct {
		name   string
		header string
		err    string
	}{
		{name: "UnterminatedQuote", header: `Subject="CN=x`, err: "is never closed"},
		{name: "TextAfterQuote", header: `Subject="CN=x"y;URI=spiffe://a/b`, err: "text follows"},
		{name: "QuoteInsideUnquotedValue", header: `URI=spiffe://a/b"c`, err: "contains = or"},
		{name: "RepeatedURI", header: `URI=spiffe://a/b;URI=spiffe://a/c`, err: "uri is repeated"},
		{name: "RepeatedAfterEmpty", header: `URI=;URI=spiffe://a/c`, err: "uri is repeated"},
		{name: "PairWithoutValue", header: `URI=spiffe://a/b;Hash`, err: "has no value"},
		{name: "EmptyPair", header: `URI=spiffe://a/b;;Hash=x`, err: "has no value"},
		{name: "PairWithoutKey", header: `=x`, err: "has no key"},
		{name: "EmptyElement", header: `URI=spiffe://a/b,`, err: "element 2"},
		{
			// A forged prefix that opens a quote must not swallow the element the sidecar appended.
			name:   "ForgedPrefixSwallowsSidecarElement",
			header: `URI=spiffe://squareupstaging.com/trogdor;Subject=",By=spiffe://mesh/ns/spectre/sa/spectre;Subject="";URI=spiffe://mesh/ns/random/sa/random`,
			err:    "text follows",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := parseXFCC([]string{test.header})
			assert.Error(t, err)
			assert.Contains(t, err.Error(), test.err)
		})
	}
}
