package server_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/alecthomas/assert/v2"
	"github.com/alecthomas/errors"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/block/spectre/internal/httpservice/endearly"
	"github.com/block/spectre/internal/server"
	"github.com/block/spectre/internal/server/storage"
	pb "github.com/block/spectre/spectrepb"
	"github.com/block/spectre/spectrepb/spectrepbconnect"
)

func newRPC(t *testing.T) spectrepbconnect.SpectreServiceClient {
	t.Helper()
	// ServeListener lets the server end streams early, which the stream tests rely on.
	httpServer := httptest.NewServer(endearly.New(server.NewService(storage.NewMemory(), server.ServeConfig{StateTTL: time.Hour, CallsTTL: 7 * 24 * time.Hour}).Handler()))
	t.Cleanup(httpServer.Close)
	return spectrepbconnect.NewSpectreServiceClient(connect.NewClient(connecthttp.NewTransport(httpServer.Client(), httpServer.URL)))
}

func state(environment string, uptime time.Duration, quarantines ...*pb.Quarantine) *pb.State {
	return &pb.State{
		Service:        "users",
		Environment:    environment,
		Revision:       "abc123",
		SpectreVersion: "v1.2.3",
		Uptime:         durationpb.New(uptime),
		Quarantines:    quarantines,
	}
}

// update streams requests to the server, then closes the stream and returns
// the error the server ended it with.
func update(t *testing.T, rpc spectrepbconnect.SpectreServiceClient, requests ...*pb.UpdateRequest) error {
	t.Helper()
	stream, err := rpc.Update(t.Context())
	assert.NoError(t, err)
	for _, request := range requests {
		// A send fails with io.EOF once the server has ended the stream.
		if err := stream.Send(request); err != nil && !errors.Is(err, io.EOF) {
			return err
		}
	}
	_, err = stream.CloseAndReceive()
	return err
}

func whole(state *pb.State) *pb.UpdateRequest {
	return &pb.UpdateRequest{Update: &pb.UpdateRequest_State{State: state}}
}

func quarantined(quarantine *pb.Quarantine) *pb.UpdateRequest {
	return &pb.UpdateRequest{Update: &pb.UpdateRequest_Quarantine{Quarantine: quarantine}}
}

func called(calls *pb.Calls) *pb.UpdateRequest {
	return &pb.UpdateRequest{Update: &pb.UpdateRequest_Calls{Calls: calls}}
}

func keepalive() *pb.UpdateRequest {
	return &pb.UpdateRequest{Update: &pb.UpdateRequest_Keepalive{Keepalive: &pb.Keepalive{}}}
}

// list returns what the server lists for request without uptimes, which it
// returns separately because the server advances them.
func list(t *testing.T, rpc spectrepbconnect.SpectreServiceClient, request *pb.ListDivergencesRequest) (listed *pb.ListDivergencesResponse, uptimes []time.Duration) {
	t.Helper()
	response, err := rpc.ListDivergences(t.Context(), request)
	assert.NoError(t, err)
	for _, listedState := range response.GetStates() {
		uptimes = append(uptimes, listedState.GetUptime().AsDuration())
		listedState.Uptime = nil
	}
	response.CallTotals = nil // The call-total lifecycle is tested separately.
	return response, uptimes
}

// withoutUptime returns a copy of state without its uptime, as list returns it.
func withoutUptime(state *pb.State) *pb.State {
	stripped := proto.CloneOf(state)
	stripped.Uptime = nil
	return stripped
}

