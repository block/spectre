// Package wire converts between the SPECTRE service protocol and the domain
// model, so only the server's API boundary handles protocol messages.
package wire

import (
	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/block/spectre/internal/model"
	pb "github.com/block/spectre/spectrepb"
)

// StateMessage returns the message that reports state.
func StateMessage(state model.State) *pb.State {
	message := &pb.State{
		Service:        state.Service,
		Environment:    state.Environment,
		Revision:       state.Revision,
		SpectreVersion: state.SpectreVersion,
		Uptime:         durationpb.New(state.Uptime),
		Run:            state.Run,
	}
	if len(state.Calls.Routes) > 0 || state.Calls.Other > 0 {
		message.Calls = CallsMessage(state.Calls)
	}
	if !state.Requests.Equal(model.Requests{}) {
		message.Requests = RequestsMessage(state.Requests)
	}
	// Ingress first, so a state always encodes the same way.
	for _, direction := range []model.Direction{model.Ingress, model.Egress} {
		if quarantine, ok := state.Quarantines[direction]; ok {
			message.Quarantines = append(message.Quarantines, QuarantineMessage(direction, quarantine))
		}
	}
	return message
}

// StateFromMessage restores a reported state, checking that it identifies its
// mirror and holds at most one quarantine per direction.
func StateFromMessage(message *pb.State) (model.State, error) {
	if message.GetService() == "" || message.GetEnvironment() == "" || message.GetRevision() == "" {
		return model.State{}, errors.New("state needs a service, environment, and revision")
	}
	if message.GetUptime() == nil {
		return model.State{}, errors.New("state needs an uptime")
	}
	state := model.State{
		Service:        message.GetService(),
		Environment:    message.GetEnvironment(),
		Revision:       message.GetRevision(),
		SpectreVersion: message.GetSpectreVersion(),
		Uptime:         message.GetUptime().AsDuration(),
		Run:            message.GetRun(),
	}
	calls, err := CallsFromMessage(message.GetCalls())
	if err != nil {
		return model.State{}, err
	}
	state.Calls = calls
	requests, err := RequestsFromMessage(message.GetRequests())
	if err != nil {
		return model.State{}, err
	}
	state.Requests = requests
	quarantines := message.GetQuarantines()
	if len(quarantines) > 0 {
		state.Quarantines = make(map[model.Direction]model.Quarantine, len(quarantines))
	}
	for _, quarantine := range quarantines {
		direction, restored, err := QuarantineFromMessage(quarantine)
		if err != nil {
			return model.State{}, err
		}
		if _, ok := state.Quarantines[direction]; ok {
			return model.State{}, errors.Errorf("state holds more than one %s quarantine", direction)
		}
		state.Quarantines[direction] = restored
	}
	return state, nil
}

// UpdateMessage returns the message that streams update.
func UpdateMessage(update model.Update) *pb.UpdateRequest {
	switch update := update.(type) {
	case model.State:
		return &pb.UpdateRequest{Update: &pb.UpdateRequest_State{State: StateMessage(update)}}
	case model.QuarantineUpdate:
		return &pb.UpdateRequest{Update: &pb.UpdateRequest_Quarantine{Quarantine: QuarantineMessage(update.Direction, update.Quarantine)}}
	case model.Calls:
		return &pb.UpdateRequest{Update: &pb.UpdateRequest_Calls{Calls: CallsMessage(update)}}
	case model.Requests:
		return &pb.UpdateRequest{Update: &pb.UpdateRequest_Requests{Requests: RequestsMessage(update)}}
	}
	return &pb.UpdateRequest{}
}

// UpdateFromMessage restores a streamed update. A keepalive holds none.
func UpdateFromMessage(message *pb.UpdateRequest) (model.Update, error) {
	switch update := message.GetUpdate().(type) {
	case *pb.UpdateRequest_State:
		return StateFromMessage(update.State)
	case *pb.UpdateRequest_Quarantine:
		direction, quarantine, err := QuarantineFromMessage(update.Quarantine)
		if err != nil {
			return nil, err
		}
		return model.QuarantineUpdate{Direction: direction, Quarantine: quarantine}, nil
	case *pb.UpdateRequest_Calls:
		return CallsFromMessage(update.Calls)
	case *pb.UpdateRequest_Requests:
		return RequestsFromMessage(update.Requests)
	case *pb.UpdateRequest_Keepalive:
		return nil, errors.New("a keepalive holds no update")
	}
	return nil, errors.New("update holds nothing")
}

