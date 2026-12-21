//go:build integration

package it

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"
	"go.jetify.com/typeid"

	"github.com/block/spectre/internal/engine"
	"github.com/block/spectre/internal/protocols"
	"github.com/block/spectre/internal/proxies"
)

// EventServices is where the test reports events as the reference, and receives runs as the candidate.
type EventServices struct {
	t         *testing.T
	reference string
	candidate string
}

// newEventServices is an event socket that Start opens.
func newEventServices() *EventServices {
	return &EventServices{}
}

// open opens the event listeners. The socket has no target, as the test plays both services.
func (e *EventServices) open(t *testing.T, _ *watch, listeners proxies.Listeners) proxyFlags {
	t.Helper()
	reference, candidate := openStreams(t, listeners, eventProtocol, eventSocket)
	e.t, e.reference, e.candidate = t, baseURL(reference), baseURL(candidate)
	return proxyFlags{sockets: map[string]protocols.Socket{eventSocket: {
		Policy: protocols.Pair, Protocol: eventProtocol, Reference: reference.Addr().String(), Candidate: candidate.Addr().String(),
	}}}
}

// Run is one run that the candidate receives.
type Run struct {
	RunID string `json:"run_id"`
	Type  string `json:"type"`
}

// Receive opens the candidate's stream of runs until the test ends, and returns the runs it
// receives. The stream is open once Receive returns.
func (e *EventServices) Receive() <-chan Run {
	e.t.Helper()
	request, err := http.NewRequestWithContext(e.t.Context(), http.MethodGet, e.candidate+"/events", nil)
	assert.NoError(e.t, err)
	response, err := http.DefaultClient.Do(request) //nolint:bodyclose // The stream's reader closes it.
	assert.NoError(e.t, err)
	assert.Equal(e.t, http.StatusOK, response.StatusCode)
	runs := make(chan Run, 8)
	go func() {
		defer close(runs)
		defer response.Body.Close()
		scanner := bufio.NewScanner(response.Body)
		for scanner.Scan() {
			data, ok := strings.CutPrefix(scanner.Text(), "data: ")
			if !ok {
				continue
			}
			var run Run
			if json.Unmarshal([]byte(data), &run) != nil {
				return
			}
			runs <- run
		}
	}()
	return runs
}

// Start reports the reference handling an event of eventType with a JSON payload, and returns the
// run's request ID, which a run the candidate never receives has too.
func (e *EventServices) Start(eventType, payload string) engine.RequestID {
	e.t.Helper()
	quoted, err := json.Marshal(eventType)
	assert.NoError(e.t, err)
	body := `{"kind":"handle","type":` + string(quoted) + `,"payload":` + payload + `}`
	request, err := http.NewRequestWithContext(e.t.Context(), http.MethodPost, e.reference+"/events", strings.NewReader(body))
	assert.NoError(e.t, err)
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	assert.NoError(e.t, err)
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	assert.NoError(e.t, err)
	assert.Equal(e.t, http.StatusOK, response.StatusCode, string(data))
	var shadowed struct {
		RunID string `json:"run_id"`
	}
	assert.NoError(e.t, json.Unmarshal(data, &shadowed))
	requestID, err := typeid.Parse[engine.RequestID](shadowed.RunID)
	assert.NoError(e.t, err)
	return requestID
}

// NextRun returns the next run the candidate receives.
func NextRun(t *testing.T, runs <-chan Run) Run {
	t.Helper()
	select {
	case run := <-runs:
		return run
	case <-time.After(waitTimeout):
		t.Fatal("candidate received no run")
		return Run{}
	}
}
