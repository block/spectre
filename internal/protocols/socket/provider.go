package socket

import (
	"context"

	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols"
	"github.com/block/spectre/internal/state"
)

// Protocol names the sockets in logs. Scripts cannot declare their traffic.
const Protocol model.Protocol = "socket"

// subsystem tags the socket logs.
const subsystem = "socket"

// Provider serves the candidate's sockets. It compares nothing, so it has no kinds.
type Provider struct {
	binding javascript.Binding
}

// NewProvider returns the socket provider.
func NewProvider() *Provider {
	return &Provider{binding: javascript.NewEmptyBinding(Protocol)}
}

// Protocol is "socket".
func (p *Provider) Protocol() model.Protocol {
	return Protocol
}

// Kinds is empty, as the sockets' traffic is never compared.
func (p *Provider) Kinds() []state.Kind {
	return nil
}

// Scripts adds nothing to the script module.
func (p *Provider) Scripts() javascript.Binding {
	return p.binding
}

// Policies are forward and discard.
func (p *Provider) Policies() []protocols.Policy {
	return []protocols.Policy{protocols.Forward, protocols.Discard}
}

// Listens is empty, as the registry names the sockets' listeners.
func (p *Provider) Listens(Config) []protocols.Listen {
	return nil
}

// New builds the server of the candidate's forwarded and discarded sockets.
func (p *Provider) New(_ context.Context, _ Config, runtime protocols.Runtime) (protocols.Server, error) { //nolint:narrowdeps // Provider's signature.
	return newServer(runtime.Sockets), nil
}