// CallsMessage returns the message that reports call counts.
func CallsMessage(calls model.Calls) *pb.Calls { //nolint:narrowdeps // The message carries every field of the counts.
	message := &pb.Calls{Other: calls.Other}
	if len(calls.Routes) > 0 {
		message.Routes = make(map[string]uint64, len(calls.Routes))
	}
	for route, count := range calls.Routes {
		message.Routes[string(route)] = count
	}
	return message
}

// CallsFromMessage restores reported call counts, checking that each names
// its route. An absent message counts no calls.
func CallsFromMessage(message *pb.Calls) (model.Calls, error) {
	calls := model.Calls{Other: message.GetOther()}
	routes := message.GetRoutes()
	if len(routes) > 0 {
		calls.Routes = make(map[model.Route]uint64, len(routes))
	}
	for route, count := range routes {
		if route == "" {
			return model.Calls{}, errors.New("call counts need a route")
		}
		calls.Routes[model.Route(route)] = count //nolint:typeboundary // protobuf map keys are plain strings
	}
	return calls, nil
}

// RequestsMessage returns the message that reports request counts.
func RequestsMessage(requests model.Requests) *pb.Requests {
	return &pb.Requests{Ingress: protocolRequestsMessage(requests.Ingress), Egress: protocolRequestsMessage(requests.Egress)}
}

func protocolRequestsMessage(protocols map[model.Protocol]model.RouteRequests) map[string]*pb.RouteRequests {
	if len(protocols) == 0 {
		return nil
	}
	message := make(map[string]*pb.RouteRequests, len(protocols))
	for protocol, requests := range protocols {
		message[string(protocol)] = routeRequestsMessage(requests)
	}
	return message
}

func routeRequestsMessage(requests model.RouteRequests) *pb.RouteRequests {
	message := &pb.RouteRequests{Other: sideCountsMessage(requests.Other)}
	if len(requests.Routes) > 0 {
		message.Routes = make(map[string]*pb.SideCounts, len(requests.Routes))
	}
	for route, counts := range requests.Routes {
		message.Routes[string(route)] = sideCountsMessage(counts)
	}
	return message
}

func sideCountsMessage(counts model.SideCounts) *pb.SideCounts {
	return &pb.SideCounts{Reference: counts.Reference, Candidate: counts.Candidate}
}

// RequestsFromMessage restores reported request counts, checking that each
// names its protocol and route. An absent message counts no requests.
func RequestsFromMessage(message *pb.Requests) (model.Requests, error) {
	ingress, err := protocolRequestsFromMessage(message.GetIngress())
	if err != nil {
		return model.Requests{}, err
	}
	egress, err := protocolRequestsFromMessage(message.GetEgress())
	if err != nil {
		return model.Requests{}, err
	}
	return model.Requests{Ingress: ingress, Egress: egress}, nil
}

func protocolRequestsFromMessage(message map[string]*pb.RouteRequests) (map[model.Protocol]model.RouteRequests, error) {
	var protocols map[model.Protocol]model.RouteRequests
	if len(message) > 0 {
		protocols = make(map[model.Protocol]model.RouteRequests, len(message))
	}
	for protocol, routes := range message {
		if protocol == "" {
			return nil, errors.New("request counts need a protocol")
		}
		requests, err := routeRequestsFromMessage(routes)
		if err != nil {
			return nil, err
		}
		protocols[model.Protocol(protocol)] = requests //nolint:typeboundary // protobuf map keys are plain strings
	}
	return protocols, nil
}

func routeRequestsFromMessage(message *pb.RouteRequests) (model.RouteRequests, error) {
	requests := model.RouteRequests{Other: sideCountsFromMessage(message.GetOther())}
	routes := message.GetRoutes()
	if len(routes) > 0 {
		requests.Routes = make(map[model.Route]model.SideCounts, len(routes))
	}
	for route, counts := range routes {
		if route == "" {
			return model.RouteRequests{}, errors.New("request counts need a route")
		}
		requests.Routes[model.Route(route)] = sideCountsFromMessage(counts) //nolint:typeboundary // protobuf map keys are plain strings
	}
	return requests, nil
}

