package http

import (
	"context"
	"maps"
	"slices"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/descriptors"
	"github.com/block/spectre/internal/httpservice"
	"github.com/block/spectre/internal/logger"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols"
	"github.com/block/spectre/internal/protocols/http/script"
	"github.com/block/spectre/internal/state"
)

// Provider is the HTTP protocol, including gRPC and Connect. The handle reads what
// scripts declared, so no package state is needed.
type Provider struct {
	binding javascript.Binding
	handle  script.Handle
}

// NewProvider returns the HTTP provider.
func NewProvider() *Provider {
	binding, handle := script.New()
	return &Provider{binding: binding, handle: handle}
}

// Protocol is "http".
func (p *Provider) Protocol() model.Protocol {
	return script.Protocol
}

// Kinds describes the kinds of IO that HTTP proxies, for the migration state.
func (p *Provider) Kinds() []state.Kind {
	return []state.Kind{
		{
			Direction:   model.Ingress,
			Protocol:    script.Protocol,
			Description: "Module that receives HTTP requests to the service, including gRPC and Connect.",
			Settings: []state.Setting{{
				Name:        "routes",
				Required:    true,
				Description: "Each route the node handles.",
				Key:         "<METHOD> /<path>",
				Unique:      true,
			}},
		},
		{
			Direction:   model.Egress,
			Protocol:    script.Protocol,
			Description: "Module that sends HTTP requests to another service, including gRPC and Connect.",
		},
	}
}

// Scripts is the HTTP binding of the script module.
func (p *Provider) Scripts() javascript.Binding {
	return p.binding
}

// SocketPolicies is pair, where egress sends the reference's calls on to the target, which may
// route by request host, and discard, which answers the candidate's requests and drops them.
func (p *Provider) SocketPolicies() []protocols.SocketPolicy {
	return []protocols.SocketPolicy{{
		Policy:      protocols.Pair,
		Required:    []protocols.Field{protocols.Reference},
		Optional:    []protocols.Field{protocols.TargetField},
		TargetHosts: true,
		Transport:   protocols.Stream,
	}, {
		Policy:    protocols.Discard,
		Transport: protocols.Stream,
	}}
}

// ServesIngress is true: ingress mirrors the clients' requests to both services.
func (p *Provider) ServesIngress() (serves bool) {
	return true
}

// New builds ingress, egress on the paired socket, and the discarded sockets, on the shared
// sides. Ingress and egress each have a backend transport of their own.
//
//nolint:narrowdeps // Provider[Config] fixes the signature.
func (p *Provider) New(ctx context.Context, config Config, runtime protocols.Runtime) (protocols.Server, error) {
	paired, discarded := splitSockets(runtime.Sockets)
	runtime.Sockets = paired
	egress, err := p.newEgress(ctx, config, runtime)
	if err != nil {
		return nil, err
	}
	ingress, err := p.newIngress(ctx, config, runtime)
	if err != nil {
		if built, ok := egress.Get(); ok {
			built.transport.CloseIdleConnections()
		}
		return nil, err
	}
	return newServer(ingress, egress, discarded), nil
}

// splitSockets splits the sockets into the paired ones and the names of the discarded ones.
func splitSockets(sockets map[string]protocols.Socket) (paired map[string]protocols.Socket, discarded []string) {
	paired = map[string]protocols.Socket{}
	for _, name := range slices.Sorted(maps.Keys(sockets)) {
		if sockets[name].Policy == protocols.Discard {
			discarded = append(discarded, name)
			continue
		}
		paired[name] = sockets[name]
	}
	return paired, discarded
}

// newIngress builds the ingress of the [ingress.<name>] table. Without one, clients reach
// the services some other way, so ingress is ready at once.
func (p *Provider) newIngress(ctx context.Context, config Config, runtime protocols.Runtime) (Option[namedIngress], error) {
	side, hasIngress := runtime.Ingress.Get()
	if !hasIngress {
		return None[namedIngress](), errors.New("HTTP needs an ingress side")
	}
	only, err := protocols.OnlyIngress(runtime.Ingresses)
	if err != nil {
		return None[namedIngress](), errors.WithStack(err)
	}
	named, ok := only.Get()
	if !ok {
		side.Health.SetReady(true)
		return None[namedIngress](), nil
	}
	ingressConfig := config.ingressConfig(named.Ingress)
	transport := httpservice.NewTransport(ingressConfig.TransportConfig)
	loader := Some[DescriptorLoader](descriptors.NewReflectionLoader())
	ingress, err := NewIngress(logger.WithSubsystem(ctx, ingressSubsystem), ingressConfig, p.handle, runtime.Scripts, side, transport, loader)
	if err != nil {
		transport.CloseIdleConnections()
		return None[namedIngress](), errors.Wrapf(err, "configure ingress %s", named.Name)
	}
	return Some(namedIngress{ingress: ingress, name: named.Name, transport: transport}), nil
}

// newEgress builds egress on the paired socket. Without one the services call no HTTP
// dependencies through SPECTRE, so egress is ready at once.
func (p *Provider) newEgress(ctx context.Context, config Config, runtime protocols.Runtime) (Option[pairedEgress], error) {
	side, hasEgress := runtime.Egress.Get()
	if !hasEgress {
		return None[pairedEgress](), errors.New("HTTP needs an egress side")
	}
	only, err := protocols.OnlySocket(runtime.Sockets)
	if err != nil {
		return None[pairedEgress](), errors.WithStack(err)
	}
	paired, ok := only.Get()
	if !ok {
		side.Health.SetReady(true)
		return None[pairedEgress](), nil
	}
	name := paired.Name
	egressConfig := config.egressConfig(paired.Socket)
	transport := httpservice.NewTransport(egressConfig.TransportConfig)
	egress, err := NewEgress(logger.WithSubsystem(ctx, egressSubsystem), egressConfig, p.handle, runtime.Scripts, side, transport)
	if err != nil {
		transport.CloseIdleConnections()
		return None[pairedEgress](), errors.Wrapf(err, "configure egress on socket %s", name)
	}
	return Some(pairedEgress{egress: egress, socket: name, transport: transport}), nil
}
