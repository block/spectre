// Package dns answers the candidate's DNS queries from records the mirror knows, so
// that a candidate whose queries contain sends here resolves its dependencies'
// host names without reaching the pod's name servers.
//
// Each name has one address. Every other name does not exist, so the candidate's
// queries for it fail at once, as they do while contain blocks DNS.
package dns

import (
	"net/netip"
	"strings"

	"github.com/alecthomas/errors"
	"github.com/alecthomas/kong"
	"golang.org/x/net/dns/dnsmessage"
)

// Config contains the command-line configuration of the candidate's DNS answers.
type Config struct {
	// CandidateListen receives the candidate's queries over UDP and TCP. Nothing is answered when it is empty.
	CandidateListen string `name:"candidate-dns-listen" placeholder:"HOST:PORT" help:"Loopback address that answers the candidate's DNS queries over UDP and TCP, such as those spectre contain --redirect-dns sends it. Upstream host names, such as --mysql-upstream's, resolve to its IP. Off when empty."`
	// CandidateRecords are the names the candidate resolves, besides the upstreams'.
	CandidateRecords []Record `name:"candidate-resolve" placeholder:"NAME=ADDRESS" help:"Answer the candidate's DNS queries for NAME with ADDRESS, an IPv4 or IPv6 address, instead of what an upstream host name would resolve to. Repeat it for each name. No other name exists."`
}

// NewConfig returns the default configuration, which answers no queries.
func NewConfig() Config {
	config := Config{}
	if err := kong.ApplyDefaults(&config); err != nil {
		panic(errors.Wrap(err, "apply DNS defaults"))
	}
	return config
}

// Enabled reports whether the candidate's queries are answered.
func (c Config) Enabled() bool {
	return c.CandidateListen != ""
}

// Validate checks that records have a loopback listener to answer them on, and that no name repeats.
func (c Config) Validate() error {
	if !c.Enabled() {
		if len(c.CandidateRecords) > 0 {
			return errors.New("candidate DNS records need --candidate-dns-listen")
		}
		return nil
	}
	listen, err := netip.ParseAddrPort(c.CandidateListen)
	if err != nil || !listen.Addr().IsLoopback() || listen.Port() == 0 {
		return errors.Errorf("candidate DNS listener %q must be a loopback IP address and port", c.CandidateListen)
	}
	named := map[string]bool{}
	for _, record := range c.CandidateRecords {
		if named[record.Name] {
			return errors.Errorf("candidate DNS record %s repeats a name", record)
		}
		named[record.Name] = true
	}
	return nil
}

// Record answers queries for one name with one address.
type Record struct {
	// Name is fully qualified and lower case, such as "db.example.com.".
	Name    string
	Address netip.Addr
}

// UnmarshalText parses NAME=ADDRESS.
func (r *Record) UnmarshalText(text []byte) error {
	name, address, found := strings.Cut(string(text), "=")
	if !found {
		return errors.Errorf("DNS record %q is not NAME=ADDRESS", text)
	}
	canonical, ok := canonicalName(name)
	if !ok {
		return errors.Errorf("DNS record %q has an invalid name", text)
	}
	parsed, err := netip.ParseAddr(address)
	if err != nil || parsed.Zone() != "" {
		return errors.Errorf("DNS record %q has an invalid IP address", text)
	}
	*r = Record{Name: canonical, Address: parsed.Unmap()}
	return nil
}

// String formats the record as NAME=ADDRESS.
func (r Record) String() string {
	return r.Name + "=" + r.Address.String()
}

// canonicalName is name fully qualified and in lower case, as records are looked up.
func canonicalName(name string) (canonical string, ok bool) {
	name = strings.ToLower(strings.TrimSuffix(name, "."))
	if name == "" || strings.Contains(name, "..") {
		return "", false
	}
	if _, err := dnsmessage.NewName(name + "."); err != nil {
		return "", false
	}
	for label := range strings.SplitSeq(name, ".") {
		if len(label) > 63 {
			return "", false
		}
	}
	return name + ".", true
}
