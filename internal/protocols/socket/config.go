// Package socket serves sockets the candidate is pointed at instead of ones it must not use
// as the service, such as those of the pod's sidecars. Each socket either relays the
// candidate's connections to a target unchanged, or answers its HTTP requests and drops them.
package socket

import (
	"maps"
	"slices"

	"github.com/alecthomas/errors"
	"github.com/alecthomas/kong"
)

// Config contains the command-line configuration for the candidate's sockets. Its flags
// are named with the prefix socket-.
type Config struct {
	// CandidateForward maps each address the candidate connects to onto the target it is relayed to.
	CandidateForward map[string]string `name:"socket-candidate-forward" placeholder:"LISTEN=TARGET" help:"Address the candidate connects to, and the target its connections are relayed to unchanged, such as unix:/spectre/candidate/launchdarkly.sock=unix:@launchdarkly.sock. Each address is host:port or unix:<path|@abstract>. Repeat for each socket."`
	// CandidateDiscard are the addresses that answer the candidate's HTTP requests and drop them.
	CandidateDiscard []string `name:"socket-candidate-discard" placeholder:"ADDRESS" help:"Address the candidate sends HTTP requests to instead of a service it must not reach, such as a tracing agent. Each request is answered with 200 and an empty JSON object, and dropped. host:port or unix:<path|@abstract>. Repeat for each socket."`
}

// NewConfig returns the default socket configuration, which serves no sockets.
func NewConfig() Config {
	config := Config{}
	if err := kong.ApplyDefaults(&config); err != nil {
		panic(errors.Wrap(err, "apply socket defaults"))
	}
	return config
}

// Validate checks that every forward names both addresses, and that no address is listened on twice.
func (c Config) Validate() error {
	_, emptyListen := c.CandidateForward[""]
	if emptyListen || slices.Contains(slices.Collect(maps.Values(c.CandidateForward)), "") {
		return errors.New("socket forward needs a listen address and a target address")
	}
	listened := map[string]bool{}
	for _, listen := range slices.Concat(slices.Collect(maps.Keys(c.CandidateForward)), c.CandidateDiscard) {
		if listened[listen] {
			return errors.Errorf("socket address %s is listened on more than once", listen)
		}
		listened[listen] = true
	}
	return nil
}