func sideCountsFromMessage(message *pb.SideCounts) model.SideCounts {
	return model.SideCounts{Reference: message.GetReference(), Candidate: message.GetCandidate()}
}

// DivergenceMessage returns the message that reports divergence.
func DivergenceMessage(divergence model.Divergence) *pb.Divergence {
	return &pb.Divergence{
		Service:     divergence.Service,
		Environment: divergence.Environment,
		Revision:    divergence.Revision,
		Quarantine:  QuarantineMessage(divergence.Direction, divergence.Quarantine),
	}
}

// DivergenceFromMessage restores a listed divergence, checking that it
// identifies its mirror and direction.
func DivergenceFromMessage(message *pb.Divergence) (model.Divergence, error) {
	if message.GetService() == "" || message.GetEnvironment() == "" || message.GetRevision() == "" {
		return model.Divergence{}, errors.New("divergence needs a service, environment, and revision")
	}
	if message.GetQuarantine() == nil {
		return model.Divergence{}, errors.New("divergence needs a quarantine")
	}
	direction, quarantine, err := QuarantineFromMessage(message.GetQuarantine())
	if err != nil {
		return model.Divergence{}, err
	}
	return model.Divergence{
		Service:     message.GetService(),
		Environment: message.GetEnvironment(),
		Revision:    message.GetRevision(),
		Direction:   direction,
		Quarantine:  quarantine,
	}, nil
}

// ListResponse returns the protocol's list response for status.
func ListResponse(status model.Status) *pb.ListDivergencesResponse {
	response := &pb.ListDivergencesResponse{
		States:      make([]*pb.State, 0, len(status.States)),
		Divergences: make([]*pb.Divergence, 0, len(status.Divergences)),
		CallTotals:  make([]*pb.CallTotal, 0, len(status.CallTotals)),
	}
	for _, state := range status.States {
		response.States = append(response.States, StateMessage(state))
	}
	for _, divergence := range status.Divergences {
		response.Divergences = append(response.Divergences, DivergenceMessage(divergence))
	}
	for _, total := range status.CallTotals {
		response.CallTotals = append(response.CallTotals, CallTotalMessage(total))
	}
	return response
}

// ListFromResponse restores the status of a list response.
func ListFromResponse(response *pb.ListDivergencesResponse) (model.Status, error) {
	status := model.Status{
		States:      make([]model.State, 0, len(response.GetStates())),
		Divergences: make([]model.Divergence, 0, len(response.GetDivergences())),
		CallTotals:  make([]model.CallTotal, 0, len(response.GetCallTotals())),
	}
	for _, message := range response.GetStates() {
		state, err := StateFromMessage(message)
		if err != nil {
			return model.Status{}, err
		}
		status.States = append(status.States, state)
	}
	for _, message := range response.GetDivergences() {
		divergence, err := DivergenceFromMessage(message)
		if err != nil {
			return model.Status{}, err
		}
		status.Divergences = append(status.Divergences, divergence)
	}
	for _, message := range response.GetCallTotals() {
		total, err := CallTotalFromMessage(message)
		if err != nil {
			return model.Status{}, err
		}
		status.CallTotals = append(status.CallTotals, total)
	}
	return status, nil
}

// ListJSON returns status as the protocol's JSON list response.
func ListJSON(status model.Status) ([]byte, error) {
	data, err := protojson.MarshalOptions{Multiline: true}.Marshal(ListResponse(status))
	return data, errors.Wrap(err, "encode JSON")
}

// FilterMessage returns the request that lists what filter selects.
func FilterMessage(filter model.DivergenceFilter) *pb.ListDivergencesRequest {
	return &pb.ListDivergencesRequest{
		Service:     filter.Service.Ptr(),
		Environment: filter.Environment.Ptr(),
		Revision:    filter.Revision.Ptr(),
		Node:        filter.Node.Ptr(),
	}
}

