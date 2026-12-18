package socket_test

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
	"github.com/block/spectre/internal/protocols/socket"
)

// stopTimeout bounds how long a test waits for the server to stop.
const stopTimeout = 5 * time.Second

func TestProviderServesForwardedAndDiscardedSockets(t *testing.T) {
	provider := socket.NewProvider()
	assert.Equal(t, []protocols.SocketPolicy{
		{Policy: protocols.Forward, Required: []protocols.Field{protocols.TargetField}, Transport: protocols.Stream},
		{Policy: protocols.Discard, Transport: protocols.Stream},
	}, provider.SocketPolicies())
	assert.Equal(t, []protocols.Listen(nil), provider.Listens(socket.Config{}))
}

func TestServeRelaysTheCandidateToTheTarget(t *testing.T) {
	dir := shortSocketDir(t)
	echo := listen(t, "unix:"+dir+"/target.sock")
	go serveEcho(echo)
	stop := serve(t, map[string]protocols.Socket{
		"launchdarkly": {Policy: protocols.Forward, Candidate: "unix:" + dir + "/candidate.sock", Target: protocols.Target{Address: "unix:" + dir + "/target.sock"}},
	})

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
	stop := serve(t, map[string]protocols.Socket{"datadog": {Policy: protocols.Discard, Candidate: "unix:" + dir + "/traces.sock"}})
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

// serve serves sockets on their candidate listeners, and returns a function that stops the
// server and checks it stopped cleanly.
func serve(t *testing.T, sockets map[string]protocols.Socket) (stop func()) {
	t.Helper()
	server, err := socket.NewProvider().New(t.Context(), socket.Config{}, protocols.Runtime{Sockets: sockets})
	assert.NoError(t, err)
	listeners := protocols.Listeners{Streams: map[string]net.Listener{}}
	for name, socket := range sockets {
		listeners.Streams[protocols.CandidateListener(name)] = listen(t, socket.Candidate)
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
