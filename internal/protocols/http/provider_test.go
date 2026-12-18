package http_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols"
	httpprotocol "github.com/block/spectre/internal/protocols/http"
	"github.com/block/spectre/internal/proxy"
	"github.com/block/spectre/internal/state"
)

func TestProviderServesIngressPairedAndDiscardedSockets(t *testing.T) {
	provider := httpprotocol.NewProvider()
	assert.True(t, provider.ServesIngress())
	assert.Equal(t, []protocols.SocketPolicy{{
		Policy:      protocols.Pair,
		Required:    []protocols.Field{protocols.Reference},
		Optional:    []protocols.Field{protocols.TargetField},
		TargetHosts: true,
		Transport:   protocols.Stream,
	}, {
		Policy:    protocols.Discard,
		Transport: protocols.Stream,
	}}, provider.SocketPolicies())
}

func TestProviderDescribesIngressAndEgress(t *testing.T) {
	provider := httpprotocol.NewProvider()
	assert.Equal(t, model.Protocol("http"), provider.Protocol())
	directions := []model.Direction{}
	for _, kind := range provider.Kinds() {
		directions = append(directions, kind.Direction)
	}
	assert.Equal(t, []model.Direction{model.Ingress, model.Egress}, directions)
}

func TestProviderNeedsBothSides(t *testing.T) {
	_, err := httpprotocol.NewProvider().New(t.Context(), httpprotocol.NewConfig(), protocols.Runtime{Ingress: None[protocols.Side]()})
	assert.EqualError(t, err, "HTTP needs an egress side")
}

// Without an ingress or a paired socket, both sides are ready at once and the discarded
// sockets answer the candidate.
func TestServeAnswersDiscardedRequests(t *testing.T) {
	built := newShared(t.Context(), t, newEngineConfig(t), proxy.NewCandidatesConfig(), newSpoolConfig(t))
	t.Cleanup(built.Close)
	runtime := built.runtime(None[[]state.KindNode]())
	runtime.Sockets = map[string]protocols.Socket{"datadog": {Policy: protocols.Discard, Protocol: "http", Candidate: "127.0.0.1:0"}}
	server, err := httpprotocol.NewProvider().New(t.Context(), httpprotocol.NewConfig(), runtime)
	assert.NoError(t, err)
	assert.True(t, runtime.Ingress.MustGet().Health.Ready())
	assert.True(t, runtime.Egress.MustGet().Health.Ready())
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	assert.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	served := make(chan error, 1)
	go func() {
		served <- server.Serve(ctx, protocols.Listeners{Streams: map[string]net.Listener{protocols.CandidateListener("datadog"): listener}})
	}()

	response, err := http.Post("http://"+listener.Addr().String()+"/v0.4/traces", "application/msgpack", strings.NewReader("spans"))
	assert.NoError(t, err)
	body, err := io.ReadAll(response.Body)
	assert.NoError(t, err)
	assert.NoError(t, response.Body.Close())

	assert.Equal(t, http.StatusOK, response.StatusCode)
	assert.Equal(t, "{}", string(body))
	cancel()
	select {
	case err := <-served:
		assert.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("server did not stop")
	}
}