func TestUpdateKeepsLatestState(t *testing.T) {
	rpc := newRPC(t)
	since := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	quarantine := &pb.Quarantine{
		Direction:   pb.Direction_DIRECTION_INGRESS,
		Since:       timestamppb.New(since),
		Kind:        pb.Quarantine_KIND_DIVERGENT,
		Traffic:     &pb.Traffic{Direction: pb.Direction_DIRECTION_INGRESS, Protocol: "http", Route: "GET /v1/users"},
		Node:        proto.String("users"),
		Differences: []*pb.Difference{{Path: "$.name", Change: pb.Difference_CHANGE_CHANGED, Count: 1}},
	}
	staging := state("staging", time.Minute)
	calls := &pb.Calls{Routes: map[string]uint64{"GET /v1/users": 22}}
	assert.NoError(t, update(t, rpc, whole(state("production", time.Hour)), keepalive(), quarantined(quarantine), called(&pb.Calls{Other: 1}), called(calls), keepalive()))
	assert.NoError(t, update(t, rpc, whole(staging)))

	production := withoutUptime(state("production", time.Hour, quarantine))
	production.Calls = nil
	divergence := &pb.Divergence{Service: "users", Environment: "production", Revision: "abc123", Quarantine: quarantine}
	tests := []struct {
		name     string
		request  *pb.ListDivergencesRequest
		expected *pb.ListDivergencesResponse
	}{
		{name: "All", request: &pb.ListDivergencesRequest{}, expected: &pb.ListDivergencesResponse{States: []*pb.State{production, withoutUptime(staging)}, Divergences: []*pb.Divergence{divergence}}},
		{name: "Environment", request: &pb.ListDivergencesRequest{Environment: proto.String("staging")}, expected: &pb.ListDivergencesResponse{States: []*pb.State{withoutUptime(staging)}}},
		{name: "Node", request: &pb.ListDivergencesRequest{Node: proto.String("users")}, expected: &pb.ListDivergencesResponse{States: []*pb.State{production}, Divergences: []*pb.Divergence{divergence}}},
		{name: "Revision", request: &pb.ListDivergencesRequest{Revision: proto.String("def456")}, expected: &pb.ListDivergencesResponse{}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			listed, _ := list(t, rpc, test.request)
			assert.True(t, proto.Equal(test.expected, listed), "%v", listed)
		})
	}

	// Later updates advance the uptime the mirror sent with its whole state.
	_, uptimes := list(t, rpc, &pb.ListDivergencesRequest{})
	assert.True(t, uptimes[0] > time.Hour && uptimes[0] < time.Hour+time.Minute, "%v", uptimes[0])
	assert.Equal(t, time.Minute, uptimes[1])
}

func TestWatchDivergencesSendsEachChangedSnapshot(t *testing.T) {
	rpc := newRPC(t)
	watch, err := rpc.WatchDivergences(t.Context(), &pb.WatchDivergencesRequest{Filter: &pb.ListDivergencesRequest{Environment: proto.String("production")}})
	assert.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, watch.Close()) })
	snapshot := receive(t, watch)
	assert.True(t, proto.Equal(&pb.ListDivergencesResponse{}, snapshot), "%v", snapshot)

	// The filter leaves staging's state out, so only production's sends a snapshot.
	assert.NoError(t, update(t, rpc, whole(state("staging", time.Minute))))
	assert.NoError(t, update(t, rpc, whole(state("production", time.Minute))))
	snapshot = receive(t, watch)
	expected := &pb.ListDivergencesResponse{States: []*pb.State{withoutUptime(state("production", time.Minute))}}
	assert.True(t, proto.Equal(expected, snapshot), "%v", snapshot)
}

// receive returns a watch's next snapshot without uptimes or call totals, as list does.
func receive(t *testing.T, watch spectrepbconnect.SpectreServiceWatchDivergencesClientStream) *pb.ListDivergencesResponse {
	t.Helper()
	response, err := watch.Receive()
	assert.NoError(t, err)
	snapshot := response.GetSnapshot()
	for _, listedState := range snapshot.GetStates() {
		listedState.Uptime = nil
	}
	snapshot.CallTotals = nil
	return snapshot
}

func TestDivergencesOutliveRestartUntilCleared(t *testing.T) {
	rpc := newRPC(t)
	quarantine := &pb.Quarantine{Direction: pb.Direction_DIRECTION_EGRESS, Since: timestamppb.Now(), Kind: pb.Quarantine_KIND_UNMATCHED}
	redeployed := state("production", time.Second)
	redeployed.Revision = "def456"
	assert.NoError(t, update(t, rpc, whole(state("production", time.Minute)), quarantined(quarantine)))
	assert.NoError(t, update(t, rpc, whole(redeployed)))
	divergence := &pb.Divergence{Service: "users", Environment: "production", Revision: "abc123", Quarantine: quarantine}
	expected := &pb.ListDivergencesResponse{States: []*pb.State{withoutUptime(redeployed)}, Divergences: []*pb.Divergence{divergence}}
	listed, _ := list(t, rpc, &pb.ListDivergencesRequest{})
	assert.True(t, proto.Equal(expected, listed), "%v", listed)

	_, err := rpc.ClearDivergences(t.Context(), &pb.ClearDivergencesRequest{Service: "users", Environment: "production"})
	assert.NoError(t, err)
	// A mirror still running reports the cleared quarantine again.
	assert.NoError(t, update(t, rpc, whole(state("production", time.Minute, quarantine))))
	assert.NoError(t, update(t, rpc, whole(redeployed)))
	listed, _ = list(t, rpc, &pb.ListDivergencesRequest{})
	assert.True(t, proto.Equal(&pb.ListDivergencesResponse{States: []*pb.State{withoutUptime(redeployed)}}, listed), "%v", listed)

	_, err = rpc.ClearDivergences(t.Context(), &pb.ClearDivergencesRequest{Service: "users"})
	assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
}