// FilterFromMessage restores the filter of a list request. An absent request,
// such as a watch request's unset filter, matches everything.
func FilterFromMessage(request *pb.ListDivergencesRequest) model.DivergenceFilter {
	if request == nil { //nolint:optionalnil // Protobuf leaves an unset message field nil.
		return model.DivergenceFilter{}
	}
	// Getters hide whether an optional field is set, so presence is a nil check.
	return model.DivergenceFilter{
		Service:     From(request.GetService(), request.Service != nil),
		Environment: From(request.GetEnvironment(), request.Environment != nil),
		Revision:    From(request.GetRevision(), request.Revision != nil),
		Node:        From(request.GetNode(), request.Node != nil),
	}
}

// QuarantineMessage returns the message that reports the quarantine of the
// proxy in direction.
func QuarantineMessage(direction model.Direction, status model.Quarantine) *pb.Quarantine {
	reason := status.Reason
	message := &pb.Quarantine{
		Direction:   directionMessage(direction),
		Since:       timestamppb.New(status.Since),
		Kind:        kindMessage(reason.Kind),
		Differences: differenceMessages(reason.Differences),
		Truncated:   reason.Truncated,
		Detail:      reason.Detail,
		Node:        reason.Node.Ptr(),
	}
	if traffic, ok := reason.Traffic.Get(); ok {
		message.Traffic = &pb.Traffic{
			Direction: directionMessage(traffic.Direction),
			Protocol:  string(traffic.Protocol),
			Route:     string(traffic.Route),
		}
	}
	return message
}

// QuarantineFromMessage restores a reported quarantine and the direction of
// the proxy that holds it.
func QuarantineFromMessage(message *pb.Quarantine) (model.Direction, model.Quarantine, error) {
	direction, err := directionFromMessage(message.GetDirection())
	if err != nil {
		return "", model.Quarantine{}, errors.Wrap(err, "quarantine")
	}
	quarantine, err := quarantineFromMessage(message)
	if err != nil {
		return "", model.Quarantine{}, errors.Wrap(err, "quarantine")
	}
	return direction, quarantine, nil
}

// quarantineFromMessage restores a reported quarantine, which must say when it began.
func quarantineFromMessage(message *pb.Quarantine) (model.Quarantine, error) {
	if message.GetSince() == nil {
		return model.Quarantine{}, errors.New("quarantine needs its start time")
	}
	reason, err := reasonFromMessage(message)
	if err != nil {
		return model.Quarantine{}, err
	}
	return model.Quarantine{Reason: reason, Since: message.GetSince().AsTime()}, nil
}

// reasonFromMessage restores the reason a mirror reported. Protobuf getters
// return plain strings, so the wire format is where named types are restored.
func reasonFromMessage(message *pb.Quarantine) (model.QuarantineReason, error) {
	kind, err := kindFromMessage(message.GetKind())
	if err != nil {
		return model.QuarantineReason{}, err
	}
	differences, err := differencesFromMessages(message.GetDifferences())
	if err != nil {
		return model.QuarantineReason{}, err
	}
	reason := model.QuarantineReason{
		Kind:        kind,
		Node:        Zero(message.GetNode()),
		Differences: differences,
		Truncated:   message.GetTruncated(),
		Detail:      message.GetDetail(),
	}
	if traffic := message.GetTraffic(); traffic != nil {
		direction, err := directionFromMessage(traffic.GetDirection())
		if err != nil {
			return model.QuarantineReason{}, err
		}
		reason.Traffic = Some(model.Traffic{
			Direction: direction,
			Protocol:  model.Protocol(traffic.GetProtocol()), //nolint:typeboundary // protobuf getters return plain strings
			Route:     model.Route(traffic.GetRoute()),       //nolint:typeboundary // protobuf getters return plain strings
		})
	}
	return reason, nil
}
func differenceMessages(differences []model.Difference) []*pb.Difference {
	messages := make([]*pb.Difference, 0, len(differences))
	for _, difference := range differences {
		message := &pb.Difference{
			Path:   difference.Path,
			Change: changeMessage(difference.Change),
			Count:  uint32(max(difference.Count, 0)), //nolint:gosec // Counts are bounded by payload size.
		}
		if retype, ok := difference.Retype.Get(); ok {
			message.ReferenceType = jsonTypeMessage(retype.Reference)
			message.CandidateType = jsonTypeMessage(retype.Candidate)
		}
		if statuses, ok := difference.Statuses.Get(); ok {
			message.Statuses = &pb.Statuses{Reference: statuses.Reference, Candidate: statuses.Candidate}
		}
		messages = append(messages, message)
	}
	return messages
}

