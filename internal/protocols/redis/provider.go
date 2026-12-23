package redis

import (
	"context"

	"github.com/alecthomas/errors"

	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/httpservice/health"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols"
	"github.com/block/spectre/internal/protocols/redis/scripted"
	"github.com/block/spectre/internal/state"
)

// Provider is the Redis protocol. The handle reads what scripts declared, so no package state is needed.
type Provider struct {
	binding javascript.Binding
	handle  scripted.Handle
}

// NewProvider returns the Redis provider.
func NewProvider() *Provider {
	binding, handle := scripted.NewBinding()
	return &Provider{binding: binding, handle: handle}
}

// Protocol is "redis".
func (p *Provider) Protocol() model.Protocol {
	return scripted.Protocol
}

// Kinds describes the kinds of IO that Redis proxies, for the migration state.
func (p *Provider) Kinds() []state.Kind {
	return []state.Kind{{
		Direction:   model.Egress,
		Protocol:    scripted.Protocol,
		Description: "Module that sends commands to a Redis server.",
	}}
}

// Scripts is the Redis binding of the script module.
func (p *Provider) Scripts() javascript.Binding {
	return p.binding
}

// SocketPolicies is pair: the proxy pairs the candidate's commands on each socket with the
// reference's, and sends the reference's to the Redis server at the target.
func (p *Provider) SocketPolicies() []protocols.SocketPolicy {
	return []protocols.SocketPolicy{{
		Policy:    protocols.Pair,
		Required:  []protocols.Field{protocols.Reference, protocols.TargetField},
		Transport: protocols.Stream,
	}}
}

// ServesIngress is false: clients reach no Redis ingress.
func (p *Provider) ServesIngress() (serves bool) {
	return false
}

// New builds the Redis proxy on the egress side, for every paired socket. Without one, Redis is
// not proxied, and the server only marks egress ready and waits.
func (p *Provider) New(_ context.Context, config Config, runtime protocols.Runtime) (protocols.Server, error) {
	side, hasEgress := runtime.Egress.Get()
	if !hasEgress {
		return nil, errors.New("Redis needs an egress side")
	}
	if len(runtime.Sockets) == 0 {
		return newIdle(side.Health), nil
	}
	server, err := New(config, p.handle, runtime)
	if err != nil {
		return nil, errors.Wrap(err, "configure Redis")
	}
	return server, nil
}

// idle is the server of a mirror that does not proxy Redis. It is ready at once, so it never
// holds up the mirror's readiness.
type idle struct {
	health *health.Handler
}

func newIdle(health *health.Handler) *idle {
	return &idle{health: health}
}

func (i *idle) Serve(ctx context.Context, _ protocols.Listeners) error {
	i.health.SetReady(true)
	<-ctx.Done()
	return nil
}
