package http_test

import (
	"testing"

	"github.com/alecthomas/assert/v2"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols"
	httpprotocol "github.com/block/spectre/internal/protocols/http"
)

func TestProviderListensOnIngress(t *testing.T) {
	config := httpprotocol.NewConfig()
	config.Listen = "127.0.0.1:1"
	assert.Equal(t, []protocols.Listen{
		{Name: "ingress", Address: "127.0.0.1:1", Transport: protocols.Stream},
	}, httpprotocol.NewProvider().Listens(config))
}

func TestProviderServesPairedSockets(t *testing.T) {
	assert.Equal(t, []protocols.Policy{protocols.Pair}, httpprotocol.NewProvider().Policies())
}

func TestProviderPairsOneSocket(t *testing.T) {
	paired := protocols.Socket{Policy: protocols.Pair, Reference: "127.0.0.1:2", Candidate: "127.0.0.1:3"}
	runtime := protocols.Runtime{
		Ingress: Some(protocols.Side{}),
		Egress:  Some(protocols.Side{}),
		Sockets: map[string]protocols.Socket{"users": paired, "billing": paired},
	}
	_, err := httpprotocol.NewProvider().New(t.Context(), httpprotocol.NewConfig(), runtime)
	assert.EqualError(t, err, "HTTP pairs one socket, but sockets billing, users have policy pair")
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
	assert.EqualError(t, err, "HTTP needs an ingress side and an egress side")
}
