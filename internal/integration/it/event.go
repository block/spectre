//go:build integration

package it

import (
	"net"
	"net/http"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/alecthomas/assert/v2"
	"go.jetify.com/typeid"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/block/spectre/internal/engine"
	"github.com/block/spectre/spectrepb/eventpb"
	"github.com/block/spectre/spectrepb/eventpb/eventpbconnect"
)

// EventServices is where the test reports events as the reference, and receives runs as the candidate.
type EventServices struct {
	t         *testing.T
	reference eventpbconnect.EventServiceClient
	candidate eventpbconnect.EventServiceClient
}

func newEventServices(t *testing.T, reference, candidate net.Listener) *EventServices {
	return &EventServices{t: t, reference: eventClient(reference), candidate: eventClient(candidate)}
}

func eventClient(listener net.Listener) eventpbconnect.EventServiceClient {
	return eventpbconnect.NewEventServiceClient(connect.NewClient(connecthttp.NewTransport(http.DefaultClient, baseURL(listener))))
}

// Receive opens the candidate's stream of runs until the test ends, and returns the runs it receives.
func (e *EventServices) Receive() <-chan *eventpb.ReceiveResponse {
	e.t.Helper()
	stream, err := e.candidate.Receive(e.t.Context(), &eventpb.ReceiveRequest{})
	assert.NoError(e.t, err)
	runs := make(chan *eventpb.ReceiveResponse, 8)
	go func() {
		defer close(runs)
		for {
			run, err := stream.Receive()
			if err != nil {
				return
			}
			runs <- run
		}
	}()
	return runs
}

// Start reports a start event of eventType as the reference until it is shadowed, because the
// candidate's stream may not be open yet, and returns the run's request ID.
func (e *EventServices) Start(eventType string) engine.RequestID {
	e.t.Helper()
	deadline := time.Now().Add(waitTimeout)
	for time.Now().Before(deadline) {
		response, err := e.reference.Report(e.t.Context(), &eventpb.ReportRequest{Event: &eventpb.Event{Type: eventType, Payload: structpb.NewStructValue(&structpb.Struct{})}})
		assert.NoError(e.t, err)
		if response.RunId != nil {
			requestID, err := typeid.Parse[engine.RequestID](response.GetRunId())
			assert.NoError(e.t, err)
			return requestID
		}
		time.Sleep(10 * time.Millisecond)
	}
	e.t.Fatal("start event was never shadowed")
	return engine.RequestID{}
}

// NextRun returns the next run the candidate receives.
func NextRun(t *testing.T, runs <-chan *eventpb.ReceiveResponse) *eventpb.ReceiveResponse {
	t.Helper()
	select {
	case run := <-runs:
		return run
	case <-time.After(waitTimeout):
		t.Fatal("candidate received no run")
		return nil //nolint:optionalnil // unreachable after t.Fatal
	}
}
