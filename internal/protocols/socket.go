package protocols

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"

	"github.com/alecthomas/errors"

	"github.com/block/spectre/internal/model"
)

// Policy is what SPECTRE does with the traffic on a socket.
type Policy string

const (
	// Forward relays the candidate's traffic to the socket's target, as much of it as the
	// socket's protocol allows. Only LaunchDarkly forwards, and nothing is compared.
	Forward Policy = "forward"
	// Discard answers each of the candidate's HTTP requests with 200 and an empty JSON object.
	Discard Policy = "discard"
	// Pair compares the candidate's traffic with the reference's, as the socket's protocol does.
	// Only the reference's traffic leaves the proxy.
	Pair Policy = "pair"
)

// LaunchDarkly is the only protocol that serves forwarded sockets, as it drops the candidate's
// analytics events and forwards only flag reads.
const LaunchDarkly model.Protocol = "launchdarkly"

// Field is a key of a socket's table besides policy, protocol, and candidate.
type Field string

const (
	// Reference is the address the reference connects to.
	Reference Field = "reference"
	// TargetField is where the socket's traffic goes on to.
	TargetField Field = "target"
)

// SocketPolicy is a policy of the sockets a provider serves: the fields they need and those
// they take, and how their listeners receive traffic.
type SocketPolicy struct {
	Policy   Policy
	Required []Field
	Optional []Field
	// TargetHosts lets a socket's target be a table of upstreams by request host.
	TargetHosts bool
	Transport   Transport
}

// Target is where a socket's traffic goes on to: one address, or a table of upstream URLs by
// request host. A host may be a glob.
type Target struct {
	Address string
	Hosts   map[string]string
}

// UnmarshalJSON decodes a target from an address string or a table of hosts.
func (t *Target) UnmarshalJSON(data []byte) error {
	var address string
	if err := json.Unmarshal(data, &address); err == nil {
		*t = Target{Address: address}
		return nil
	}
	var hosts map[string]string
	if err := json.Unmarshal(data, &hosts); err != nil {
		return errors.New("target must be an address or a table of hosts")
	}
	*t = Target{Hosts: hosts}
	return nil
}

// IsZero reports whether the target is unset.
func (t Target) IsZero() bool {
	return t.Address == "" && len(t.Hosts) == 0
}

