package socket

import (
	"context"
	"maps"
	"slices"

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

// Listens names a stream listener after each socket, in name order.
func (p *Provider) Listens(config Config) []protocols.Listen { //nolint:narrowdeps // Provider's signature.
	listens := make([]protocols.Listen, 0, len(config.Sockets))
	for _, name := range slices.Sorted(maps.Keys(config.Sockets)) {
		listens = append(listens, protocols.Listen{Name: name, Address: config.Sockets[name].Listen, Transport: protocols.Stream})
	}
	return listens
}

// New builds the server of the candidate's sockets.
func (p *Provider) New(_ context.Context, config Config, _ protocols.Runtime) (protocols.Server, error) {
	return newServer(config), nil
}
