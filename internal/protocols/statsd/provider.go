package statsd

import (
	"context"

	"github.com/alecthomas/errors"

	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/logger"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols"
	"github.com/block/spectre/internal/protocols/statsd/scripted"
	"github.com/block/spectre/internal/state"
)

// subsystem tags the StatsD logs.
const subsystem = "statsd"

// Provider is the StatsD protocol. Its metrics are egress, compared in windows rather
// than paired by the engine. The handle reads what scripts declared.
type Provider struct {
	binding javascript.Binding
	handle  scripted.Handle
}

// NewProvider returns the StatsD provider.
func NewProvider() *Provider {
	binding, handle := scripted.NewBinding()
	return &Provider{binding: binding, handle: handle}
}

// Protocol is "statsd".
func (p *Provider) Protocol() model.Protocol {
	return scripted.Protocol
}

// Kinds describes the metrics the services send, for the migration state.
func (p *Provider) Kinds() []state.Kind {
	return []state.Kind{{
		Direction:   model.Egress,
		Protocol:    scripted.Protocol,
		Description: "Module that sends StatsD metrics to a metrics agent.",
	}}
}

// Scripts is the StatsD binding of the script module.
func (p *Provider) Scripts() javascript.Binding {
	return p.binding
}

// SocketPolicies is pair, over datagrams: the reference's metrics go on to the agent at the
// target, and the candidate's are discarded. Without a reference, it only discards.
func (p *Provider) SocketPolicies() []protocols.SocketPolicy {
	return []protocols.SocketPolicy{{
		Policy:    protocols.Pair,
		Optional:  []protocols.Field{protocols.Reference, protocols.TargetField},
		Transport: protocols.Datagram,
	}}
}

// Listens is empty, as the registry names the listeners of the paired socket.
func (p *Provider) Listens(Config) []protocols.Listen {
	return nil
}

// New builds the relay on the egress side, comparing the sides' metrics when scripts declare StatsD rules.
//
//nolint:narrowdeps // Provider's signature.
func (p *Provider) New(ctx context.Context, config Config, runtime protocols.Runtime) (protocols.Server, error) {
	ctx = logger.WithSubsystem(ctx, subsystem)
	side, hasEgress := runtime.Egress.Get()
	if !hasEgress {
		return nil, errors.New("StatsD needs an egress side")
	}
	if side.Quarantines == nil {
		return nil, errors.New("StatsD needs the candidate's quarantine status")
	}
	paired, err := relayedSocket(runtime.Sockets)
	if err != nil {
		return nil, err
	}
	resolver, err := newResolver(runtime.Scripts, p.handle)
	if err != nil {
		return nil, errors.Wrap(err, "configure StatsD")
	}
	if resolver.declared() && paired.Socket.Reference == "" {
		logger.FromContext(ctx).WarnContext(ctx, "Scripts declare StatsD rules, but comparing needs a StatsD socket with a reference")
	}
	return newServer(config, paired, side, resolver), nil
}

// relayedSocket returns the paired socket, which is empty when StatsD is not relayed. A socket
// needs a target exactly when it has a reference, as the reference's metrics go on to it.
func relayedSocket(sockets map[string]protocols.Socket) (protocols.NamedSocket, error) {
	only, err := protocols.OnlySocket(sockets)
	if err != nil {
		return protocols.NamedSocket{}, errors.WithStack(err)
	}
	paired, _ := only.Get()
	if (paired.Socket.Reference == "") != paired.Socket.Target.IsZero() {
		return protocols.NamedSocket{}, errors.Errorf("StatsD socket %s needs a target exactly when it has a reference", paired.Name)
	}
	return paired, nil
}