// Socket is one socket a service is pointed at, from a [socket.<name>] table of the config file.
type Socket struct {
	// Policy is what SPECTRE does with the socket's traffic.
	Policy Policy `json:"policy"`
	// Protocol compares the traffic of a paired socket.
	Protocol model.Protocol `json:"protocol,omitzero"`
	// Candidate is the address the candidate connects to: host:port or unix:<path|@abstract>.
	Candidate string `json:"candidate"`
	// Reference is the address the reference connects to, for a paired socket.
	Reference string `json:"reference,omitzero"`
	// Target is where the socket's traffic goes on to.
	Target Target `json:"target,omitzero"`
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

// key is the socket policy that serves the socket: the protocol of a paired or forwarded socket serves it.
func (s Socket) key() (socketKey, error) {
	switch s.Policy {
	case Pair, Forward:
		if s.Protocol == "" {
			return socketKey{}, errors.Errorf("has policy %s, so it needs a protocol", s.Policy)
		}
	case Discard:
		if s.Protocol != "" {
			return socketKey{}, errors.Errorf("has policy %s, so it takes no protocol", s.Policy)
		}
	default:
		return socketKey{}, errors.Errorf("has policy %q, which is none of %s, %s, or %s", s.Policy, Forward, Discard, Pair)
	}
	return socketKey{policy: s.Policy, protocol: s.Protocol}, nil
}

// check checks that the socket has the fields that policy needs, and no others.
func (s Socket) check(policy SocketPolicy) error {
	if len(s.Target.Hosts) > 0 && !policy.TargetHosts {
		return errors.New("so it takes a target address, not a table of hosts")
	}
	present := map[Field]bool{Reference: s.Reference != "", TargetField: !s.Target.IsZero()}
	accepted := slices.Concat(policy.Required, policy.Optional)
	for _, field := range slices.Sorted(maps.Keys(present)) {
		switch {
		case !present[field] && slices.Contains(policy.Required, field):
			return errors.Errorf("so it needs a %s", field)
		case present[field] && !slices.Contains(accepted, field):
			return errors.Errorf("so it takes no %s", field)
		}
	}
	return nil
}

// listens names the socket's listeners after the socket called name.
func (s Socket) listens(name string, transport Transport) []Listen {
	listens := []Listen{{Name: CandidateListener(name), Address: s.Candidate, Transport: transport}}
	if s.Reference != "" {
		listens = append(listens, Listen{Name: ReferenceListener(name), Address: s.Reference, Transport: transport})
	}
	return listens
}

// CandidateListener names the listener of the socket called name that the candidate connects to.
func CandidateListener(name string) string {
	return "socket/" + name + "/candidate"
}

// ReferenceListener names the listener of the socket called name that the reference connects to.
func ReferenceListener(name string) string {
	return "socket/" + name + "/reference"
}

// NamedSocket is a socket with the name its listeners are named after.
type NamedSocket struct {
	Name   string
	Socket Socket
}

// socketKey identifies a socket policy that one provider serves. The key of a paired or
// forwarded socket has its protocol, and only that protocol's provider serves it.
type socketKey struct {
	policy   Policy
	protocol model.Protocol
}

// servedPolicy is a socket policy with the provider that serves it.
type servedPolicy struct {
	provider model.Protocol
	policy   SocketPolicy
}

// sockets is a Kong plugin that parses the [socket.<name>] tables of the config file.
type sockets struct {
	Sockets map[string]Socket `name:"socket" placeholder:"NAME" help:"Socket a service is pointed at, by name. Set each as a [socket.<name>] table in the --config file, with policy forward, discard, or pair, and the fields the policy takes."`
}

// validate checks each socket against the policy that serves it, and that no address is listened on twice.
func (s sockets) validate(served map[socketKey]servedPolicy) error {
	listened := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(s.Sockets)) {
		socket := s.Sockets[name]
		policy, err := s.policy(socket, served)
		if err != nil {
			return errors.Wrapf(err, "socket %s", name)
		}
		for _, listen := range socket.listens(name, policy.policy.Transport) {
			if other, taken := listened[listen.Address]; taken {
				return errors.Errorf("sockets %s and %s both listen on %s", other, name, listen.Address)
			}
			listened[listen.Address] = name
		}
	}
	return nil
}

// policy returns the served policy of socket, once the socket has what it needs and takes.
func (s sockets) policy(socket Socket, served map[socketKey]servedPolicy) (servedPolicy, error) {
	if socket.Candidate == "" {
		return servedPolicy{}, errors.New("needs a candidate address")
	}
	key, err := socket.key()
	if err != nil {
		return servedPolicy{}, err
	}
	policy, ok := served[key]
	if !ok {
		return servedPolicy{}, errors.Errorf("has policy %s, which no registered protocol serves", socketPolicyName(key))
	}
	if err := socket.check(policy.policy); err != nil {
		return servedPolicy{}, errors.Errorf("has policy %s, %s", socketPolicyName(key), err)
	}
	return policy, nil
}

// served returns provider's sockets by name.
func (s sockets) served(provider model.Protocol, served map[socketKey]servedPolicy) map[string]Socket {
	sockets := map[string]Socket{}
	for name, socket := range s.Sockets {
		if _, ok := socket.servedBy(provider, served); ok {
			sockets[name] = socket
		}
	}
	return sockets
}

// listens names the listeners of provider's sockets, in socket name order.
func (s sockets) listens(provider model.Protocol, served map[socketKey]servedPolicy) []Listen {
	listens := []Listen{}
	for _, name := range slices.Sorted(maps.Keys(s.Sockets)) {
		socket := s.Sockets[name]
		if policy, ok := socket.servedBy(provider, served); ok {
			listens = append(listens, socket.listens(name, policy.Transport)...)
		}
	}
	return listens
}

// servedBy returns the policy of the socket when provider serves it.
func (s Socket) servedBy(provider model.Protocol, served map[socketKey]servedPolicy) (SocketPolicy, bool) {
	key, err := s.key()
	if err != nil {
		return SocketPolicy{}, false
	}
	policy, ok := served[key]
	return policy.policy, ok && policy.provider == provider
}

// socketPolicyName names the policy of key, with its protocol for a paired or forwarded socket.
func socketPolicyName(key socketKey) string {
	if key.protocol == "" {
		return string(key.policy)
	}
	return string(key.policy) + " with protocol " + string(key.protocol)
}
