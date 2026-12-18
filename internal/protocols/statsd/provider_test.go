package statsd_test

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/comparison"
	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/httpservice/health"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols"
	"github.com/block/spectre/internal/protocols/statsd"
	"github.com/block/spectre/internal/proxy"
)

// A relayed socket needs a reference and a target together, as the reference's metrics go to the target.
func TestNewRejectsAReferenceWithoutATarget(t *testing.T) {
	for name, socket := range map[string]protocols.Socket{
		"ReferenceWithoutTarget": {Policy: protocols.Pair, Protocol: "statsd", Candidate: "unix:@candidate.sock", Reference: "unix:@reference.sock"},
		"TargetWithoutReference": {Policy: protocols.Pair, Protocol: "statsd", Candidate: "unix:@candidate.sock", Target: protocols.Target{Address: "unix:@veneur.sock"}},
	} {
		t.Run(name, func(t *testing.T) {
			provider := statsd.NewProvider()
			runtime, _ := egressRuntime(t, provider, "")
			runtime.Sockets = map[string]protocols.Socket{"metrics": socket}
			_, err := provider.New(t.Context(), statsd.NewConfig(), runtime)
			assert.EqualError(t, err, "StatsD socket metrics needs a target exactly when it has a reference")
		})
	}
}

// Without listeners the server has nothing to relay, so it serves until the mirror stops, and is ready.
func TestServeWithoutListenersStopsWithTheMirror(t *testing.T) {
	provider := statsd.NewProvider()
	runtime, _ := egressRuntime(t, provider, "")
	server, err := provider.New(t.Context(), statsd.NewConfig(), runtime)
	assert.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	served := make(chan error, 1)
	go func() { served <- server.Serve(ctx, protocols.Listeners{}) }()
	side, _ := runtime.Egress.Get()
	awaitReady(t, side.Health)

	cancel()
	select {
	case err := <-served:
		assert.NoError(t, err)
	case <-time.After(receiveTimeout):
		t.Fatal("server did not stop")
	}
}

func TestServeForwardsTheReferenceAndDiscardsTheCandidate(t *testing.T) {
	dir := shortSocketDir(t)
	agent := listen(t, dir+"/agent.sock")
	provider := statsd.NewProvider()
	runtime, _ := egressRuntime(t, provider, "")
	runtime.Sockets = relaySockets(dir)
	server, err := provider.New(t.Context(), statsd.NewConfig(), runtime)
	assert.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	served := make(chan error, 1)
	listeners := relayListeners(t, dir)
	go func() { served <- server.Serve(ctx, listeners) }()

	send(t, dir+"/candidate.sock", "candidate:1|c")
	send(t, dir+"/reference.sock", "reference:1|c")
	assert.Equal(t, "reference:1|c", read(t, agent))

	cancel()
	assert.NoError(t, <-served)
}

// With StatsD rules, a series the reference sends and the candidate leaves out quarantines the candidate.
func TestServeQuarantinesACandidateThatLeavesOutAComparedMetric(t *testing.T) {
	dir := shortSocketDir(t)
	agent := listen(t, dir+"/agent.sock")
	provider := statsd.NewProvider()
	runtime, shared := egressRuntime(t, provider, `
		egress.statsd("framework.actions.**").map((m) => ({ name: "framework.http.response_codes" }));
		egress.statsd("framework.http.response_codes").compare({ total: { upper: 0.1, lower: 0.1 } });
		egress.statsd("jvm.**").ignore();
	`)
	runtime.Sockets = relaySockets(dir)
	config := statsd.NewConfig()
	config.Window, config.Settle, config.CandidateStartupTimeout = 200*time.Millisecond, 50*time.Millisecond, 0
	config.FailingWindows, config.MinTotal = 1, 0
	server, err := provider.New(t.Context(), config, runtime)
	assert.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	served := make(chan error, 1)
	listeners := relayListeners(t, dir)
	go func() { served <- server.Serve(ctx, listeners) }()

	send(t, dir+"/candidate.sock", "jvm.threads:20|g")
	send(t, dir+"/reference.sock", "framework.http.response_codes:5|c")
	assert.Equal(t, "framework.http.response_codes:5|c", read(t, agent))

	select {
	case quarantine := <-shared.Quarantined():
		assert.Equal(t, model.QuarantineUnmatched, quarantine.Reason.Kind)
		assert.Equal(t, Some(model.Traffic{Direction: model.Egress, Protocol: "statsd", Route: "framework.http.response_codes"}), quarantine.Reason.Traffic)
		assert.Contains(t, quarantine.Reason.Detail, "candidate left out counter framework.http.response_codes that the reference sent: running total below the 10% lower bound")
	case <-time.After(receiveTimeout):
		t.Fatal("candidate was not quarantined")
	}
	cancel()
	assert.NoError(t, <-served)
}

// relaySocket names the paired StatsD socket of the relay tests.
const relaySocket = "metrics"

// relaySockets pairs the reference and candidate sockets in dir, with the agent's as the target.
func relaySockets(dir string) map[string]protocols.Socket {
	return map[string]protocols.Socket{relaySocket: {
		Policy:    protocols.Pair,
		Protocol:  "statsd",
		Candidate: "unix:" + dir + "/candidate.sock",
		Reference: "unix:" + dir + "/reference.sock",
		Target:    protocols.Target{Address: "unix:" + dir + "/agent.sock"},
	}}
}

// relayListeners opens the reference and candidate sockets in dir.
func relayListeners(t *testing.T, dir string) protocols.Listeners {
	t.Helper()
	return protocols.Listeners{Datagrams: map[string]net.PacketConn{
		protocols.ReferenceListener(relaySocket): listen(t, dir+"/reference.sock"),
		protocols.CandidateListener(relaySocket): listen(t, dir+"/candidate.sock"),
	}}
}

// egressRuntime loads script with egress imported, and returns the egress side of a mirror with it.
func egressRuntime(t *testing.T, provider *statsd.Provider, script string) (protocols.Runtime, *proxy.SharedQuarantine) {
	t.Helper()
	config := comparison.NewConfig()
	config.ScriptsDir, config.Schema.SchemaDir = t.TempDir(), t.TempDir()
	source := `import { egress } from "spectre"; void egress;` + script
	assert.NoError(t, os.WriteFile(filepath.Join(config.ScriptsDir, "statsd.ts"), []byte(source), 0o600))
	loaded, err := comparison.New(t.Context(), config, []javascript.Binding{provider.Scripts()})
	assert.NoError(t, err)
	quarantine := proxy.NewSharedQuarantine()
	candidates := proxy.NewCandidates(proxy.NewCandidatesConfig(), model.Egress, quarantine)
	side := protocols.Side{Candidates: candidates, Quarantiner: candidates, Quarantines: candidates, Health: health.New(http.NotFoundHandler())}
	return protocols.Runtime{Schema: loaded.Schema(), Scripts: loaded, Egress: Some(side)}, quarantine
}

// awaitReady waits until handler is ready.
func awaitReady(t *testing.T, handler *health.Handler) {
	t.Helper()
	deadline := time.Now().Add(receiveTimeout)
	for wait := time.Millisecond; !handler.Ready(); wait = min(2*wait, 50*time.Millisecond) {
		assert.True(t, time.Now().Before(deadline), "not ready")
		<-time.After(wait)
	}
}
