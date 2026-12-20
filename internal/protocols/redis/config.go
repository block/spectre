// Package redis proxies the Redis connections of a mirror.
//
// Reference commands reach Redis, with the envelope that carries their request ID removed.
// Candidate commands never do: the proxy answers connection commands itself, and replays the
// reply of the paired reference command to the rest. A command it cannot pair quarantines the candidate.
package redis

import (
	"crypto/tls"
	"crypto/x509"
	"net"
	"os"

	"github.com/alecthomas/errors"
	"github.com/alecthomas/kong"
	. "github.com/alecthomas/types/optional"
)

// Config contains the command-line configuration for the Redis proxy. Its flags are named
// with the prefix redis-. Redis is proxied when a socket pairs it.
type Config struct {
	UpstreamTLS bool   `name:"redis-upstream-tls" help:"Connect to the Redis server with TLS, and verify its certificate for the target's host name."`
	UpstreamCA  string `name:"redis-upstream-ca" placeholder:"FILE" help:"PEM certificate authorities that --redis-upstream-tls verifies the Redis server against, instead of the system's."`
	// SavedRepliesBytes bounds the reference replies kept for candidate claims.
	SavedRepliesBytes int `name:"redis-saved-replies-bytes" default:"33554432" help:"Maximum bytes of reference replies saved for candidate Redis commands. Beyond it the candidate is quarantined."`
}

// NewConfig returns the default Redis proxy configuration, which proxies nothing.
func NewConfig() Config {
	config := Config{}
	if err := kong.ApplyDefaults(&config); err != nil {
		panic(errors.Wrap(err, "apply Redis defaults"))
	}
	return config
}

// Validate checks the size limit, and that authorities come with TLS.
func (c Config) Validate() error {
	if c.SavedRepliesBytes <= 0 {
		return errors.New("Redis saved replies size must be positive")
	}
	if c.UpstreamCA != "" && !c.UpstreamTLS {
		return errors.New("--redis-upstream-ca needs --redis-upstream-tls")
	}
	return nil
}

// upstreamTLS returns the TLS configuration for a target, if the proxy connects with TLS.
func (c Config) upstreamTLS(target string) (Option[*tls.Config], error) {
	if !c.UpstreamTLS {
		return None[*tls.Config](), nil
	}
	host, _, err := net.SplitHostPort(target)
	if err != nil {
		return None[*tls.Config](), errors.Wrap(err, "Redis TLS needs a host:port target")
	}
	config := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host}
	if c.UpstreamCA == "" {
		return Some(config), nil
	}
	authorities, err := os.ReadFile(c.UpstreamCA)
	if err != nil {
		return None[*tls.Config](), errors.Wrap(err, "read the Redis certificate authorities")
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(authorities) {
		return None[*tls.Config](), errors.Errorf("%s has no PEM certificates", c.UpstreamCA)
	}
	config.RootCAs = roots
	return Some(config), nil
}
