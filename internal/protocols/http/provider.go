package http

import (
	"context"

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

// SocketPolicies is pair: egress pairs the candidate's calls on the socket with the reference's,
// and sends the reference's to the target, which may route by request host.
func (p *Provider) SocketPolicies() []protocols.SocketPolicy {
	return []protocols.SocketPolicy{{
		Policy:      protocols.Pair,
		Required:    []protocols.Field{protocols.Reference},
		Optional:    []protocols.Field{protocols.TargetField},
		TargetHosts: true,
		Transport:   protocols.Stream,
	}}
}

// Listens names the ingress listener. The registry names those of the paired socket.
func (p *Provider) Listens(config Config) []protocols.Listen { //nolint:narrowdeps // Provider's signature.
	return []protocols.Listen{{Name: IngressListener, Address: config.Listen, Transport: protocols.Stream}}
}

// New builds ingress, and egress on the paired socket, on the shared sides. Each has a
// backend transport of its own.
//
//nolint:narrowdeps // Provider[Config] fixes the signature.
func (p *Provider) New(ctx context.Context, config Config, runtime protocols.Runtime) (protocols.Server, error) {
	ingressSide, hasIngress := runtime.Ingress.Get()
	if !hasIngress || !runtime.Egress.Ok() {
		return nil, errors.New("HTTP needs an ingress side and an egress side")
	}
	egress, err := p.newEgress(ctx, config, runtime)
	if err != nil {
		return nil, err
	}
	ingressConfig := config.ingressConfig()
	ingressTransport := httpservice.NewTransport(ingressConfig.TransportConfig)
	loader := Some[DescriptorLoader](descriptors.NewReflectionLoader())
	ingress, err := NewIngress(logger.WithSubsystem(ctx, ingressSubsystem), ingressConfig, p.handle, runtime.Scripts, ingressSide, ingressTransport, loader)
	if err != nil {
		ingressTransport.CloseIdleConnections()
		if paired, ok := egress.Get(); ok {
			paired.transport.CloseIdleConnections()
		}
		return nil, errors.Wrap(err, "configure ingress")
	}
	return newServer(ingress, ingressTransport, egress), nil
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