// differencesFromMessages restores reported differences. Only a retyped
// difference has types, and it must have both.
func differencesFromMessages(messages []*pb.Difference) ([]model.Difference, error) {
	var differences []model.Difference
	for _, message := range messages {
		change, err := changeFromMessage(message.GetChange())
		if err != nil {
			return nil, err
		}
		difference := model.Difference{Path: message.GetPath(), Change: change, Count: int(message.GetCount())}
		if change == model.ChangeRetyped {
			reference, err := jsonTypeFromMessage(message.GetReferenceType())
			if err != nil {
				return nil, err
			}
			candidate, err := jsonTypeFromMessage(message.GetCandidateType())
			if err != nil {
				return nil, err
			}
			difference.Retype = Some(model.Retype{Reference: reference, Candidate: candidate})
		}
		if statuses := message.GetStatuses(); statuses != nil {
			difference.Statuses = Some(model.Statuses{Reference: statuses.GetReference(), Candidate: statuses.GetCandidate()})
		}
		differences = append(differences, difference)
	}
	return differences, nil
}

func changeMessage(change model.Change) pb.Difference_Change {
	switch change {
	case model.ChangeMissing:
		return pb.Difference_CHANGE_MISSING
	case model.ChangeAdded:
		return pb.Difference_CHANGE_ADDED
	case model.ChangeChanged:
		return pb.Difference_CHANGE_CHANGED
	case model.ChangeRetyped:
		return pb.Difference_CHANGE_RETYPED
	}
	return pb.Difference_CHANGE_UNSPECIFIED
}

func changeFromMessage(change pb.Difference_Change) (model.Change, error) {
	switch change {
	case pb.Difference_CHANGE_MISSING:
		return model.ChangeMissing, nil
	case pb.Difference_CHANGE_ADDED:
		return model.ChangeAdded, nil
	case pb.Difference_CHANGE_CHANGED:
		return model.ChangeChanged, nil
	case pb.Difference_CHANGE_RETYPED:
		return model.ChangeRetyped, nil
	case pb.Difference_CHANGE_UNSPECIFIED:
	}
	return "", errors.Errorf("unknown difference change %s", change)
}

func jsonTypeMessage(jsonType model.JSONType) pb.JSONType {
	switch jsonType {
	case model.JSONNull:
		return pb.JSONType_JSON_TYPE_NULL
	case model.JSONBoolean:
		return pb.JSONType_JSON_TYPE_BOOLEAN
	case model.JSONNumber:
		return pb.JSONType_JSON_TYPE_NUMBER
	case model.JSONString:
		return pb.JSONType_JSON_TYPE_STRING
	case model.JSONObject:
		return pb.JSONType_JSON_TYPE_OBJECT
	case model.JSONList:
		return pb.JSONType_JSON_TYPE_LIST
	}
	return pb.JSONType_JSON_TYPE_UNSPECIFIED
}

func jsonTypeFromMessage(jsonType pb.JSONType) (model.JSONType, error) {
	switch jsonType {
	case pb.JSONType_JSON_TYPE_NULL:
		return model.JSONNull, nil
	case pb.JSONType_JSON_TYPE_BOOLEAN:
		return model.JSONBoolean, nil
	case pb.JSONType_JSON_TYPE_NUMBER:
		return model.JSONNumber, nil
	case pb.JSONType_JSON_TYPE_STRING:
		return model.JSONString, nil
	case pb.JSONType_JSON_TYPE_OBJECT:
		return model.JSONObject, nil
	case pb.JSONType_JSON_TYPE_LIST:
		return model.JSONList, nil
	case pb.JSONType_JSON_TYPE_UNSPECIFIED:
	}
	return "", errors.Errorf("unknown JSON type %s", jsonType)
}

