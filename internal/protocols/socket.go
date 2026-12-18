package protocols

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"

	"github.com/alecthomas/errors"

	"github.com/block/spectre/internal/model"
)

// Policy is what SPECTRE does with the traffic on a socket. Each policy is
// served by the one provider whose Policies name it.
type Policy string

const (
	// Forward relays each of the candidate's connections to the socket's target unchanged.
	Forward Policy = "forward"
	// Discard answers each of the candidate's HTTP requests with 200 and an empty JSON object.
	Discard Policy = "discard"
	// Pair pairs the candidate's HTTP calls with the reference's, and sends only the
	// reference's on to the destination that the request host maps to.
	Pair Policy = "pair"
)

// fields are the socket fields the policy needs and those it accepts, besides policy
// and candidate. A policy that is not known has none.
func (p Policy) fields() (required, optional []string, known bool) {
	switch p {
	case Forward:
		return []string{"target"}, nil, true
	case Discard:
		return nil, nil, true
	case Pair:
		return []string{"reference"}, []string{"destination"}, true
	default:
		return nil, nil, false
	}
}

// Socket is one socket a service is pointed at, from a [socket.<name>] table of the config file.
type Socket struct {
	// Policy is what SPECTRE does with the socket's traffic.
	Policy Policy `json:"policy"`
	// Candidate is the address the candidate connects to: host:port or unix:<path|@abstract>.
	Candidate string `json:"candidate"`
	// Reference is the address the reference connects to, for a paired socket.
	Reference string `json:"reference,omitzero"`
	// Target is the address a forwarded socket relays to, in the same forms as Candidate.
	Target string `json:"target,omitzero"`
	// Destination maps each request host of a paired socket to its upstream URL. A host may be a glob.
	Destination map[string]string `json:"destination,omitzero"`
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

// validate checks that the socket has a candidate address, and exactly the fields its policy takes.
func (s Socket) validate() error {
	if s.Candidate == "" {
		return errors.New("needs a candidate address")
	}
	required, optional, known := s.Policy.fields()
	if !known {
		return errors.Errorf("has policy %q, which is none of %s, %s, or %s", s.Policy, Forward, Discard, Pair)
	}
	present := map[string]bool{"reference": s.Reference != "", "target": s.Target != "", "destination": len(s.Destination) > 0}
	accepted := slices.Concat(required, optional)
	for _, field := range slices.Sorted(maps.Keys(present)) {
		switch {
		case !present[field] && slices.Contains(required, field):
			return errors.Errorf("has policy %s, so it needs a %s", s.Policy, field)
		case present[field] && !slices.Contains(accepted, field):
			return errors.Errorf("has policy %s, so it takes no %s", s.Policy, field)
		}
	}
	return nil
}

// listens names the socket's listeners after the socket called name.
func (s Socket) listens(name string) []Listen {
	listens := []Listen{{Name: CandidateListener(name), Address: s.Candidate, Transport: Stream}}
	if s.Reference != "" {
		listens = append(listens, Listen{Name: ReferenceListener(name), Address: s.Reference, Transport: Stream})
	}
	return listens
}

// CandidateListener names the listener of the socket called name that the candidate connects to.
func CandidateListener(name string) string {
	return "socket/" + name + "/candidate"
}

// ReferenceListener names the listener of the paired socket called name that the reference connects to.
func ReferenceListener(name string) string {
	return "socket/" + name + "/reference"
}

// sockets is a Kong plugin that parses the [socket.<name>] tables of the config file.
type sockets struct {
	Sockets map[string]Socket `name:"socket" placeholder:"NAME" help:"Socket a service is pointed at, by name. Set each as a [socket.<name>] table in the --config file, with policy forward, discard, or pair, and the addresses the policy takes."`
}

// validate checks each socket, that a registered provider serves its policy, and that no address is listened on twice.
func (s sockets) validate(served map[Policy]model.Protocol) error {
	listened := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(s.Sockets)) {
		socket := s.Sockets[name]
		if err := socket.validate(); err != nil {
			return errors.Wrapf(err, "socket %s", name)
		}
		if _, ok := served[socket.Policy]; !ok {
			return errors.Errorf("socket %s has policy %s, which no registered protocol serves", name, socket.Policy)
		}
		for _, listen := range socket.listens(name) {
			if other, taken := listened[listen.Address]; taken {
				return errors.Errorf("sockets %s and %s both listen on %s", other, name, listen.Address)
			}
			listened[listen.Address] = name
		}
	}
	return nil
}

// served returns the sockets with one of policies, by name.
func (s sockets) served(policies []Policy) map[string]Socket {
	served := map[string]Socket{}
	for name, socket := range s.Sockets {
		if slices.Contains(policies, socket.Policy) {
			served[name] = socket
		}
	}
	return served
}
