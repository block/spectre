package protocols_test

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/alecthomas/assert/v2"
	"github.com/alecthomas/kong"
	kongtoml "github.com/alecthomas/kong-toml"

	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/comparison/javascript/javascripttest"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols"
	"github.com/block/spectre/internal/protocols/protocolstest"
	"github.com/block/spectre/internal/state"
)

// socketConfig serves an ingress and discarded sockets from alpha, paired ones from beta, and
// forwarded ones from launchdarkly.
const socketConfig = `
[ingress.api]
protocol = "alpha"
listen = "127.0.0.1:1"
reference = "http://127.0.0.1:2"
candidate = "http://127.0.0.1:3"

[socket.launchdarkly]
policy = "forward"
protocol = "launchdarkly"
candidate = "unix:/spectre/candidate/launchdarkly.sock"
target = "unix:@launchdarkly.sock"

[socket.datadog]
policy = "discard"
protocol = "alpha"
candidate = "unix:/spectre/candidate/datadog.sock"

[socket.egress]
policy = "pair"
protocol = "beta"
reference = "unix:/spectre/reference/egress.sock"
candidate = "unix:/spectre/candidate/egress.sock"

[socket.egress.target]
"*.example" = "http+unix:@egress.sock"
`

// noConfig is the config of a provider without flags.
type noConfig struct{}

func (noConfig) Validate() error { return nil }

// socketProvider serves sockets of one policy, and listens on nothing else.
type socketProvider struct {
	protocol model.Protocol
	policy   protocols.SocketPolicy
	// runtimes receives the runtime of each server that New builds.
	runtimes []protocols.Runtime
}

func (p *socketProvider) Protocol() model.Protocol    { return p.protocol }
func (p *socketProvider) Kinds() []state.Kind         { return nil }
func (p *socketProvider) Scripts() javascript.Binding { return javascripttest.Binding() }
func (p *socketProvider) SocketPolicies() []protocols.SocketPolicy {
	return []protocols.SocketPolicy{p.policy}
}
func (p *socketProvider) ServesIngress() bool { return false }
func (p *socketProvider) New(_ context.Context, _ noConfig, runtime protocols.Runtime) (protocols.Server, error) {
	p.runtimes = append(p.runtimes, runtime)
	return fakeServer{}, nil
}

// socketProviders are the providers of the sockets in socketConfig.
type socketProviders struct {
	alpha        *fakeProvider
	beta         *socketProvider
	launchDarkly *socketProvider
}

// newSocketRegistry registers alpha, which serves ingress and discard, beta, which serves pair with a
// reference and a target address or table of hosts, and launchdarkly, which serves forward.
func newSocketRegistry(t *testing.T) (*protocols.Registry, socketProviders) {
	t.Helper()
	providers := socketProviders{
		alpha: &fakeProvider{protocol: "alpha", servesIngress: true, socketPolicies: []protocols.SocketPolicy{{Policy: protocols.Discard, Transport: protocols.Stream}}},
		beta: &socketProvider{protocol: "beta", policy: protocols.SocketPolicy{
			Policy:      protocols.Pair,
			Required:    []protocols.Field{protocols.Reference, protocols.TargetField},
			TargetHosts: true,
			Transport:   protocols.Stream,
		}},
		launchDarkly: &socketProvider{protocol: protocols.LaunchDarkly, policy: protocols.SocketPolicy{
			Policy: protocols.Forward, Required: []protocols.Field{protocols.TargetField}, Transport: protocols.Stream,
		}},
	}
	registry := protocols.NewRegistry()
	assert.NoError(t, registry.Register(providers.alpha))
	assert.NoError(t, registry.Register(providers.beta))
	assert.NoError(t, registry.Register(providers.launchDarkly))
	return registry, providers
}

func TestConfigFileSetsEachSocketAsATable(t *testing.T) {
	registry, _ := newSocketRegistry(t)
	protocolstest.ConfigureFile(t, registry.Plugins(), socketConfig)

	assert.NoError(t, registry.Validate())
	assert.Equal(t, map[string]protocols.Socket{
		"launchdarkly": {Policy: protocols.Forward, Protocol: protocols.LaunchDarkly, Candidate: "unix:/spectre/candidate/launchdarkly.sock", Target: protocols.Target{Address: "unix:@launchdarkly.sock"}},
		"datadog":      {Policy: protocols.Discard, Protocol: "alpha", Candidate: "unix:/spectre/candidate/datadog.sock"},
		"egress": {
			Policy:    protocols.Pair,
			Protocol:  "beta",
			Reference: "unix:/spectre/reference/egress.sock",
			Candidate: "unix:/spectre/candidate/egress.sock",
			Target:    protocols.Target{Hosts: map[string]string{"*.example": "http+unix:@egress.sock"}},
		},
	}, registry.Sockets())
	assert.Equal(t, map[string]protocols.Ingress{
		"api": {Protocol: "alpha", Listen: "127.0.0.1:1", Reference: "http://127.0.0.1:2", Candidate: "http://127.0.0.1:3"},
	}, registry.Ingresses())
}

