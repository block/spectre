package mysql

import (
	"context"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/httpservice/health"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols"
	"github.com/block/spectre/internal/protocols/mysql/scripted"
	"github.com/block/spectre/internal/state"
)

func TestProviderKindsAreEgressOnly(t *testing.T) {
	assert.Equal(t, []state.Kind{{
		Direction:   model.Egress,
		Protocol:    scripted.Protocol,
		Description: "Module that sends statements to a MySQL database.",
	}}, NewProvider().Kinds())
}

func TestConfigValidateSocket(t *testing.T) {
	credentials := NewConfig()
	credentials.UpstreamUser, credentials.UpstreamPasswordFile = "spectre", "/secrets/password"
	local := protocols.Socket{Reference: "unix:/sockets/reference.sock", Candidate: "127.0.0.1:50071"}
	for name, test := range map[string]struct {
		config Config
		socket protocols.Socket
		err    string
	}{
		"Valid":           {config: credentials, socket: local},
		"NoCredentials":   {config: NewConfig(), socket: local, err: "MySQL proxy needs an upstream user and upstream password file"},
		"PublicReference": {config: credentials, socket: protocols.Socket{Reference: "0.0.0.0:50070", Candidate: local.Candidate}, err: "MySQL socket must listen on a loopback IP address or a unix socket"},
		"PublicCandidate": {config: credentials, socket: protocols.Socket{Reference: local.Reference, Candidate: "0.0.0.0:50071"}, err: "MySQL socket must listen on a loopback IP address or a unix socket"},
	} {
		t.Run(name, func(t *testing.T) {
			err := test.config.validateListens(test.socket.Reference, test.socket.Candidate)
			if test.err == "" {
				assert.NoError(t, err)
				return
			}
			assert.EqualError(t, err, test.err)
		})
	}
}

func TestProviderNewNeedsAnEgressSide(t *testing.T) {
	_, err := NewProvider().New(t.Context(), NewConfig(), protocols.Runtime{})
	assert.EqualError(t, err, "MySQL needs an egress side")
}

// A mirror that does not proxy MySQL must not stay unready waiting for it.
func TestIdleServerMarksEgressReadyAndWaitsForTheContext(t *testing.T) {
	egress := health.New(nil)
	runtime := protocols.Runtime{Egress: Some(protocols.Side{Health: egress})}
	server, err := NewProvider().New(t.Context(), NewConfig(), runtime)
	assert.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan error, 1)

	go func() { stopped <- server.Serve(ctx, protocols.Listeners{}) }()

	deadline := time.Now().Add(5 * time.Second)
	for !egress.Ready() {
		assert.True(t, time.Now().Before(deadline), "egress did not become ready")
		time.Sleep(time.Millisecond)
	}
	select {
	case <-stopped:
		t.Fatal("the idle server returned before its context ended")
	default:
	}
	cancel()
	assert.NoError(t, <-stopped)
}
