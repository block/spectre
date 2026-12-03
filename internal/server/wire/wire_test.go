package wire_test

import (
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"
	. "github.com/alecthomas/types/optional"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/server/wire"
	pb "github.com/block/spectre/spectrepb"
)

func TestStateRoundTrip(t *testing.T) {
	since := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name  string
		state model.State
	}{
		{name: "Healthy", state: model.State{
			Service:        "users",
			Environment:    "production",
			Revision:       "abc123",
			SpectreVersion: "v0.47.0",
			Uptime:         3 * time.Hour,
		}},
		{name: "Quarantined", state: model.State{
			Service:        "users",
			Environment:    "staging",
			Revision:       "abc123",
			SpectreVersion: "v0.47.0",
			Uptime:         time.Minute,
			Quarantines: map[model.Direction]model.Quarantine{
				model.Ingress: {Since: since, Reason: model.QuarantineReason{
					Kind:    model.QuarantineDivergent,
					Traffic: Some(model.Traffic{Direction: model.Ingress, Protocol: "fake", Route: "GET /v1/users"}),
					Node:    Some("users"),
					Differences: []model.Difference{
						{Path: "$.name", Change: model.ChangeChanged, Count: 1},
						{Path: "$.emails[*]", Change: model.ChangeMissing, Count: 2},
						{Path: "$.owner", Change: model.ChangeRetyped, Retype: Some(model.Retype{Reference: model.JSONObject, Candidate: model.JSONNull}), Count: 1},
						{Path: "$status", Change: model.ChangeChanged, Statuses: Some(model.Statuses{Reference: "200", Candidate: "500"}), Count: 1},
					},
					Truncated: true,
				}},
				model.Egress: {Since: since, Reason: model.QuarantineReason{
					Kind:   model.QuarantineCapacity,
					Detail: "candidate concurrency limit exceeded",
				}},
			},
		}},
		{name: "Called", state: model.State{
			Service:        "users",
			Environment:    "production",
			Revision:       "abc123",
			SpectreVersion: "v0.47.0",
			Uptime:         time.Hour,
			Calls:          model.Calls{Routes: map[model.Route]uint64{"GET /v1/users": 22, "POST /v1/users": 1}, Other: 3},
		}},
		{name: "Requested", state: model.State{
			Service:        "users",
			Environment:    "production",
			Revision:       "abc123",
			SpectreVersion: "v0.47.0",
			Uptime:         time.Hour,
			Requests: model.Requests{
				Ingress: map[model.Protocol]model.RouteRequests{"http": {
					Routes: map[model.Route]model.SideCounts{"GET /v1/users": {Reference: 22, Candidate: 21}},
					Other:  model.SideCounts{Reference: 2},
				}},
				Egress: map[model.Protocol]model.RouteRequests{
					"mysql": {Routes: map[model.Route]model.SideCounts{"SELECT": {Reference: 40, Candidate: 38}}},
				},
			},
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			restored, err := wire.StateFromMessage(wire.StateMessage(test.state))
			assert.NoError(t, err)
			assert.Equal(t, test.state, restored)
		})
	}
}

func TestStateFromMessageRejectsInvalid(t *testing.T) {
	quarantine := func(direction pb.Direction) *pb.Quarantine {
		return &pb.Quarantine{Direction: direction, Since: timestamppb.Now(), Kind: pb.Quarantine_KIND_UNMATCHED}
	}
	valid := func() *pb.State {
		return &pb.State{Service: "users", Environment: "production", Revision: "abc123", Uptime: durationpb.New(time.Minute)}
	}
	withoutCommit := valid()
	withoutCommit.Revision = ""
	withoutUptime := valid()
	withoutUptime.Uptime = nil
	withoutDirection := valid()
	withoutDirection.Quarantines = []*pb.Quarantine{quarantine(pb.Direction_DIRECTION_UNSPECIFIED)}
	duplicate := valid()
	duplicate.Quarantines = []*pb.Quarantine{quarantine(pb.Direction_DIRECTION_INGRESS), quarantine(pb.Direction_DIRECTION_INGRESS)}
	withoutSince := valid()
	withoutSince.Quarantines = []*pb.Quarantine{{Direction: pb.Direction_DIRECTION_INGRESS, Kind: pb.Quarantine_KIND_UNMATCHED}}
	withoutKind := valid()
	withoutKind.Quarantines = []*pb.Quarantine{{Direction: pb.Direction_DIRECTION_INGRESS, Since: timestamppb.Now()}}
	withoutRoute := valid()
	withoutRoute.Calls = &pb.Calls{Routes: map[string]uint64{"": 1}}
	requestsWithoutRoute := valid()
	requestsWithoutRoute.Requests = &pb.Requests{Egress: map[string]*pb.RouteRequests{"mysql": {Routes: map[string]*pb.SideCounts{"": {Reference: 1}}}}}
	requestsWithoutProtocol := valid()
	requestsWithoutProtocol.Requests = &pb.Requests{Egress: map[string]*pb.RouteRequests{"": {}}}
	tests := []struct {
		name  string
		state *pb.State
		err   string
	}{
		{name: "WithoutRevision", state: withoutCommit, err: "state needs a service, environment, and revision"},
		{name: "WithoutUptime", state: withoutUptime, err: "state needs an uptime"},
		{name: "UnspecifiedDirection", state: withoutDirection, err: "quarantine: unknown direction DIRECTION_UNSPECIFIED"},
		{name: "DuplicateDirection", state: duplicate, err: "state holds more than one ingress quarantine"},
		{name: "WithoutSince", state: withoutSince, err: "quarantine: quarantine needs its start time"},
		{name: "UnspecifiedKind", state: withoutKind, err: "quarantine: unknown quarantine kind KIND_UNSPECIFIED"},
		{name: "CallsWithoutRoute", state: withoutRoute, err: "call counts need a route"},
		{name: "RequestsWithoutRoute", state: requestsWithoutRoute, err: "request counts need a route"},
		{name: "RequestsWithoutProtocol", state: requestsWithoutProtocol, err: "request counts need a protocol"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := wire.StateFromMessage(test.state)
			assert.EqualError(t, err, test.err)
		})
	}
}

