// Package socket serves sockets the candidate is pointed at instead of ones it must not use
// as the service, such as those of the pod's sidecars. Each socket either relays the
// candidate's connections to a target unchanged, or answers its HTTP requests and drops them.
package socket

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"

	"github.com/alecthomas/errors"
	"github.com/alecthomas/kong"
)

// Config contains the configuration of the candidate's sockets, which the config file sets.
type Config struct {
	// Sockets are the candidate's sockets by name.
	Sockets map[string]Socket `name:"socket" placeholder:"NAME" help:"Socket the candidate is pointed at instead of one it must not use as the service. Set each as a [socket.<name>] table in the --config file, with listen, policy, and target for the forward policy."`
}

// NewConfig returns the default socket configuration, which serves no sockets.
func NewConfig() Config {
	config := Config{}
	if err := kong.ApplyDefaults(&config); err != nil {
		panic(errors.Wrap(err, "apply socket defaults"))
	}
	return config
}

// Validate checks each socket, and that no address is listened on twice.
func (c Config) Validate() error {
	listened := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(c.Sockets)) {
		socket := c.Sockets[name]
		if err := socket.validate(); err != nil {
			return errors.Wrapf(err, "socket %s", name)
		}
		if other, taken := listened[socket.Listen]; taken {
			return errors.Errorf("sockets %s and %s both listen on %s", other, name, socket.Listen)
		}
		listened[socket.Listen] = name
	}
	return nil
}

// Policy is what a socket does with the candidate's traffic.
type Policy string

const (
	// Forward relays each connection to the socket's target unchanged.
	Forward Policy = "forward"
	// Discard answers every HTTP request with 200 and an empty JSON object, and drops it.
	Discard Policy = "discard"
)

// Socket is one socket the candidate is pointed at.
type Socket struct {
	// Listen is the address the candidate connects to: host:port or unix:<path|@abstract>.
	Listen string `json:"listen"`
	// Policy is what the socket does with the candidate's traffic.
	Policy Policy `json:"policy"`
	// Target is the address a forwarded socket relays to, in the same forms as Listen.
	Target string `json:"target,omitzero"`
}

// UnmarshalJSON decodes a socket's table, rejecting keys it does not know.
func (s *Socket) UnmarshalJSON(data []byte) error {
	type fields Socket
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var decoded fields
	if err := decoder.Decode(&decoded); err != nil {
		return errors.Wrap(err, "decode socket")
	}
	*s = Socket(decoded)
	return nil
}

// validate checks that the socket listens, and has a target exactly when it forwards.
func (s Socket) validate() error {
	if s.Listen == "" {
		return errors.New("needs a listen address")
	}
	switch s.Policy {
	case Forward:
		if s.Target == "" {
			return errors.New("forwards, so it needs a target")
		}
	case Discard:
		if s.Target != "" {
			return errors.New("discards, so it takes no target")
		}
	default:
		return errors.Errorf("has policy %q, which is neither %s nor %s", s.Policy, Forward, Discard)
	}
	return nil
}
