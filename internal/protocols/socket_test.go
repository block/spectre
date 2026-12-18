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

// socketConfig serves forwarded and discarded sockets from alpha, and paired ones from beta.
const socketConfig = `
[socket.launchdarkly]
policy = "forward"
candidate = "unix:/spectre/candidate/launchdarkly.sock"
target = "unix:@launchdarkly.sock"

[socket.datadog]
policy = "discard"
candidate = "unix:/spectre/candidate/datadog.sock"

[socket.egress]
policy = "pair"
reference = "unix:/spectre/reference/egress.sock"
candidate = "unix:/spectre/candidate/egress.sock"

[socket.egress.destination]
"*.example" = "http+unix:@egress.sock"
`

// noConfig is the config of a provider without flags.
type noConfig struct{}

func (noConfig) Validate() error { return nil }

// pairingProvider serves paired sockets, and listens on nothing else.
type pairingProvider struct {
	// runtimes receives the runtime of each server that New builds.
	runtimes []protocols.Runtime
}

func (p *pairingProvider) Protocol() model.Protocol            { return "beta" }
func (p *pairingProvider) Kinds() []state.Kind                 { return nil }
func (p *pairingProvider) Scripts() javascript.Binding         { return javascripttest.Binding() }
func (p *pairingProvider) Policies() []protocols.Policy        { return []protocols.Policy{protocols.Pair} }
func (p *pairingProvider) Listens(noConfig) []protocols.Listen { return nil }

func (p *pairingProvider) New(_ context.Context, _ noConfig, runtime protocols.Runtime) (protocols.Server, error) {
	p.runtimes = append(p.runtimes, runtime)
	return fakeServer{}, nil
}

// newSocketRegistry registers alpha, which serves forward and discard, and beta, which serves pair.
func newSocketRegistry(t *testing.T) (registry *protocols.Registry, alpha *fakeProvider, beta *pairingProvider) {
	t.Helper()
	alpha = &fakeProvider{protocol: "alpha", policies: []protocols.Policy{protocols.Forward, protocols.Discard}}
	beta = &pairingProvider{}
	registry = protocols.NewRegistry()
	assert.NoError(t, registry.Register(alpha))
	assert.NoError(t, registry.Register(beta))
	return registry, alpha, beta
}

func TestConfigFileSetsEachSocketAsATable(t *testing.T) {
	registry, _, _ := newSocketRegistry(t)
	protocolstest.ConfigureFile(t, registry.Plugins(), socketConfig)

	assert.NoError(t, registry.Validate())
	assert.Equal(t, map[string]protocols.Socket{
		"launchdarkly": {Policy: protocols.Forward, Candidate: "unix:/spectre/candidate/launchdarkly.sock", Target: "unix:@launchdarkly.sock"},
		"datadog":      {Policy: protocols.Discard, Candidate: "unix:/spectre/candidate/datadog.sock"},
		"egress": {
			Policy:      protocols.Pair,
			Reference:   "unix:/spectre/reference/egress.sock",
			Candidate:   "unix:/spectre/candidate/egress.sock",
			Destination: map[string]string{"*.example": "http+unix:@egress.sock"},
		},
	}, registry.Sockets())
}

func TestConfigFileRejectsUnknownSocketKeys(t *testing.T) {
	registry, _, _ := newSocketRegistry(t)
	file := filepath.Join(t.TempDir(), "spectre.toml")
	assert.NoError(t, os.WriteFile(file, []byte(`
[socket.launchdarkly]
policy = "forward"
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
	registry, _, _ := newSocketRegistry(t)
	protocolstest.ConfigureFile(t, registry.Plugins(), socketConfig)

	assert.Equal(t, []protocols.Listen{
		{Name: "main", Address: "127.0.0.1:1", Transport: protocols.Stream},
		{Name: "socket/datadog/candidate", Address: "unix:/spectre/candidate/datadog.sock", Transport: protocols.Stream},
		{Name: "socket/launchdarkly/candidate", Address: "unix:/spectre/candidate/launchdarkly.sock", Transport: protocols.Stream},
	}, registry.Listens("alpha"))
	assert.Equal(t, []protocols.Listen{
		{Name: "socket/egress/candidate", Address: "unix:/spectre/candidate/egress.sock", Transport: protocols.Stream},
		{Name: "socket/egress/reference", Address: "unix:/spectre/reference/egress.sock", Transport: protocols.Stream},
	}, registry.Listens("beta"))
}

func TestNewGivesEachProviderTheSocketsOfItsPolicies(t *testing.T) {
	registry, alpha, beta := newSocketRegistry(t)
	protocolstest.ConfigureFile(t, registry.Plugins(), socketConfig)

	_, err := registry.New(t.Context(), "alpha", protocols.Runtime{})
	assert.NoError(t, err)
	_, err = registry.New(t.Context(), "beta", protocols.Runtime{})
	assert.NoError(t, err)

	assert.Equal(t, []string{"datadog", "launchdarkly"}, socketNames(alpha.runtimes[0].Sockets))
	assert.Equal(t, []string{"egress"}, socketNames(beta.runtimes[0].Sockets))
}

func TestValidateChecksTheSockets(t *testing.T) {
	forward := `policy = "forward"
candidate = "unix:@flags.sock"
target = "unix:@launchdarkly.sock"`
	for name, test := range map[string]struct {
		config string
		err    string
	}{
		"None":   {},
		"Served": {config: socketConfig},
		"NoCandidate": {
			config: "[socket.datadog]\npolicy = \"discard\"",
			err:    "socket datadog: needs a candidate address",
		},
		"ForwardWithoutTarget": {
			config: "[socket.launchdarkly]\npolicy = \"forward\"\ncandidate = \"unix:@flags.sock\"",
			err:    "socket launchdarkly: has policy forward, so it needs a target",
		},
		"DiscardWithTarget": {
			config: "[socket.datadog]\npolicy = \"discard\"\ncandidate = \"unix:@traces.sock\"\ntarget = \"unix:@datadog.sock\"",
			err:    "socket datadog: has policy discard, so it takes no target",
		},
		"PairWithoutReference": {
			config: "[socket.egress]\npolicy = \"pair\"\ncandidate = \"unix:@egress-candidate.sock\"",
			err:    "socket egress: has policy pair, so it needs a reference",
		},
		"ForwardWithDestination": {
			config: "[socket.launchdarkly]\n" + forward + "\n[socket.launchdarkly.destination]\n\"*\" = \"http://a\"",
			err:    "socket launchdarkly: has policy forward, so it takes no destination",
		},
		"UnknownPolicy": {
			config: "[socket.datadog]\npolicy = \"mirror\"\ncandidate = \"unix:@traces.sock\"",
			err:    `socket datadog: has policy "mirror", which is none of forward, discard, or pair`,
		},
		"OneAddressTwice": {
			config: "[socket.launchdarkly]\n" + forward + "\n[socket.flags]\npolicy = \"discard\"\ncandidate = \"unix:@flags.sock\"",
			err:    "sockets flags and launchdarkly both listen on unix:@flags.sock",
		},
	} {
		t.Run(name, func(t *testing.T) {
			registry, _, _ := newSocketRegistry(t)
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
	protocolstest.ConfigureFile(t, registry.Plugins(), "[socket.datadog]\npolicy = \"discard\"\ncandidate = \"unix:@traces.sock\"")

	assert.EqualError(t, registry.Validate(), "socket datadog has policy discard, which no registered protocol serves")
}

func socketNames(sockets map[string]protocols.Socket) []string {
	return slices.Sorted(maps.Keys(sockets))
}
