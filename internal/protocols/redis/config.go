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
	"net/url"
	"os"
	"strings"

	"github.com/alecthomas/errors"
	"github.com/alecthomas/kong"
	. "github.com/alecthomas/types/optional"
)

// Config contains the command-line configuration for the Redis proxy. Its flags are named
// with the prefix redis-. Redis is proxied when a socket pairs it.
type Config struct {
	UpstreamCA string `name:"redis-upstream-ca" placeholder:"FILE" help:"PEM certificate authorities that the Redis servers of rediss:// targets are verified against, instead of the system's."`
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

// Validate checks the size limit.
func (c Config) Validate() error {
	if c.SavedRepliesBytes <= 0 {
		return errors.New("Redis saved replies size must be positive")
	}
	return nil
}

// upstream reads a socket's target: redis://host[:port] or host:port, or a unix socket, in plaintext,
// or rediss://host[:port] with TLS. The port defaults to Redis's.
func (c Config) upstream(target string) (upstream, error) {
	scheme, _, isURL := strings.Cut(target, "://")
	if !isURL {
		return upstream{address: target}, nil
	}
	if scheme != "redis" && scheme != "rediss" {
		return upstream{}, errors.Errorf("Redis target scheme %q must be redis or rediss", scheme)
	}
	// The parse error would quote the URL, which may hold a password.
	parsed, err := url.Parse(target)
	if err != nil {
		return upstream{}, errors.New("Redis target is not a valid URL")
	}
	address, err := urlAddress(parsed)
	if err != nil || scheme == "redis" {
		return upstream{address: address}, err
	}
	config, err := c.upstreamTLS(address)
	return upstream{address: address, tls: Some(config)}, err
}

// urlAddress is the host:port of a Redis URL. The reference sends its own credentials and
// selects its own database, so the URL may hold neither.
func urlAddress(parsed *url.URL) (string, error) {
	onlyAddress := url.URL{Scheme: parsed.Scheme, Host: parsed.Host}
	if strings.TrimSuffix(parsed.String(), "/") != onlyAddress.String() {
		return "", errors.New("Redis target URL must be only a host and port, without credentials or a database")
	}
	port := parsed.Port()
	if port == "" {
		port = defaultPort
	}
	return net.JoinHostPort(parsed.Hostname(), port), nil
}

// upstreamTLS is the TLS configuration that verifies the server at address for its host name.
func (c Config) upstreamTLS(address string) (*tls.Config, error) {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	config := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host}
	if c.UpstreamCA == "" {
		return config, nil
	}
	authorities, err := os.ReadFile(c.UpstreamCA)
	if err != nil {
		return nil, errors.Wrap(err, "read the Redis certificate authorities")
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(authorities) {
		return nil, errors.Errorf("%s has no PEM certificates", c.UpstreamCA)
	}
	config.RootCAs = roots
	return config, nil
}

// defaultPort is the port Redis URLs mean when they name none.
const defaultPort = "6379"
