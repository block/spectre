package socket_test

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"
	"github.com/alecthomas/kong"
	kongtoml "github.com/alecthomas/kong-toml"

	"github.com/block/spectre/internal/netaddr"
	"github.com/block/spectre/internal/protocols"
	"github.com/block/spectre/internal/protocols/socket"
)

// stopTimeout bounds how long a test waits for the server to stop.
const stopTimeout = 5 * time.Second

func TestProviderListensOnEachSocketInNameOrder(t *testing.T) {
	config := socket.NewConfig()
	config.Sockets = map[string]socket.Socket{
		"launchdarkly": {Listen: "unix:@flags.sock", Policy: socket.Forward, Target: "unix:@launchdarkly.sock"},
		"datadog":      {Listen: "127.0.0.1:9000", Policy: socket.Discard},
	}

	assert.Equal(t, []protocols.Listen{
		{Name: "datadog", Address: "127.0.0.1:9000", Transport: protocols.Stream},
		{Name: "launchdarkly", Address: "unix:@flags.sock", Transport: protocols.Stream},
	}, socket.NewProvider().Listens(config))
}

func TestConfigFileSetsEachSocketAsATable(t *testing.T) {
	file := filepath.Join(t.TempDir(), "spectre.toml")
	assert.NoError(t, os.WriteFile(file, []byte(`
[socket.launchdarkly]
listen = "unix:/spectre/candidate/launchdarkly.sock"
policy = "forward"
target = "unix:@launchdarkly.sock"

[socket.datadog]
listen = "unix:/spectre/candidate/datadog.sock"
policy = "discard"
`), 0o600))
	config := parseConfigFile(t, file)

	assert.NoError(t, config.Validate())
	assert.Equal(t, map[string]socket.Socket{
		"launchdarkly": {Listen: "unix:/spectre/candidate/launchdarkly.sock", Policy: socket.Forward, Target: "unix:@launchdarkly.sock"},
		"datadog":      {Listen: "unix:/spectre/candidate/datadog.sock", Policy: socket.Discard},
	}, config.Sockets)
}

func TestConfigFileRejectsUnknownSocketKeys(t *testing.T) {
	file := filepath.Join(t.TempDir(), "spectre.toml")
	assert.NoError(t, os.WriteFile(file, []byte(`
[socket.datadog]
listen = "unix:/spectre/candidate/datadog.sock"
policy = "discard"
upstream = "unix:@datadog.sock"
`), 0o600))
	var command struct {
		Config socket.Config `embed:""`
	}
	parser, err := kong.New(&command, kong.Configuration(kongtoml.Loader, file))
	assert.NoError(t, err)

	_, err = parser.Parse(nil)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), `unknown field "upstream"`)
}

func TestServeRelaysTheCandidateToTheTarget(t *testing.T) {
	dir := shortSocketDir(t)
	echo := listen(t, "unix:"+dir+"/target.sock")
	go serveEcho(echo)
	config := socket.NewConfig()
	config.Sockets = map[string]socket.Socket{
		"launchdarkly": {Listen: "unix:" + dir + "/candidate.sock", Policy: socket.Forward, Target: "unix:" + dir + "/target.sock"},
	}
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
	config := socket.NewConfig()
	config.Sockets = map[string]socket.Socket{"datadog": {Listen: "unix:" + dir + "/traces.sock", Policy: socket.Discard}}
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
func serve(t *testing.T, config socket.Config) (stop func()) {
	t.Helper()
	provider := socket.NewProvider()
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

// parseConfigFile parses the socket config from file, as --config does.
func parseConfigFile(t *testing.T, file string) socket.Config {
	t.Helper()
	var command struct {
		Config socket.Config `embed:""`
	}
	parser, err := kong.New(&command, kong.Configuration(kongtoml.Loader, file))
	assert.NoError(t, err)
	_, err = parser.Parse(nil)
	assert.NoError(t, err)
	return command.Config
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
