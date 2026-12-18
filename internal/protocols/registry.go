package protocols

import (
	"context"

	"github.com/alecthomas/errors"
	"github.com/alecthomas/kong"

	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/state"
)

// Registry is the set of protocols a binary supports, and the sockets the services are pointed at.
// It owns the checks across providers: no protocol, kind, or socket policy is registered twice.
type Registry struct {
	registered []registered
	kinds      state.Kinds
	// served maps each socket policy to the provider that serves it.
	served  map[socketKey]servedPolicy
	sockets sockets
}

// NewRegistry returns a Registry that supports no protocols.
func NewRegistry() *Registry {
	return &Registry{kinds: state.NewKinds(), served: map[socketKey]servedPolicy{}}
}

// Register adds provider. Kong parses its flags into its config when the registry's plugins join a command.
func (r *Registry) Register[C Config](provider Provider[C]) error {
	entry := newRegistration(provider)
	protocol := entry.protocol()
	if _, duplicate := r.lookup(protocol); duplicate {
		return errors.Errorf("protocol %s is registered more than once", protocol)
	}
	for _, kind := range entry.kinds() {
		if kind.Protocol != protocol {
			return errors.Errorf("provider of protocol %s defines %s, which has another protocol", protocol, kind)
		}
		if err := r.kinds.Add(kind); err != nil {
			return errors.WithStack(err)
		}
	}
	if err := r.serve(protocol, entry.socketPolicies()); err != nil {
		return err
	}
	r.registered = append(r.registered, entry)
	return nil
}

// serve records that protocol serves the sockets of policies, which no other protocol may serve.
func (r *Registry) serve(protocol model.Protocol, policies []SocketPolicy) error {
	for _, policy := range policies {
		if policy.Policy == Forward && protocol != LaunchDarkly {
			return errors.Errorf("protocol %s cannot serve policy forward, which only %s serves", protocol, LaunchDarkly)
		}
		key := socketKey{policy: policy.Policy}
		if policy.Policy != Discard {
			key.protocol = protocol
		}
		if other, taken := r.served[key]; taken {
			return errors.Errorf("socket policy %s is served by both %s and %s", socketPolicyName(key), other.provider, protocol)
		}
		r.served[key] = servedPolicy{provider: protocol, policy: policy}
	}
	return nil
}

// Protocols returns the registered protocols in registration order.
func (r *Registry) Protocols() []model.Protocol {
	protocols := make([]model.Protocol, 0, len(r.registered))
	for _, entry := range r.registered {
		protocols = append(protocols, entry.protocol())
	}
	return protocols
}

// Listens returns the listeners that protocol's server serves, from its parsed config,
// then those of its sockets in name order.
func (r *Registry) Listens(protocol model.Protocol) []Listen {
	entry, ok := r.lookup(protocol)
	if !ok {
		return nil
	}
	return append(entry.listens(), r.sockets.listens(protocol, r.served)...)
}

// New builds the server of protocol from its parsed config and its sockets. An unregistered
// protocol is an error.
func (r *Registry) New(ctx context.Context, protocol model.Protocol, runtime Runtime) (Server, error) {
	entry, ok := r.lookup(protocol)
	if !ok {
		return nil, errors.Errorf("protocol %s is not registered", protocol)
	}
	runtime.Sockets = r.sockets.served(protocol, r.served)
	server, err := entry.newServer(ctx, runtime)
	return server, errors.Wrapf(err, "configure %s", protocol)
}

// Kinds returns the kinds of IO that the providers proxy, for the migration state.
func (r *Registry) Kinds() state.Kinds {
	return r.kinds
}

// Bindings returns each provider's part of the script module, in registration order.
func (r *Registry) Bindings() []javascript.Binding {
	bindings := make([]javascript.Binding, 0, len(r.registered))
	for _, entry := range r.registered {
		bindings = append(bindings, entry.scripts())
	}
	return bindings
}

// Plugins returns the providers as Kong plugins, which parse their flags into their configs,
// and the plugin that parses the sockets.
func (r *Registry) Plugins() kong.Plugins {
	plugins := make(kong.Plugins, 0, len(r.registered)+1)
	for _, entry := range r.registered {
		plugins = append(plugins, entry)
	}
	return append(plugins, &r.sockets)
}

// Sockets returns the parsed sockets by name.
func (r *Registry) Sockets() map[string]Socket {
	return r.sockets.Sockets
}

// Validate checks each provider's parsed config, and the sockets.
func (r *Registry) Validate() error {
	for _, entry := range r.registered {
		if err := entry.validate(); err != nil {
			return errors.Wrapf(err, "configure %s", entry.protocol())
		}
	}
	return r.sockets.validate(r.served)
}

func (r *Registry) lookup(protocol model.Protocol) (entry registered, found bool) {
	for _, entry := range r.registered {
		if entry.protocol() == protocol {
			return entry, true
		}
	}
	return nil, false
}