func TestUpdateRejectsInvalidStream(t *testing.T) {
	rpc := newRPC(t)
	quarantine := func(direction pb.Direction) *pb.Quarantine {
		return &pb.Quarantine{Direction: direction, Since: timestamppb.Now(), Kind: pb.Quarantine_KIND_UNMATCHED}
	}
	withoutCommit := state("production", time.Minute)
	withoutCommit.Revision = ""
	withoutUptime := state("production", time.Minute)
	withoutUptime.Uptime = nil
	withoutKind := state("production", time.Minute, quarantine(pb.Direction_DIRECTION_INGRESS))
	withoutKind.Quarantines[0].Kind = pb.Quarantine_KIND_UNSPECIFIED
	withoutTrafficDirection := state("production", time.Minute, quarantine(pb.Direction_DIRECTION_INGRESS))
	withoutTrafficDirection.Quarantines[0].Traffic = &pb.Traffic{Protocol: "http"}
	tests := []struct {
		name     string
		requests []*pb.UpdateRequest
	}{
		{name: "Empty", requests: []*pb.UpdateRequest{{}}},
		{name: "WithoutState", requests: []*pb.UpdateRequest{whole(nil)}},
		{name: "BeginsWithKeepalive", requests: []*pb.UpdateRequest{keepalive()}},
		{name: "BeginsWithQuarantine", requests: []*pb.UpdateRequest{quarantined(quarantine(pb.Direction_DIRECTION_INGRESS))}},
		{name: "BeginsWithCalls", requests: []*pb.UpdateRequest{called(&pb.Calls{Other: 1})}},
		{name: "CallsWithoutRoute", requests: []*pb.UpdateRequest{whole(state("production", time.Minute)), called(&pb.Calls{Routes: map[string]uint64{"": 1}})}},
		{name: "WithoutRevision", requests: []*pb.UpdateRequest{whole(withoutCommit)}},
		{name: "WithoutUptime", requests: []*pb.UpdateRequest{whole(withoutUptime)}},
		{name: "UnspecifiedQuarantineDirection", requests: []*pb.UpdateRequest{whole(state("production", time.Minute, quarantine(pb.Direction_DIRECTION_UNSPECIFIED)))}},
		{name: "RepeatedDirection", requests: []*pb.UpdateRequest{whole(state("production", time.Minute, quarantine(pb.Direction_DIRECTION_INGRESS), quarantine(pb.Direction_DIRECTION_INGRESS)))}},
		{name: "UnspecifiedKind", requests: []*pb.UpdateRequest{whole(withoutKind)}},
		{name: "UnspecifiedTrafficDirection", requests: []*pb.UpdateRequest{whole(withoutTrafficDirection)}},
		{name: "InvalidQuarantine", requests: []*pb.UpdateRequest{whole(state("production", time.Minute)), quarantined(quarantine(pb.Direction_DIRECTION_UNSPECIFIED))}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := update(t, rpc, test.requests...)
			assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
		})
	}
}

func TestUpdateEndsRejectedStreamWhileMirrorSends(t *testing.T) {
	rpc := newRPC(t)
	stream, err := rpc.Update(t.Context())
	assert.NoError(t, err)
	assert.NoError(t, stream.Send(whole(state("production", time.Minute))))
	assert.NoError(t, stream.Send(quarantined(&pb.Quarantine{Since: timestamppb.Now(), Kind: pb.Quarantine_KIND_UNMATCHED})))
	// A mirror only learns that the server ended its stream when a send fails.
	deadline := time.Now().Add(10 * time.Second)
	for err == nil && time.Now().Before(deadline) {
		err = stream.Send(keepalive())
		time.Sleep(time.Millisecond)
	}
	assert.IsError(t, err, io.EOF)
	_, err = stream.CloseAndReceive()
	assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
}

