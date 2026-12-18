package sidecar_test

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"

	"github.com/block/spectre/internal/netaddr"
	"github.com/block/spectre/internal/protocols"
	"github.com/block/spectre/internal/protocols/protocolstest"
	"github.com/block/spectre/internal/protocols/sidecar"
)

// stopTimeout bounds how long a test waits for the server to stop.
const stopTimeout = 5 * time.Second

func TestProviderListensOnEveryConfiguredAddress(t *testing.T) {
	config := sidecar.NewConfig()
	config.CandidateForward = map[string]string{"unix:@z.sock": "unix:@launchdarkly.sock", "unix:@a.sock": "127.0.0.1:9000"}
	config.CandidateDiscard = []string{"unix:@traces.sock"}

	assert.Equal(t, []protocols.Listen{
		{Name: "unix:@a.sock", Address: "unix:@a.sock", Transport: protocols.Stream},
		{Name: "unix:@z.sock", Address: "unix:@z.sock", Transport: protocols.Stream},
		{Name: "unix:@traces.sock", Address: "unix:@traces.sock", Transport: protocols.Stream},
	}, sidecar.NewProvider().Listens(config))
}

func TestFlagsListenOnEachSidecarAddress(t *testing.T) {
	registry := protocols.NewRegistry()
	assert.NoError(t, registry.Register(sidecar.NewProvider()))
	protocolstest.Configure(t, registry.Plugins(),
		"--sidecar-candidate-forward=unix:/spectre/candidate/launchdarkly.sock=unix:@launchdarkly.sock",
		"--sidecar-candidate-forward=127.0.0.1:9000=127.0.0.1:8126",
		"--sidecar-candidate-discard=unix:/spectre/candidate/datadog.sock",
	)

	assert.NoError(t, registry.Validate())
	assert.Equal(t, []protocols.Listen{
		{Name: "127.0.0.1:9000", Address: "127.0.0.1:9000", Transport: protocols.Stream},
		{Name: "unix:/spectre/candidate/launchdarkly.sock", Address: "unix:/spectre/candidate/launchdarkly.sock", Transport: protocols.Stream},
		{Name: "unix:/spectre/candidate/datadog.sock", Address: "unix:/spectre/candidate/datadog.sock", Transport: protocols.Stream},
	}, registry.Listens(sidecar.Protocol))
}

func TestServeRelaysTheCandidateToTheSidecar(t *testing.T) {
	dir := shortSocketDir(t)
	echo := listen(t, "unix:"+dir+"/sidecar.sock")
	go serveEcho(echo)
	config := sidecar.NewConfig()
	config.CandidateForward = map[string]string{"unix:" + dir + "/candidate.sock": "unix:" + dir + "/sidecar.sock"}
	stop := serve(t, config)

	conn, err := net.Dial("unix", dir+"/candidate.sock")
	assert.NoError(t, err)
	_, err = conn.Write([]byte("flags?\n"))
	assert.NoError(t, err)
	reply, err := bufio.NewReader(conn).ReadString('\n')
	assert.NoError(t, err)
	assert.Equal(t, "flags?\n", reply)

	stop()
	_, err = conn.Read(make([]byte, 1))
	assert.Equal(t, io.EOF, err, "stopping closes relayed connections")
}

func TestServeAnswersDiscardedRequests(t *testing.T) {
	dir := shortSocketDir(t)
	config := sidecar.NewConfig()
	config.CandidateDiscard = []string{"unix:" + dir + "/traces.sock"}
	stop := serve(t, config)
	client := http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", dir+"/traces.sock")
		},
	}}

	response, err := client.Post("http://agent/v0.4/traces", "application/msgpack", strings.NewReader("spans"))
	assert.NoError(t, err)
	body, err := io.ReadAll(response.Body)
	assert.NoError(t, err)
	assert.NoError(t, response.Body.Close())
	assert.Equal(t, http.StatusOK, response.StatusCode)
	assert.Equal(t, "{}", string(body))
	stop()
}

// serve serves config on its listeners, and returns a function that stops the server and checks it stopped cleanly.
func serve(t *testing.T, config sidecar.Config) (stop func()) {
	t.Helper()
	provider := sidecar.NewProvider()
	server, err := provider.New(t.Context(), config, protocols.Runtime{})
	assert.NoError(t, err)
	listeners := protocols.Listeners{Streams: map[string]net.Listener{}}
	for _, open := range provider.Listens(config) {
		listeners.Streams[open.Name] = listen(t, open.Address)
	}
	ctx, cancel := context.WithCancel(t.Context())
	served := make(chan error, 1)
	go func() { served <- server.Serve(ctx, listeners) }()
	return func() {
		cancel()
		select {
		case err := <-served:
			assert.NoError(t, err)
		case <-time.After(stopTimeout):
			t.Fatal("server did not stop")
		}
	}
}

// listen opens a stream listener at address, closed when the test ends.
func listen(t *testing.T, address string) net.Listener {
	t.Helper()
	listener, err := netaddr.ParseListen(address).Listen(t.Context())
	assert.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	return listener
}

// serveEcho writes back every connection's bytes until listener closes.
func serveEcho(listener net.Listener) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		go func() {
			defer conn.Close()
			_, _ = io.Copy(conn, conn)
		}()
	}
}

func shortSocketDir(t *testing.T) string {
	t.Helper()
	// A short base path keeps unix socket names within the 104-byte OS limit.
	dir, err := os.MkdirTemp("/tmp", "spectre") //nolint:usetesting // t.TempDir's base path is too long for unix sockets.
	assert.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, os.RemoveAll(dir)) })
	return dir
}
