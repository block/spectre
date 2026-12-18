// Package event mirrors background work, such as cron ticks and queued jobs.
//
// SPECTRE streams the candidate each job the reference handles, and compares both runs' results.
// Triggers, which enqueue jobs, pair through egress like any other dependency call.
package event

import (
	"context"

	"github.com/alecthomas/errors"

	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols"
	"github.com/block/spectre/internal/protocols/event/script"
	"github.com/block/spectre/internal/state"
)

// Provider is the event protocol. The handle reads what scripts declared, so no package
// state is needed.
type Provider struct {
	binding javascript.Binding
	handle  script.Handle
}

// NewProvider returns the event provider.
func NewProvider() *Provider {
	binding, handle := script.NewBinding()
	return &Provider{binding: binding, handle: handle}
}

// Protocol is "event".
func (p *Provider) Protocol() model.Protocol {
	return script.Protocol
}

// Kinds describes the kinds of IO that events carry, for the migration state.
func (p *Provider) Kinds() []state.Kind {
	return []state.Kind{
		{
			Direction:   model.Ingress,
			Protocol:    script.Protocol,
			Description: "Module that runs background work, such as a scheduled job, a timer, a queued job or a consumed message.",
			Settings: []state.Setting{{
				Name:        "types",
				Required:    true,
				Description: "Each reference event type the node handles.",
				Key:         "<event type>",
				Unique:      true,
			}},
		},
		{
			Direction:   model.Egress,
			Protocol:    script.Protocol,
			Description: "Module that triggers events that start other work, such as queuing a job, scheduling a task or publishing a message.",
		},
	}
}

// Scripts is the event binding of the script module.
func (p *Provider) Scripts() javascript.Binding {
	return p.binding
}

// SocketPolicies is pair: the reference reports its events and run results on the socket, and
// the candidate receives its runs and reports its own. Nothing goes on, so it takes no target.
func (p *Provider) SocketPolicies() []protocols.SocketPolicy {
	return []protocols.SocketPolicy{{Policy: protocols.Pair, Required: []protocols.Field{protocols.Reference}, Transport: protocols.Stream}}
}

// Listens is empty, as the registry names the listeners of the paired socket.
func (p *Provider) Listens(Config) []protocols.Listen {
	return nil
}

// New builds the event server. Without a paired socket, events are not served, and the
// server only marks both directions ready and waits.
func (p *Provider) New(_ context.Context, config Config, runtime protocols.Runtime) (protocols.Server, error) {
	ingress, hasIngress := runtime.Ingress.Get()
	egress, hasEgress := runtime.Egress.Get()
	if !hasIngress || !hasEgress {
		return nil, errors.New("events need an ingress and an egress side")
	}
	only, err := protocols.OnlySocket(runtime.Sockets)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	paired, ok := only.Get()
	if !ok {
		return newIdle(ingress.Health, egress.Health), nil
	}
	server, err := New(config, p.handle, runtime, paired)
	if err != nil {
		return nil, errors.Wrap(err, "configure events")
	}
	return server, nil
}