func kindMessage(kind model.QuarantineKind) pb.Quarantine_Kind {
	switch kind {
	case model.QuarantineDivergent:
		return pb.Quarantine_KIND_DIVERGENT
	case model.QuarantineUnable:
		return pb.Quarantine_KIND_UNABLE
	case model.QuarantineUnmatched:
		return pb.Quarantine_KIND_UNMATCHED
	case model.QuarantineUnlisted:
		return pb.Quarantine_KIND_UNLISTED
	case model.QuarantineCapacity:
		return pb.Quarantine_KIND_CAPACITY
	case model.QuarantinePairing:
		return pb.Quarantine_KIND_PAIRING
	}
	return pb.Quarantine_KIND_UNSPECIFIED
}

func kindFromMessage(kind pb.Quarantine_Kind) (model.QuarantineKind, error) {
	switch kind {
	case pb.Quarantine_KIND_DIVERGENT:
		return model.QuarantineDivergent, nil
	case pb.Quarantine_KIND_UNABLE:
		return model.QuarantineUnable, nil
	case pb.Quarantine_KIND_UNMATCHED:
		return model.QuarantineUnmatched, nil
	case pb.Quarantine_KIND_UNLISTED:
		return model.QuarantineUnlisted, nil
	case pb.Quarantine_KIND_CAPACITY:
		return model.QuarantineCapacity, nil
	case pb.Quarantine_KIND_PAIRING:
		return model.QuarantinePairing, nil
	case pb.Quarantine_KIND_UNSPECIFIED:
	}
	return "", errors.Errorf("unknown quarantine kind %s", kind)
}

func directionMessage(direction model.Direction) pb.Direction {
	switch direction {
	case model.Ingress:
		return pb.Direction_DIRECTION_INGRESS
	case model.Egress:
		return pb.Direction_DIRECTION_EGRESS
	}
	return pb.Direction_DIRECTION_UNSPECIFIED
}

// directionFromMessage restores the direction a mirror reported.
func directionFromMessage(direction pb.Direction) (model.Direction, error) {
	switch direction {
	case pb.Direction_DIRECTION_INGRESS:
		return model.Ingress, nil
	case pb.Direction_DIRECTION_EGRESS:
		return model.Egress, nil
	case pb.Direction_DIRECTION_UNSPECIFIED:
	}
	return "", errors.Errorf("unknown direction %s", direction)
}

// CallTotalMessage converts a service environment's counting period and totals.
func CallTotalMessage(total model.CallTotal) *pb.CallTotal {
	return &pb.CallTotal{Service: total.Service, Environment: total.Environment, Since: timestamppb.New(total.Since),
		Start: startMessage(total.Start), Calls: CallsMessage(total.Calls),
		Runs: uint32(max(total.Runs, 0)), //nolint:gosec // Runs are bounded by redeployments between resets.
	}
}

// CallTotalFromMessage validates and restores a listed call total.
func CallTotalFromMessage(message *pb.CallTotal) (model.CallTotal, error) {
	if message.GetService() == "" || message.GetEnvironment() == "" || message.GetSince() == nil {
		return model.CallTotal{}, errors.New("call total needs a service, environment, and start time")
	}
	start, err := startFromMessage(message.GetStart())
	if err != nil {
		return model.CallTotal{}, err
	}
	calls, err := CallsFromMessage(message.GetCalls())
	if err != nil {
		return model.CallTotal{}, err
	}
	return model.CallTotal{Service: message.GetService(), Environment: message.GetEnvironment(), Since: message.GetSince().AsTime(), Start: start, Calls: calls, Runs: int(message.GetRuns())}, nil
}

func startMessage(start model.TotalStart) pb.CallTotal_Start {
	switch start {
	case model.TotalFirstReport:
		return pb.CallTotal_START_FIRST_REPORT
	case model.TotalQuarantine:
		return pb.CallTotal_START_QUARANTINE
	case model.TotalClear:
		return pb.CallTotal_START_CLEAR
	}
	return pb.CallTotal_START_UNSPECIFIED
}

func startFromMessage(start pb.CallTotal_Start) (model.TotalStart, error) {
	switch start {
	case pb.CallTotal_START_FIRST_REPORT:
		return model.TotalFirstReport, nil
	case pb.CallTotal_START_QUARANTINE:
		return model.TotalQuarantine, nil
	case pb.CallTotal_START_CLEAR:
		return model.TotalClear, nil
	case pb.CallTotal_START_UNSPECIFIED:
	}
	return "", errors.Errorf("unknown call total start %s", start)
}