func TestFilterRoundTrip(t *testing.T) {
	tests := []struct {
		name   string
		filter model.DivergenceFilter
	}{
		{name: "Unset"},
		{name: "Set", filter: model.DivergenceFilter{Service: Some("users"), Environment: Some("production"), Revision: Some("abc123"), Node: Some("users")}},
		// An empty filter value is set, and matches only empty values.
		{name: "Empty", filter: model.DivergenceFilter{Node: Some("")}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.filter, wire.FilterFromMessage(wire.FilterMessage(test.filter)))
		})
	}
}

func TestFilterFromAbsentMessageMatchesEverything(t *testing.T) {
	assert.Equal(t, model.DivergenceFilter{}, wire.FilterFromMessage(nil))
}

func TestListRoundTrip(t *testing.T) {
	states := []model.State{{
		Service:        "users",
		Environment:    "production",
		Revision:       "def456",
		SpectreVersion: "v0.47.0",
		Uptime:         time.Minute,
	}}
	divergences := []model.Divergence{{
		Service:     "users",
		Environment: "production",
		Revision:    "abc123",
		Direction:   model.Egress,
		Quarantine: model.Quarantine{Since: time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC), Reason: model.QuarantineReason{
			Kind:    model.QuarantineUnmatched,
			Traffic: Some(model.Traffic{Direction: model.Egress, Protocol: "fake", Route: "POST api.example/v1/charges"}),
			Detail:  "no matching reference call",
		}},
	}}
	status := model.Status{States: states, Divergences: divergences, CallTotals: []model.CallTotal{{
		Service: "users", Environment: "production", Since: time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC), Start: model.TotalFirstReport,
		Calls: model.Calls{Other: 4}, Runs: 2,
	}}}
	restored, err := wire.ListFromResponse(wire.ListResponse(status))
	assert.NoError(t, err)
	assert.Equal(t, status, restored)
}

func TestCallTotalStartRoundTrip(t *testing.T) {
	tests := []struct {
		name    string
		start   model.TotalStart
		message pb.CallTotal_Start
	}{
		{name: "FirstReport", start: model.TotalFirstReport, message: pb.CallTotal_START_FIRST_REPORT},
		{name: "Quarantine", start: model.TotalQuarantine, message: pb.CallTotal_START_QUARANTINE},
		{name: "Clear", start: model.TotalClear, message: pb.CallTotal_START_CLEAR},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			total := model.CallTotal{
				Service: "users", Environment: "production", Start: test.start,
				Since: time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC),
			}
			message := wire.CallTotalMessage(total)
			assert.Equal(t, test.message, message.GetStart())
			restored, err := wire.CallTotalFromMessage(message)
			assert.NoError(t, err)
			assert.Equal(t, total, restored)
		})
	}
}

func TestCallTotalFromMessageRejectsInvalidStart(t *testing.T) {
	tests := []struct {
		name  string
		start pb.CallTotal_Start
	}{
		{name: "Unspecified", start: pb.CallTotal_START_UNSPECIFIED},
		{name: "Unknown", start: pb.CallTotal_Start(99)},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			message := &pb.CallTotal{
				Service: "users", Environment: "production",
				Since: timestamppb.Now(), Start: test.start,
			}
			_, err := wire.CallTotalFromMessage(message)
			assert.Error(t, err)
			assert.Contains(t, err.Error(), "unknown call total start")
		})
	}
}

func TestDivergenceFromMessageRejectsInvalid(t *testing.T) {
	valid := func() *pb.Divergence {
		return &pb.Divergence{
			Service:     "users",
			Environment: "production",
			Revision:    "abc123",
			Quarantine:  &pb.Quarantine{Direction: pb.Direction_DIRECTION_INGRESS, Since: timestamppb.Now(), Kind: pb.Quarantine_KIND_UNMATCHED},
		}
	}
	withoutCommit := valid()
	withoutCommit.Revision = ""
	withoutQuarantine := valid()
	withoutQuarantine.Quarantine = nil
	withoutDirection := valid()
	withoutDirection.Quarantine.Direction = pb.Direction_DIRECTION_UNSPECIFIED
	withoutSince := valid()
	withoutSince.Quarantine.Since = nil
	tests := []struct {
		name       string
		divergence *pb.Divergence
		err        string
	}{
		{name: "WithoutRevision", divergence: withoutCommit, err: "divergence needs a service, environment, and revision"},
		{name: "WithoutQuarantine", divergence: withoutQuarantine, err: "divergence needs a quarantine"},
		{name: "UnspecifiedDirection", divergence: withoutDirection, err: "quarantine: unknown direction DIRECTION_UNSPECIFIED"},
		{name: "WithoutSince", divergence: withoutSince, err: "quarantine: quarantine needs its start time"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := wire.DivergenceFromMessage(test.divergence)
			assert.EqualError(t, err, test.err)
		})
	}
}