func TestCallTotalsSurviveRedeploysAndClearThroughAPI(t *testing.T) {
	rpc := newRPC(t)
	a, b := state("production", time.Minute), state("production", time.Minute)
	a.Run, a.Calls = "a", &pb.Calls{Other: 2}
	b.Run, b.Calls = "b", &pb.Calls{Other: 3}
	assert.NoError(t, update(t, rpc, whole(a)))
	assert.NoError(t, update(t, rpc, whole(b)))
	assert.NoError(t, update(t, rpc, whole(b)))
	check := func(count uint64, runs uint32, start pb.CallTotal_Start) {
		response, err := rpc.ListDivergences(t.Context(), &pb.ListDivergencesRequest{})
		assert.NoError(t, err)
		assert.Equal(t, 1, len(response.GetCallTotals()))
		total := response.GetCallTotals()[0]
		assert.True(t, total.GetSince() != nil)
		expected := &pb.CallTotal{Service: "users", Environment: "production", Since: total.GetSince(), Start: start, Calls: &pb.Calls{Other: count}, Runs: runs}
		assert.True(t, proto.Equal(expected, total), "%v", total)
	}
	check(5, 2, pb.CallTotal_START_FIRST_REPORT)
	_, err := rpc.ClearDivergences(t.Context(), &pb.ClearDivergencesRequest{Service: "users", Environment: "production"})
	assert.NoError(t, err)
	a.Calls.Other = 4
	assert.NoError(t, update(t, rpc, whole(a)))
	check(2, 1, pb.CallTotal_START_CLEAR)
}

// serveDenyingAll runs a SPECTRE server whose policy denies every request, and returns its base URL.
func serveDenyingAll(t *testing.T) string {
	t.Helper()
	config := server.NewServeConfig()
	config.Authz.Policy = filepath.Join(t.TempDir(), "deny.ts")
	assert.NoError(t, os.WriteFile(config.Authz.Policy, []byte(`export default (): boolean => false;`), 0o600))
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	assert.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	served := make(chan error, 1)
	go func() { served <- server.ServeListener(ctx, config, listener) }()
	t.Cleanup(func() {
		cancel()
		assert.NoError(t, <-served)
	})
	return "http://" + listener.Addr().String()
}

func TestHealthEndpointsSkipAuthorizationPolicy(t *testing.T) {
	base := serveDenyingAll(t)
	for _, test := range []struct {
		method string
		path   string
		status int
	}{
		{method: http.MethodGet, path: "/livez", status: http.StatusNoContent},
		{method: http.MethodGet, path: "/readyz", status: http.StatusNoContent},
		{method: http.MethodPost, path: spectrepbconnect.SpectreServiceListDivergencesProcedure, status: http.StatusForbidden},
	} {
		request, err := http.NewRequestWithContext(t.Context(), test.method, base+test.path, nil)
		assert.NoError(t, err)
		response, err := http.DefaultClient.Do(request)
		assert.NoError(t, err)
		assert.NoError(t, response.Body.Close())
		assert.Equal(t, test.status, response.StatusCode, test.path)
	}
}

func TestDeniedOpenStreamIsAnsweredAndEnded(t *testing.T) {
	base := serveDenyingAll(t)
	body, stream := io.Pipe()
	t.Cleanup(func() { assert.NoError(t, stream.Close()) })
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, base+spectrepbconnect.SpectreServiceUpdateProcedure, body)
	assert.NoError(t, err)
	request.Header.Set("Content-Type", "application/connect+proto")
	// The client sends nothing and never ends the stream, as a quiet mirror's update stream does not.
	// Ending the stream after a while makes a server that never answers fail the test.
	timeout := time.AfterFunc(10*time.Second, func() { assert.NoError(t, stream.CloseWithError(errors.New("no response"))) })
	t.Cleanup(func() { timeout.Stop() })
	response, err := (&http.Client{Transport: &http.Transport{}}).Do(request)
	assert.NoError(t, err)
	assert.NoError(t, response.Body.Close())
	assert.Equal(t, http.StatusForbidden, response.StatusCode)
	// The client only learns that the server ended its stream when a write fails.
	deadline := time.Now().Add(10 * time.Second)
	for err == nil && time.Now().Before(deadline) {
		_, err = stream.Write([]byte{0})
		time.Sleep(time.Millisecond)
	}
	assert.Error(t, err)
}
