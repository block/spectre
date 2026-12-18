package sidecar

import (
	"context"
	"maps"
	"slices"

	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols"
	"github.com/block/spectre/internal/state"
)

// Protocol names the sidecars in logs. Scripts cannot declare sidecar traffic.
const Protocol model.Protocol = "sidecar"

// subsystem tags the sidecar logs.
const subsystem = "sidecar"

// Provider serves the candidate's sidecar sockets. It compares nothing, so it has no kinds.
type Provider struct {
	binding javascript.Binding
}

// NewProvider returns the sidecar provider.
func NewProvider() *Provider {
	return &Provider{binding: javascript.NewEmptyBinding(Protocol)}
}

// Protocol is "sidecar".
func (p *Provider) Protocol() model.Protocol {
	return Protocol
}

// Kinds is empty, as sidecar traffic is never compared.
func (p *Provider) Kinds() []state.Kind {
	return nil
}

// Scripts adds nothing to the script module.
func (p *Provider) Scripts() javascript.Binding {
	return p.binding
}

// Listens names a stream listener after each address that config sets, forwards first.
func (p *Provider) Listens(config Config) []protocols.Listen { //nolint:narrowdeps // Provider's signature.
	addresses := append(slices.Sorted(maps.Keys(config.CandidateForward)), config.CandidateDiscard...)
	listens := make([]protocols.Listen, 0, len(addresses))
	for _, address := range addresses {
		listens = append(listens, protocols.Listen{Name: address, Address: address, Transport: protocols.Stream})
	}
	return listens
}

// New builds the server of the candidate's sidecar sockets.
func (p *Provider) New(_ context.Context, config Config, _ protocols.Runtime) (protocols.Server, error) {
	return newServer(config), nil
}
