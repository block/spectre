package protocols

import (
	"context"

	"github.com/alecthomas/errors"
	"github.com/alecthomas/kong"

	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/state"
)

// Registry is the protocols a binary supports, and the ingresses and sockets they serve. No
// protocol, kind, or socket policy is registered twice, and no address is listened on twice.
type Registry struct {
	registered []registered
	kinds      state.Kinds
	// served holds the socket policies of each protocol.
	served    map[socketKey]SocketPolicy
	sockets   sockets
	ingresses ingresses
}

// NewRegistry returns a Registry that supports no protocols.
func NewRegistry() *Registry {
	return &Registry{kinds: state.NewKinds(), served: map[socketKey]SocketPolicy{}}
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

// serve records that protocol serves the sockets of policies, each policy once.
func (r *Registry) serve(protocol model.Protocol, policies []SocketPolicy) error {
	for _, policy := range policies {
		if policy.Policy == Forward && protocol != LaunchDarkly {
			return errors.Errorf("protocol %s cannot serve policy forward, which only %s serves", protocol, LaunchDarkly)
		}
		key := socketKey{policy: policy.Policy, protocol: protocol}
		if _, taken := r.served[key]; taken {
			return errors.Errorf("protocol %s serves policy %s more than once", protocol, policy.Policy)
		}
		r.served[key] = policy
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

// Listens returns the listeners that protocol's server serves: those of its ingresses, then
// those of its sockets, each in name order.
func (r *Registry) Listens(protocol model.Protocol) []Listen {
	if _, ok := r.lookup(protocol); !ok {
		return nil
	}
	return append(r.ingresses.listens(protocol), r.sockets.listens(protocol, r.served)...)
}

// New builds the server of protocol from its parsed config, its ingresses and its sockets. An
// unregistered protocol is an error.
func (r *Registry) New(ctx context.Context, protocol model.Protocol, runtime Runtime) (Server, error) {
	entry, ok := r.lookup(protocol)
	if !ok {
		return nil, errors.Errorf("protocol %s is not registered", protocol)
	}
	runtime.Sockets = r.sockets.served(protocol)
	runtime.Ingresses = r.ingresses.served(protocol)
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
// and the plugins that parse the sockets and ingresses.
func (r *Registry) Plugins() kong.Plugins {
	plugins := make(kong.Plugins, 0, len(r.registered)+2)
	for _, entry := range r.registered {
		plugins = append(plugins, entry)
	}
	return append(plugins, &r.sockets, &r.ingresses)
}

// Sockets returns the parsed sockets by name.
func (r *Registry) Sockets() map[string]Socket {
	return r.sockets.Sockets
}

// Ingresses returns the parsed ingresses by name.
func (r *Registry) Ingresses() map[string]Ingress {
	return r.ingresses.Ingresses
}

// Validate checks each provider's parsed config, the sockets and ingresses, and that no two
// listeners share an address.
func (r *Registry) Validate() error {
	for _, entry := range r.registered {
		if err := entry.validate(); err != nil {
			return errors.Wrapf(err, "configure %s", entry.protocol())
		}
	}
	if err := r.sockets.validate(r.served); err != nil {
		return err
	}
	if err := r.ingresses.validate(r.servesIngress); err != nil {
		return err
	}
	return r.checkAddresses()
}

// servesIngress reports whether a registered provider serves ingresses of protocol.
func (r *Registry) servesIngress(protocol model.Protocol) bool {
	entry, ok := r.lookup(protocol)
	return ok && entry.servesIngress()
}

// checkAddresses checks that no two listeners of any protocol share an address.
func (r *Registry) checkAddresses() error {
	listened := map[string]string{}
	for _, protocol := range r.Protocols() {
		for _, listen := range r.Listens(protocol) {
			if other, taken := listened[listen.Address]; taken {
				return errors.Errorf("%s and %s both listen on %s", other, listen.Name, listen.Address)
			}
			listened[listen.Address] = listen.Name
		}
	}
	return nil
}

func (r *Registry) lookup(protocol model.Protocol) (entry registered, found bool) {
	for _, entry := range r.registered {
		if entry.protocol() == protocol {
			return entry, true
		}
	}
	return nil, false
}
