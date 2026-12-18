package proxies

import (
	"context"
	"fmt"
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/comparison/javascript/javascripttest"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols"
	"github.com/block/spectre/internal/protocols/protocolstest"
	"github.com/block/spectre/internal/state"
)

// fakeConfig is the config of fakeProvider, which has no flags.
type fakeConfig struct{}

func (fakeConfig) Validate() error { return nil }

// fakeProvider is a made-up protocol that proxies both directions, so the mirror is
// tested without a real protocol. Its servers report what the mirror gave them.
type fakeProvider struct {
	binding javascript.Binding
	// listen is the address of its ingress "main", if it has one.
	listen string
	// built receives the runtime of each server the mirror builds.
	built chan protocols.Runtime
	// served receives the listeners of each server the mirror runs.
	served chan protocols.Listeners
}

func newFakeProvider(listen string) *fakeProvider {
	return &fakeProvider{
		binding: javascripttest.Binding(),
		listen:  listen,
		built:   make(chan protocols.Runtime, 1),
		served:  make(chan protocols.Listeners, 1),
	}
}

func (p *fakeProvider) Protocol() model.Protocol { return javascripttest.Protocol }

func (p *fakeProvider) Kinds() []state.Kind {
	return []state.Kind{
		{
			Direction:   model.Ingress,
			Protocol:    javascripttest.Protocol,
			Description: "Receives fake requests.",
			Settings:    []state.Setting{{Name: "routes", Required: true, Description: "Each route.", Key: "<route>", Unique: true}},
		},
		{Direction: model.Egress, Protocol: javascripttest.Protocol, Description: "Sends fake requests."},
	}
}

func (p *fakeProvider) Scripts() javascript.Binding { return p.binding }

// SocketPolicies is empty, as the provider serves no sockets.
func (p *fakeProvider) SocketPolicies() []protocols.SocketPolicy {
	return nil
}

// ServesIngress is true, so the mirror opens the listener of its ingress.
func (p *fakeProvider) ServesIngress() bool { return true }

func (p *fakeProvider) New(_ context.Context, _ fakeConfig, runtime protocols.Runtime) (protocols.Server, error) {
	p.built <- runtime
	return &fakeServer{runtime: runtime, served: p.served}, nil
}

// fakeServer marks egress ready once it serves, as a real protocol does.
type fakeServer struct {
	runtime protocols.Runtime
	served  chan protocols.Listeners
}

func (s *fakeServer) Serve(ctx context.Context, listeners protocols.Listeners) error {
	s.served <- listeners
	if side, ok := s.runtime.Egress.Get(); ok {
		side.Health.SetReady(true)
	}
	<-ctx.Done()
	return nil
}

// fakeRegistry registers provider alone, with its ingress if it has one.
func fakeRegistry(t *testing.T, provider *fakeProvider) *protocols.Registry {
	t.Helper()
	registry := protocols.NewRegistry()
	assert.NoError(t, registry.Register(provider))
	config := ""
	if provider.listen != "" {
		config = fmt.Sprintf("[ingress.main]\nprotocol = %q\nlisten = %q\nreference = \"http://127.0.0.1:1\"\ncandidate = \"http://127.0.0.1:2\"", javascripttest.Protocol, provider.listen)
	}
	protocolstest.ConfigureFile(t, registry.Plugins(), config)
	return registry
}
