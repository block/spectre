package mysql

import (
	"context"

	"github.com/alecthomas/errors"

	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols"
	"github.com/block/spectre/internal/protocols/mysql/scripted"
	"github.com/block/spectre/internal/state"
)

// Provider is the MySQL protocol. The handle reads what scripts declared, so no
// package state is needed.
type Provider struct {
	binding javascript.Binding
	handle  scripted.Handle
}

// NewProvider returns the MySQL provider.
func NewProvider() *Provider {
	binding, handle := scripted.NewBinding()
	return &Provider{binding: binding, handle: handle}
}

// Protocol is "mysql".
func (p *Provider) Protocol() model.Protocol {
	return scripted.Protocol
}

// Kinds describes the kinds of IO that MySQL proxies, for the migration state.
func (p *Provider) Kinds() []state.Kind {
	return []state.Kind{{
		Direction:   model.Egress,
		Protocol:    scripted.Protocol,
		Description: "Module that sends statements to a MySQL database.",
	}}
}

// Scripts is the MySQL binding of the script module.
func (p *Provider) Scripts() javascript.Binding {
	return p.binding
}

// SocketPolicies is pair: the proxy pairs the candidate's statements on the socket with the
// reference's, and sends the reference's to the database at the target.
func (p *Provider) SocketPolicies() []protocols.SocketPolicy {
	return []protocols.SocketPolicy{{
		Policy:    protocols.Pair,
		Required:  []protocols.Field{protocols.Reference, protocols.TargetField},
		Transport: protocols.Stream,
	}}
}

// Listens is empty, as the registry names the listeners of the paired socket.
func (p *Provider) Listens(Config) []protocols.Listen {
	return nil
}

// New builds the MySQL proxy on the egress side. Without a paired socket, MySQL is not
// proxied, and the server only marks egress ready and waits.
func (p *Provider) New(_ context.Context, config Config, runtime protocols.Runtime) (protocols.Server, error) {
	side, hasEgress := runtime.Egress.Get()
	if !hasEgress {
		return nil, errors.New("MySQL needs an egress side")
	}
	only, err := protocols.OnlySocket(runtime.Sockets)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	paired, ok := only.Get()
	if !ok {
		return newIdle(side.Health), nil
	}
	server, err := New(config, p.handle, runtime, paired)
	if err != nil {
		return nil, errors.Wrap(err, "configure MySQL")
	}
	return server, nil
}
