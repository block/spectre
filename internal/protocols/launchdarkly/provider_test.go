package launchdarkly_test

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"

	"github.com/block/spectre/internal/protocols"
	"github.com/block/spectre/internal/protocols/launchdarkly"
)

// stopTimeout bounds how long a test waits for the server to stop, well within shutdown's own timeout.
const stopTimeout = 5 * time.Second

func TestProviderForwardsToATarget(t *testing.T) {
	assert.Equal(t, []protocols.SocketPolicy{{
		Policy:    protocols.Forward,
		Required:  []protocols.Field{protocols.TargetField},
		Transport: protocols.Stream,
	}}, launchdarkly.NewProvider().SocketPolicies())
}

func TestServeRelaysReadsAndDropsEvents(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = io.WriteString(writer, "flags")
	}))
	t.Cleanup(upstream.Close)
	for name, test := range map[string]struct {
		method string
		path   string
		status int
		body   string
		calls  int32
	}{
		"Poll":   {method: http.MethodGet, path: "/sdk/latest-all", status: http.StatusOK, body: "flags", calls: 1},
		"Events": {method: http.MethodPost, path: "/bulk", status: http.StatusAccepted},
		"Other":  {method: http.MethodPut, path: "/sdk/latest-all", status: http.StatusMethodNotAllowed, body: "SPECTRE relays only LaunchDarkly's flag reads and events\n"},
	} {
		t.Run(name, func(t *testing.T) {
			calls.Store(0)
			address, stop := serve(t, upstream.URL)
			request, err := http.NewRequestWithContext(t.Context(), test.method, "http://"+address+test.path, strings.NewReader("[]"))
			assert.NoError(t, err)

			response, err := http.DefaultClient.Do(request)
			assert.NoError(t, err)
			body, err := io.ReadAll(response.Body)
			assert.NoError(t, err)
			assert.NoError(t, response.Body.Close())

			assert.Equal(t, test.status, response.StatusCode)
			assert.Equal(t, test.body, string(body))
			assert.Equal(t, test.calls, calls.Load())
			stop()
		})
	}
}

// An open flag stream never ends by itself, so stopping must end it.
func TestServeStopsWithAnOpenFlagStream(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(writer, "event: put\ndata: {}\n\n")
		writer.(http.Flusher).Flush()
		<-request.Context().Done()
	}))
	t.Cleanup(upstream.Close)
	address, stop := serve(t, upstream.URL)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+address+"/all", nil)
	assert.NoError(t, err)
	response, err := http.DefaultClient.Do(request)
	assert.NoError(t, err)
	defer response.Body.Close()

	line, err := bufio.NewReader(response.Body).ReadString('\n')
	assert.NoError(t, err)
	assert.Equal(t, "event: put\n", line)
	stop()
}

func TestNewRejectsATargetThatIsNotAURL(t *testing.T) {
	_, err := launchdarkly.NewProvider().New(t.Context(), launchdarkly.Config{}, runtime("unix:@launchdarkly.sock"))
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "LaunchDarkly socket launchdarkly target")
}

// serve relays the candidate's socket to target, and returns its address and a function that
// stops the server and checks it stopped cleanly.
func serve(t *testing.T, target string) (address string, stop func()) {
	t.Helper()
	server, err := launchdarkly.NewProvider().New(t.Context(), launchdarkly.Config{}, runtime(target))
	assert.NoError(t, err)
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	assert.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	served := make(chan error, 1)
	listeners := protocols.Listeners{Streams: map[string]net.Listener{protocols.CandidateListener("launchdarkly"): listener}}
	go func() { served <- server.Serve(ctx, listeners) }()
	return listener.Addr().String(), func() {
		cancel()
		select {
		case err := <-served:
			assert.NoError(t, err)
		case <-time.After(stopTimeout):
			t.Fatal("server did not stop")
		}
	}
}

// runtime has the forwarded LaunchDarkly socket with target.
func runtime(target string) protocols.Runtime {
	return protocols.Runtime{Sockets: map[string]protocols.Socket{"launchdarkly": {
		Policy:    protocols.Forward,
		Protocol:  launchdarkly.Protocol,
		Candidate: "127.0.0.1:0",
		Target:    protocols.Target{Address: target},
	}}}
}
