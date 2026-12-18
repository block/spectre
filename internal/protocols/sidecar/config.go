// Package sidecar keeps a candidate off the sidecars it shares with the reference, such as a
// feature flag relay or a tracing agent, which it would otherwise reach through their sockets.
// The candidate is pointed at the proxy's sockets instead. Each one either relays its
// connections to the real sidecar unchanged, or answers its HTTP requests and drops them.
package sidecar

import (
	"maps"
	"slices"

	"github.com/alecthomas/errors"
	"github.com/alecthomas/kong"
)

// Config contains the command-line configuration for the candidate's sidecars. Its flags
// are named with the prefix sidecar-.
type Config struct {
	// CandidateForward maps each address the candidate reaches a sidecar through to the sidecar's own address.
	CandidateForward map[string]string `name:"sidecar-candidate-forward" placeholder:"LISTEN=SIDECAR" help:"Address the candidate reaches a sidecar through, and the sidecar's address, such as unix:/spectre/candidate/launchdarkly.sock=unix:@launchdarkly.sock. Connections are relayed unchanged. Each address is host:port or unix:<path|@abstract>. Repeat for each sidecar."`
	// CandidateDiscard are the addresses that answer the candidate's HTTP requests to a sidecar it must not reach.
	CandidateDiscard []string `name:"sidecar-candidate-discard" placeholder:"ADDRESS" help:"Address the candidate sends HTTP requests to instead of a sidecar it must not reach, such as a tracing agent. Each request is answered with 200 and an empty JSON object, and dropped. host:port or unix:<path|@abstract>. Repeat for each sidecar."`
}

// NewConfig returns the default sidecar configuration, which serves no sidecars.
func NewConfig() Config {
	config := Config{}
	if err := kong.ApplyDefaults(&config); err != nil {
		panic(errors.Wrap(err, "apply sidecar defaults"))
	}
	return config
}

// Validate checks that every forward names both addresses, and that no address is listened on twice.
func (c Config) Validate() error {
	_, emptyListen := c.CandidateForward[""]
	if emptyListen || slices.Contains(slices.Collect(maps.Values(c.CandidateForward)), "") {
		return errors.New("sidecar forward needs a listen address and a sidecar address")
	}
	listened := map[string]bool{}
	for _, listen := range slices.Concat(slices.Collect(maps.Keys(c.CandidateForward)), c.CandidateDiscard) {
		if listened[listen] {
			return errors.Errorf("sidecar address %s is listened on more than once", listen)
		}
		listened[listen] = true
	}
	return nil
}
