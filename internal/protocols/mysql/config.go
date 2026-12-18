// Package mysql proxies the MySQL connections of a mirror.
//
// Reference commands reach the database. Candidate commands never do: a normaliser replays
// a paired reference reply, and a command it cannot pair quarantines the candidate.
package mysql

import (
	"github.com/alecthomas/errors"
	"github.com/alecthomas/kong"

	"github.com/block/spectre/internal/netaddr"
)

// Config contains the command-line configuration for the MySQL proxy. Its flags
// are named with the prefix mysql-. MySQL is proxied when a socket pairs it.
type Config struct {
	// UpstreamCA turns on TLS to the database, and verifies its certificate chain against these authorities.
	UpstreamCA string `name:"mysql-upstream-ca" placeholder:"FILE" help:"PEM certificate authorities of the MySQL server. Setting it connects with TLS and verifies the certificate chain, not the host name."`
	// UpstreamUser and UpstreamPasswordFile are the proxy's credentials.
	UpstreamUser         string `name:"mysql-upstream-user" placeholder:"USER" help:"User the proxy connects to the MySQL server as, with the password in --mysql-upstream-password-file."`
	UpstreamPasswordFile string `name:"mysql-upstream-password-file" placeholder:"FILE" help:"File holding the password of --mysql-upstream-user. It is read for every connection, so it can be rotated."`
	// SavedRepliesBytes bounds the reference replies kept for candidate claims.
	SavedRepliesBytes int `name:"mysql-saved-replies-bytes" default:"33554432" help:"Maximum bytes of reference replies saved for candidate MySQL statements. Beyond it the candidate is quarantined."`
}

// NewConfig returns the default MySQL proxy configuration, which proxies nothing.
func NewConfig() Config {
	config := Config{}
	if err := kong.ApplyDefaults(&config); err != nil {
		panic(errors.Wrap(err, "apply MySQL defaults"))
	}
	return config
}

// Validate checks the size limit. The proxy checks the rest once a socket pairs MySQL.
func (c Config) Validate() error {
	if c.SavedRepliesBytes <= 0 {
		return errors.New("MySQL saved replies size must be positive")
	}
	return nil
}

// validateListens checks that the proxy has database credentials, and that the socket listens only
// locally, because its listeners accept any credentials and connect with the proxy's own.
func (c Config) validateListens(reference, candidate string) error {
	if c.UpstreamUser == "" || c.UpstreamPasswordFile == "" {
		return errors.New("MySQL proxy needs an upstream user and upstream password file")
	}
	if !isLocal(reference) || !isLocal(candidate) {
		return errors.New("MySQL socket must listen on a loopback IP address or a unix socket")
	}
	return nil
}

// isLocal reports whether listen accepts only connections from this host.
func isLocal(listen string) bool {
	address := netaddr.ParseListen(listen)
	return address.IsUnix() || address.IsLoopback()
}
