package launchdarkly

import (
	"context"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/netaddr"
	"github.com/block/spectre/internal/protocols"
	"github.com/block/spectre/internal/state"
)

// Protocol is the protocol of forwarded LaunchDarkly sockets. Scripts cannot declare its traffic.
const Protocol = protocols.LaunchDarkly

// subsystem tags the LaunchDarkly logs.
const subsystem = "launchdarkly"

// Provider relays the candidate's LaunchDarkly socket. It compares nothing, so it has no kinds.
type Provider struct {
	binding javascript.Binding
}

// NewProvider returns the LaunchDarkly provider.
func NewProvider() *Provider {
	return &Provider{binding: javascript.NewEmptyBinding(Protocol)}
}

// Protocol is "launchdarkly".
func (p *Provider) Protocol() model.Protocol {
	return Protocol
}

// Kinds is empty, as the candidate's LaunchDarkly traffic is never compared.
func (p *Provider) Kinds() []state.Kind {
	return nil
}

// Scripts adds nothing to the script module.
func (p *Provider) Scripts() javascript.Binding {
	return p.binding
}

// SocketPolicies is forward: the candidate's flag reads go on to the LaunchDarkly URL at the target.
func (p *Provider) SocketPolicies() []protocols.SocketPolicy {
	return []protocols.SocketPolicy{{
		Policy:    protocols.Forward,
		Required:  []protocols.Field{protocols.TargetField},
		Transport: protocols.Stream,
	}}
}

// Listens is empty, as the registry names the socket's listener.
func (p *Provider) Listens(Config) []protocols.Listen {
	return nil
}

// New builds the relay of the forwarded socket. Without one, the server only waits.
func (p *Provider) New(ctx context.Context, _ Config, runtime protocols.Runtime) (protocols.Server, error) { //nolint:narrowdeps // Provider's signature.
	only, err := protocols.OnlySocket(runtime.Sockets)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	forwarded, ok := only.Get()
	if !ok {
		return newServer("", None[*relay]()), nil
	}
	target, err := netaddr.ParseBackend(forwarded.Socket.Target.Address)
	if err != nil {
		return nil, errors.Wrapf(err, "LaunchDarkly socket %s target", forwarded.Name)
	}
	return newServer(forwarded.Name, Some(newRelay(ctx, target))), nil
}
