// Package http serves HTTP ingress and egress points for the protocol engine.
// Both share one handler that forwards, records, replays, and reports as the engine decides.
package http

import (
	"time"

	"github.com/alecthomas/errors"
	"github.com/alecthomas/kong"

	"github.com/block/spectre/internal/descriptors"
	"github.com/block/spectre/internal/protocols"
)

// Config contains the command-line configuration of the HTTP proxies. The ingress and sockets
// are tables of the config file, and the limits the flags leave out are the proxies' defaults.
type Config struct {
	// Reflection loads and compares both backends' descriptors via gRPC reflection.
	Reflection bool `name:"reflection" negatable:"" default:"true" help:"Load backend descriptors with gRPC reflection and require them to match; disable to compare using only the static descriptors. Ingress is ready only once both backends accept."`
	// CandidateStartupTimeout bounds how long the candidate has to accept a first connection.
	CandidateStartupTimeout time.Duration `default:"5m" help:"Maximum time for the candidate to accept a first connection before it is quarantined. Ingress sends it nothing until then."`
	// Descriptors supplies protobuf descriptors to both proxies.
	Descriptors descriptors.Config `embed:""`
}

// NewConfig returns the default HTTP configuration.
func NewConfig() Config {
	config := Config{}
	if err := kong.ApplyDefaults(&config); err != nil {
		panic(errors.Wrap(err, "apply HTTP defaults"))
	}
	return config
}

// Validate checks the timeout that only the HTTP flags set. The proxies check their own limits.
func (c Config) Validate() error {
	if c.CandidateStartupTimeout <= 0 {
		return errors.New("candidate startup timeout must be positive")
	}
	return nil
}

// ingressConfig builds the configuration of the ingress proxy of an [ingress.<name>] table.
func (c Config) ingressConfig(ingress protocols.Ingress) IngressConfig {
	config := NewIngressConfig()
	config.Listen = ingress.Listen
	config.Reference = ingress.Reference
	config.Candidate = ingress.Candidate
	config.Reflection = c.Reflection
	config.CandidateStartupTimeout = c.CandidateStartupTimeout
	config.Descriptors = c.Descriptors
	return config
}

// egressConfig builds the configuration of the egress proxy on the paired socket.
func (c Config) egressConfig(socket protocols.Socket) EgressConfig {
	config := NewEgressConfig()
	config.ReferenceListen = socket.Reference
	config.CandidateListen = socket.Candidate
	config.Destinations = socket.Target.Hosts
	if address := socket.Target.Address; address != "" {
		config.Destinations = map[string]string{"*": address}
	}
	config.Descriptors = c.Descriptors
	return config
}