func TestConfigFileRejectsUnknownSocketKeys(t *testing.T) {
	registry, _ := newSocketRegistry(t)
	file := filepath.Join(t.TempDir(), "spectre.toml")
	assert.NoError(t, os.WriteFile(file, []byte(`
[socket.launchdarkly]
policy = "forward"
protocol = "launchdarkly"
candidate = "unix:/spectre/candidate/launchdarkly.sock"
upstream = "unix:@launchdarkly.sock"
`), 0o600))
	parser, err := kong.New(&struct {
		Providers kong.Plugins `embed:""`
	}{registry.Plugins()}, kong.Configuration(kongtoml.Loader, file))
	assert.NoError(t, err)

	_, err = parser.Parse(nil)

	assert.Error(t, err)
	assert.Contains(t, err.Error(), `unknown field "upstream"`)
}

func TestRegistryListensOnTheSocketsOfEachProvidersPolicies(t *testing.T) {
	registry, _ := newSocketRegistry(t)
	protocolstest.ConfigureFile(t, registry.Plugins(), socketConfig)

	assert.Equal(t, []protocols.Listen{
		{Name: "ingress/api", Address: "127.0.0.1:1", Transport: protocols.Stream},
		{Name: "socket/datadog/candidate", Address: "unix:/spectre/candidate/datadog.sock", Transport: protocols.Stream},
	}, registry.Listens("alpha"))
	assert.Equal(t, []protocols.Listen{
		{Name: "socket/launchdarkly/candidate", Address: "unix:/spectre/candidate/launchdarkly.sock", Transport: protocols.Stream},
	}, registry.Listens(protocols.LaunchDarkly))
	assert.Equal(t, []protocols.Listen{
		{Name: "socket/egress/candidate", Address: "unix:/spectre/candidate/egress.sock", Transport: protocols.Stream},
		{Name: "socket/egress/reference", Address: "unix:/spectre/reference/egress.sock", Transport: protocols.Stream},
	}, registry.Listens("beta"))
}

func TestNewGivesEachProviderTheSocketsOfItsPolicies(t *testing.T) {
	registry, providers := newSocketRegistry(t)
	protocolstest.ConfigureFile(t, registry.Plugins(), socketConfig)

	for _, protocol := range []model.Protocol{"alpha", "beta", protocols.LaunchDarkly} {
		_, err := registry.New(t.Context(), protocol, protocols.Runtime{})
		assert.NoError(t, err)
	}

	assert.Equal(t, []string{"datadog"}, socketNames(providers.alpha.runtimes[0].Sockets))
	assert.Equal(t, []string{"api"}, slices.Sorted(maps.Keys(providers.alpha.runtimes[0].Ingresses)))
	assert.Equal(t, map[string]protocols.Ingress{}, providers.beta.runtimes[0].Ingresses)
	assert.Equal(t, []string{"egress"}, socketNames(providers.beta.runtimes[0].Sockets))
	assert.Equal(t, []string{"launchdarkly"}, socketNames(providers.launchDarkly.runtimes[0].Sockets))
}

