package http

import (
	"github.com/alecthomas/errors"
	"github.com/alecthomas/kong"
)

// EgressConfig contains the command-line configuration for an egress proxy.
type EgressConfig struct {
	// ReferenceListen receives reference traffic, which is always forwarded.
	ReferenceListen string `default:"127.0.0.1:50060" help:"Reference listener address: host:port, or unix:<path|@abstract> for a unix socket."`
	// CandidateListen receives candidate traffic. It must stay local: a loopback
	// IP or a unix socket.
	CandidateListen string `default:"127.0.0.1:50061" help:"Candidate listener address on a loopback IP or unix socket: host:port, or unix:<path|@abstract>."`
	// Destinations maps each request host to its upstream URL, using the backend
	// URL forms that ingress accepts.
	Destinations map[string]string `name:"destination" placeholder:"HOST=URL" help:"Upstream URL for requests to HOST: http, https, h2c, http+unix:<socket>, or h2c+unix:<socket>. HOST may be a glob, such as *.example. Repeat for each dependency."`
	// ServerConfig holds the configuration shared with ingress.
	ServerConfig `embed:""`
}

// NewEgressConfig returns the default egress configuration.
func NewEgressConfig() EgressConfig {
	config := EgressConfig{}
	if err := kong.ApplyDefaults(&config); err != nil {
		panic(errors.Wrap(err, "apply egress defaults"))
	}
	return config
}

// Validate checks that the egress has usable resource limits.
func (c EgressConfig) Validate() error {
	return errors.WithStack(c.ServerConfig.Validate())
}