func TestValidateChecksTheSockets(t *testing.T) {
	forward := `policy = "forward"
protocol = "launchdarkly"
candidate = "unix:@flags.sock"
target = "unix:@launchdarkly.sock"`
	pair := `policy = "pair"
reference = "unix:@egress-reference.sock"
candidate = "unix:@egress-candidate.sock"
target = "http+unix:@egress.sock"`
	for name, test := range map[string]struct {
		config string
		err    string
	}{
		"None":   {},
		"Served": {config: socketConfig},
		"NoCandidate": {
			config: "[socket.datadog]\npolicy = \"discard\"\nprotocol = \"alpha\"",
			err:    "socket datadog: needs a candidate address",
		},
		"ForwardWithoutTarget": {
			config: "[socket.launchdarkly]\npolicy = \"forward\"\nprotocol = \"launchdarkly\"\ncandidate = \"unix:@flags.sock\"",
			err:    "socket launchdarkly: has policy forward with protocol launchdarkly, so it needs a target",
		},
		"DiscardWithTarget": {
			config: "[socket.datadog]\npolicy = \"discard\"\nprotocol = \"alpha\"\ncandidate = \"unix:@traces.sock\"\ntarget = \"unix:@datadog.sock\"",
			err:    "socket datadog: has policy discard with protocol alpha, so it takes no target",
		},
		"PairWithoutProtocol": {
			config: "[socket.egress]\n" + pair,
			err:    "socket egress: has policy pair, so it needs a protocol",
		},
		"PairWithoutReference": {
			config: "[socket.egress]\nprotocol = \"beta\"\npolicy = \"pair\"\ncandidate = \"unix:@egress-candidate.sock\"\ntarget = \"http://a\"",
			err:    "socket egress: has policy pair with protocol beta, so it needs a reference",
		},
		"PairWithTargetAddress": {
			config: "[socket.egress]\nprotocol = \"beta\"\n" + pair,
		},
		"PairOfUnservedProtocol": {
			config: "[socket.db]\nprotocol = \"gamma\"\n" + pair,
			err:    "socket db: has policy pair with protocol gamma, which no registered protocol serves",
		},
		"ForwardWithoutProtocol": {
			config: "[socket.flags]\npolicy = \"forward\"\ncandidate = \"unix:@flags.sock\"\ntarget = \"unix:@flags-target.sock\"",
			err:    "socket flags: has policy forward, so it needs a protocol",
		},
		"ForwardOfAnotherProtocol": {
			config: "[socket.flags]\npolicy = \"forward\"\nprotocol = \"beta\"\ncandidate = \"unix:@flags.sock\"\ntarget = \"unix:@flags-target.sock\"",
			err:    "socket flags: has policy forward with protocol beta, which no registered protocol serves",
		},
		"DiscardWithoutProtocol": {
			config: "[socket.datadog]\npolicy = \"discard\"\ncandidate = \"unix:@traces.sock\"",
			err:    "socket datadog: has policy discard, so it needs a protocol",
		},
		"DiscardOfAnotherProtocol": {
			config: "[socket.datadog]\npolicy = \"discard\"\nprotocol = \"beta\"\ncandidate = \"unix:@traces.sock\"",
			err:    "socket datadog: has policy discard with protocol beta, which no registered protocol serves",
		},
		"ForwardWithHosts": {
			config: "[socket.launchdarkly]\npolicy = \"forward\"\nprotocol = \"launchdarkly\"\ncandidate = \"unix:@flags.sock\"\n[socket.launchdarkly.target]\n\"*\" = \"http://a\"",
			err:    "socket launchdarkly: has policy forward with protocol launchdarkly, so it takes a target address, not a table of hosts",
		},
		"UnknownPolicy": {
			config: "[socket.datadog]\npolicy = \"mirror\"\ncandidate = \"unix:@traces.sock\"",
			err:    `socket datadog: has policy "mirror", which is none of forward, discard, or pair`,
		},
		"OneAddressTwice": {
			config: "[socket.launchdarkly]\n" + forward + "\n[socket.flags]\npolicy = \"discard\"\nprotocol = \"alpha\"\ncandidate = \"unix:@flags.sock\"",
			err:    "socket/flags/candidate and socket/launchdarkly/candidate both listen on unix:@flags.sock",
		},
		"IngressOnASocketAddress": {
			config: "[socket.launchdarkly]\n" + forward + "\n[ingress.api]\nprotocol = \"alpha\"\nlisten = \"unix:@flags.sock\"\nreference = \"http://a\"\ncandidate = \"http://b\"",
			err:    "ingress/api and socket/launchdarkly/candidate both listen on unix:@flags.sock",
		},
		"IngressWithoutCandidate": {
			config: "[ingress.api]\nprotocol = \"alpha\"\nlisten = \"127.0.0.1:1\"\nreference = \"http://a\"",
			err:    "ingress api: needs a candidate",
		},
		"IngressOfAProtocolWithout": {
			config: "[ingress.api]\nprotocol = \"beta\"\nlisten = \"127.0.0.1:1\"\nreference = \"http://a\"\ncandidate = \"http://b\"",
			err:    "ingress api has protocol beta, which serves no ingress",
		},
	} {
		t.Run(name, func(t *testing.T) {
			registry, _ := newSocketRegistry(t)
			protocolstest.ConfigureFile(t, registry.Plugins(), test.config)
			err := registry.Validate()
			if test.err == "" {
				assert.NoError(t, err)
				return
			}
			assert.EqualError(t, err, test.err)
		})
	}
}

func TestValidateRejectsASocketPolicyNoProtocolServes(t *testing.T) {
	registry := protocols.NewRegistry()
	assert.NoError(t, registry.Register(newFakeProvider("alpha")))
	protocolstest.ConfigureFile(t, registry.Plugins(), "[socket.datadog]\npolicy = \"discard\"\nprotocol = \"alpha\"\ncandidate = \"unix:@traces.sock\"")

	assert.EqualError(t, registry.Validate(), "socket datadog: has policy discard with protocol alpha, which no registered protocol serves")
}

func socketNames(sockets map[string]protocols.Socket) []string {
	return slices.Sorted(maps.Keys(sockets))
}

func TestOnlySocketRejectsMoreThanOneSocket(t *testing.T) {
	for name, test := range map[string]struct {
		sockets  map[string]protocols.Socket
		expected []string
		err      string
	}{
		"None": {},
		"One":  {sockets: map[string]protocols.Socket{"users": {}}, expected: []string{"users"}},
		"Two":  {sockets: map[string]protocols.Socket{"users": {}, "billing": {}}, err: "serves one socket, but has sockets billing, users"},
	} {
		t.Run(name, func(t *testing.T) {
			only, err := protocols.OnlySocket(test.sockets)
			if test.err != "" {
				assert.EqualError(t, err, test.err)
				return
			}
			assert.NoError(t, err)
			names := []string{}
			if socket, ok := only.Get(); ok {
				names = append(names, socket.Name)
			}
			assert.Equal(t, append([]string{}, test.expected...), names)
		})
	}
}
