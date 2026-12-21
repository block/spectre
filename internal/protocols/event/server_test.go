package event_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"
	. "github.com/alecthomas/types/optional"
	"go.jetify.com/typeid"

	"github.com/block/spectre/internal/baggage"
	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/engine"
	"github.com/block/spectre/internal/httpservice/health"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols"
	"github.com/block/spectre/internal/protocols/event"
	"github.com/block/spectre/internal/protocols/event/script"
	"github.com/block/spectre/internal/proxy"
	"github.com/block/spectre/internal/state"
)

const proactSchema = `declare module "proact" {
  export interface VerifySiretWorker {
    merchant_token: string;
    legal_entity_token: string;
    merchant_exists: boolean;
  }
  export interface VerifySiretJob {
    merchantToken: string;
    legalEntityToken: string;
    merchantExists: boolean;
  }
  export interface WorkerResult {
    ok: boolean;
  }
  export interface JobResult {
    verified: boolean;
  }
  export interface Tick {
    at: string;
  }
}
`

const proactScript = `import { egress, ingress } from "spectre";
import type { JobResult, Tick, VerifySiretJob, VerifySiretWorker, WorkerResult } from "proact";

const toJob = (args: VerifySiretWorker): VerifySiretJob => ({
  merchantToken: args.merchant_token,
  legalEntityToken: args.legal_entity_token,
  merchantExists: args.merchant_exists,
});
const sameDay = (reference: Tick, candidate: Tick) => reference.at.slice(0, 10) === candidate.at.slice(0, 10);

ingress.event("VerifySiretWorker")
  .pairs("VerifySiretJob")
  .payload<VerifySiretWorker, VerifySiretJob>(toJob)
  .map<WorkerResult, JobResult>((result, side) => side === "reference" ? { verified: result.ok } : result);
ingress.event("VerifySiretWorker").match<JobResult>();
ingress.event("RefreshRates").match<Tick>();
ingress.event("CompareRates").compare<Tick>(sameDay);
ingress.event("IgnoredRates").ignore();

egress.event("VerifySiretWorker")
  .pairs("VerifySiretJob")
  .map<VerifySiretWorker, VerifySiretJob>((payload, side) => side === "reference" ? toJob(payload) : payload);
egress.event("VerifySiretWorker").match<VerifySiretJob>();
egress.event("RecordAudit").optional().match<Tick>();
egress.event("CompareAudit").compare<Tick>(sameDay);
egress.event("IgnoredAudit").ignore();
egress.event("DayAudit").match<Tick>((payload) => ({ at: payload.at.slice(0, 10) }));
`

const (
	workerArgs = `{"merchant_token":"MT1","legal_entity_token":"LE1","merchant_exists":true}`
	jobArgs    = `{"merchantToken":"MT1","legalEntityToken":"LE1","merchantExists":true}`
	tick       = `{"at":"2026-11-24T00:00:00Z"}`
	// runTimeout is long enough that no test's run expires unless it waits for that.
	runTimeout = 5 * time.Second
)

// mirror is an event server on shared machinery that the test owns, as the mirror does.
type mirror struct {
	reference         string
	candidate         string
	ingressCandidates *proxy.Candidates
	egressCandidates  *proxy.Candidates
	requests          *proxy.RequestCounter
	calls             *proxy.CallCounter
}

func newMirror(t *testing.T, nodes Option[[]state.KindNode], runTimeout time.Duration) *mirror {
	t.Helper()
	return newMirrorWith(t, proactScript, nodes, runTimeout)
}

func newMirrorWith(t *testing.T, source string, nodes Option[[]state.KindNode], runTimeout time.Duration) *mirror {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	scripts, schemaDir := t.TempDir(), t.TempDir()
	assert.NoError(t, os.WriteFile(filepath.Join(scripts, "events.ts"), []byte(source), 0o600))
	assert.NoError(t, os.WriteFile(filepath.Join(schemaDir, "proact.d.ts"), []byte(proactSchema), 0o600))
	config := engine.NewConfig()
	config.Comparison.ScriptsDir = scripts
	config.Comparison.Schema.SchemaDir = schemaDir
	config.MatchWindow = 200 * time.Millisecond
	// One ingress slot shows the candidate's run stream holds none, so its results are admitted.
	ingressConfig := proxy.NewCandidatesConfig()
	ingressConfig.CandidateMaxInFlight = 1
	quarantine := proxy.NewSharedQuarantine()
	ingressCandidates := proxy.NewCandidates(ingressConfig, model.Ingress, quarantine)
	egressCandidates := proxy.NewCandidates(proxy.NewCandidatesConfig(), model.Egress, quarantine)
	provider := event.NewProvider()
	requests, calls := proxy.NewRequestCounter(), proxy.NewCallCounter()
	pairing, err := engine.NewEngine(ctx, config, []javascript.Binding{provider.Scripts()}, ingressCandidates, egressCandidates,
		Some[engine.CallCounter](calls), Some[engine.RequestCounter](requests))
	assert.NoError(t, err)
	runtime := protocols.Runtime{
		Schema:  pairing.Schema(),
		Scripts: pairing.Scripts(),
		Ingress: Some(protocols.Side{
			Reference: pairing.IngressReference(script.Protocol), Candidate: pairing.IngressCandidate(script.Protocol),
			Bypassed: pairing.Bypassed(model.Ingress, script.Protocol), Candidates: ingressCandidates, Quarantiner: ingressCandidates,
			Health: health.New(http.NotFoundHandler()), Nodes: nodes,
		}),
		Egress: Some(protocols.Side{
			Reference: pairing.EgressReference(script.Protocol), Candidate: pairing.EgressCandidate(script.Protocol),
			Bypassed: pairing.Bypassed(model.Egress, script.Protocol), Candidates: egressCandidates, Quarantiner: egressCandidates,
			Health: health.New(http.NotFoundHandler()),
		}),
		Sockets: map[string]protocols.Socket{"events": {
			Policy: protocols.Pair, Protocol: script.Protocol, Candidate: "127.0.0.1:0", Reference: "127.0.0.1:0",
		}},
	}
	eventConfig := event.NewConfig()
	eventConfig.RunTimeout = runTimeout
	server, err := provider.New(ctx, eventConfig, runtime)
	assert.NoError(t, err)
	referenceListener, err := net.Listen("tcp", "127.0.0.1:0")
	assert.NoError(t, err)
	candidateListener, err := net.Listen("tcp", "127.0.0.1:0")
	assert.NoError(t, err)
	served := make(chan error, 1)
	go func() {
		served <- server.Serve(ctx, protocols.Listeners{Streams: map[string]net.Listener{protocols.ReferenceListener("events"): referenceListener, protocols.CandidateListener("events"): candidateListener}})
	}()
	t.Cleanup(func() {
		// Stop candidate work before the server, as the mirror does.
		ingressCandidates.Close()
		egressCandidates.Close()
		cancel()
		assert.NoError(t, <-served)
		assert.NoError(t, pairing.Shutdown(context.Background()))
	})
	return &mirror{
		reference:         "http://" + referenceListener.Addr().String(),
		candidate:         "http://" + candidateListener.Addr().String(),
		ingressCandidates: ingressCandidates,
		egressCandidates:  egressCandidates,
		requests:          requests,
		calls:             calls,
	}
}

// report is the body of POST /events.
type report struct {
	Kind       string            `json:"kind"`
	Type       string            `json:"type"`
	Payload    json.RawMessage   `json:"payload"`
	Attributes map[string]string `json:"attributes,omitzero"`
}

// run is one run the candidate receives.
type run struct {
	RunID      string            `json:"run_id"`
	Type       string            `json:"type"`
	Payload    json.RawMessage   `json:"payload"`
	Attributes map[string]string `json:"attributes,omitzero"`
}

// post sends body, with the request ID in its baggage when there is one, and returns the
// response's status and body.
func post(t *testing.T, url, body string, requestID Option[engine.RequestID]) (status int, response string) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, url, strings.NewReader(body))
	assert.NoError(t, err)
	request.Header.Set("Content-Type", "application/json")
	if id, ok := requestID.Get(); ok {
		baggage.SetRequestID(request.Header, id)
	}
	resp, err := http.DefaultClient.Do(request)
	assert.NoError(t, err)
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	assert.NoError(t, err)
	return resp.StatusCode, string(data)
}

// report posts an event to a listener's base URL.
func (m *mirror) report(t *testing.T, base string, event report, requestID Option[engine.RequestID]) (status int, response string) {
	t.Helper()
	body, err := json.Marshal(event)
	assert.NoError(t, err)
	return post(t, base+"/events", string(body), requestID)
}

// handle reports the reference handling an event, and returns its run ID.
// The candidate's open stream receives the run when it is shadowed.
func (m *mirror) handle(t *testing.T, eventType, payload string) engine.RequestID {
	t.Helper()
	status, body := m.report(t, m.reference, report{Kind: "handle", Type: eventType, Payload: json.RawMessage(payload)}, None[engine.RequestID]())
	assert.Equal(t, http.StatusOK, status, body)
	var shadowed struct {
		RunID string `json:"run_id"`
	}
	assert.NoError(t, json.Unmarshal([]byte(body), &shadowed))
	id, err := typeid.Parse[engine.RequestID](shadowed.RunID)
	assert.NoError(t, err)
	return id
}

// trigger reports a trigger in the run or request with id.
func (m *mirror) trigger(t *testing.T, base, eventType, payload string, id Option[engine.RequestID]) (status int) {
	t.Helper()
	status, _ = m.report(t, base, report{Kind: "trigger", Type: eventType, Payload: json.RawMessage(payload)}, id)
	return status
}

// result posts a side's run result.
func result(t *testing.T, base string, id engine.RequestID, body string) (status int) {
	t.Helper()
	status, _ = post(t, base+"/events/"+id.String()+"/result", body, None[engine.RequestID]())
	return status
}

// receive opens the candidate's run stream, and returns the runs it receives. The stream is
// open once this returns.
func (m *mirror) receive(t *testing.T) <-chan run {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, m.candidate+"/events", nil)
	assert.NoError(t, err)
	response, err := http.DefaultClient.Do(request)
	assert.NoError(t, err)
	assert.Equal(t, http.StatusOK, response.StatusCode)
	assert.Equal(t, "text/event-stream", response.Header.Get("Content-Type"))
	runs := make(chan run, 8)
	go func() {
		defer close(runs)
		defer response.Body.Close()
		scanner := bufio.NewScanner(response.Body)
		for scanner.Scan() {
			data, ok := strings.CutPrefix(scanner.Text(), "data: ")
			if !ok {
				continue
			}
			var received run
			if json.Unmarshal([]byte(data), &received) != nil {
				return
			}
			runs <- received
		}
	}()
	return runs
}

func next(t *testing.T, runs <-chan run) run {
	t.Helper()
	select {
	case received := <-runs:
		return received
	case <-time.After(5 * time.Second):
		t.Fatal("candidate received no run")
		return run{}
	}
}

// await calls condition with a growing delay until it holds, and fails the test after a timeout.
func await(t *testing.T, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for delay := time.Millisecond; !condition(); delay = min(2*delay, 50*time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		select {
		case <-time.After(delay):
		case <-t.Context().Done():
			t.Fatalf("test ended while waiting for %s", what)
		}
	}
}

// quarantine waits for the quarantine, which both directions share.
func (m *mirror) quarantine(t *testing.T) model.Quarantine {
	t.Helper()
	var found model.Quarantine
	await(t, "a quarantine", func() bool {
		quarantine, ok := m.ingressCandidates.QuarantineStatus().Get()
		found = quarantine
		return ok
	})
	return found
}

func (m *mirror) assertNotQuarantined(t *testing.T) {
	t.Helper()
	assert.False(t, m.ingressCandidates.QuarantineStatus().Ok())
}

// assertCompared waits until ingress has compared the results of a run of eventType, and checks
// that the comparison did not quarantine the candidate. Ingress counts a run after its comparison.
func (m *mirror) assertCompared(t *testing.T, eventType string) {
	t.Helper()
	await(t, "the run's comparison", func() bool { return m.calls.Calls().Routes[model.Route(eventType)] > 0 })
	m.assertNotQuarantined(t)
}

// probe is the event type of the unpaired triggers that assertTriggersSettled reports.
const probe = "Probe"

// assertTriggersSettled reports a trigger that nothing pairs with, which quarantines the candidate
// once the earlier triggers' match windows have passed, and checks that only it did.
func (m *mirror) assertTriggersSettled(t *testing.T, id engine.RequestID) {
	t.Helper()
	assert.Equal(t, http.StatusNoContent, m.trigger(t, m.reference, probe, tick, Some(id)))
	assert.Equal(t, model.QuarantineReason{
		Kind:    model.QuarantineUnmatched,
		Traffic: Some(model.Traffic{Direction: model.Egress, Protocol: script.Protocol, Route: probe}),
	}, m.quarantine(t).Reason, assert.Exclude[string]())
}

// assertJSON compares JSON by value, because encoding sorts object keys.
func assertJSON(t *testing.T, expected string, actual []byte) {
	t.Helper()
	var expectedValue, actualValue map[string]any
	assert.NoError(t, json.Unmarshal([]byte(expected), &expectedValue))
	assert.NoError(t, json.Unmarshal(actual, &actualValue))
	assert.Equal(t, expectedValue, actualValue)
}

func TestHandleSendsCandidateRun(t *testing.T) {
	tests := []struct {
		name     string
		event    report
		expected run
	}{
		{
			name:     "MapsPayload",
			event:    report{Kind: "handle", Type: "VerifySiretWorker", Payload: json.RawMessage(workerArgs), Attributes: map[string]string{"queue": "default"}},
			expected: run{Type: "VerifySiretJob", Payload: json.RawMessage(jobArgs), Attributes: map[string]string{"queue": "default"}},
		},
		{
			name:     "PassesUnmappedPayloadUnchanged",
			event:    report{Kind: "handle", Type: "RefreshRates", Payload: json.RawMessage(tick)},
			expected: run{Type: "RefreshRates", Payload: json.RawMessage(tick)},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			m := newMirror(t, None[[]state.KindNode](), runTimeout)
			runs := m.receive(t)
			status, body := m.report(t, m.reference, test.event, None[engine.RequestID]())
			assert.Equal(t, http.StatusOK, status, body)
			received := next(t, runs)
			assert.Equal(t, `{"run_id":"`+received.RunID+`"}`, strings.TrimSpace(body))
			// Encoding may reorder the payload's keys, so it compares by value.
			assertJSON(t, string(test.expected.Payload), received.Payload)
			received.RunID, received.Payload = "", test.expected.Payload
			assert.Equal(t, test.expected, received)
		})
	}
}

func TestHandleIsNotShadowed(t *testing.T) {
	tests := []struct {
		name string
		// stream opens the candidate's run stream first.
		stream bool
		event  report
	}{
		{name: "WithoutCandidateStream", event: report{Kind: "handle", Type: "RefreshRates", Payload: json.RawMessage(tick)}},
		{name: "UndeclaredType", stream: true, event: report{Kind: "handle", Type: "SendEmail", Payload: json.RawMessage(`{}`)}},
		{name: "TypeDeclaredOnlyForTriggers", stream: true, event: report{Kind: "handle", Type: "RecordAudit", Payload: json.RawMessage(tick)}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			m := newMirror(t, None[[]state.KindNode](), runTimeout)
			if test.stream {
				m.receive(t)
			}
			id := m.handle(t, test.event.Type, string(test.event.Payload))
			// The run's trigger passes through unpaired, and its result ends the run.
			assert.Equal(t, http.StatusNoContent, m.trigger(t, m.reference, "RecordAudit", tick, Some(id)))
			assert.Equal(t, http.StatusNoContent, result(t, m.reference, id, `{}`))
			assert.Equal(t, http.StatusNotFound, result(t, m.reference, id, `{}`))
			m.assertNotQuarantined(t)
		})
	}
}

func TestRunResultsCompare(t *testing.T) {
	tests := []struct {
		name string
		// candidateFirst posts the candidate's result before the reference's.
		candidateFirst bool
		candidate      string
		expected       Option[model.QuarantineReason]
	}{
		{name: "Equivalent", candidate: `{"verified":true}`},
		{name: "EquivalentCandidateFirst", candidateFirst: true, candidate: `{"verified":true}`},
		{
			name:      "Divergent",
			candidate: `{"verified":false}`,
			expected: Some(model.QuarantineReason{
				Kind:        model.QuarantineDivergent,
				Traffic:     Some(model.Traffic{Direction: model.Ingress, Protocol: script.Protocol, Route: "VerifySiretWorker"}),
				Differences: []model.Difference{{Change: model.ChangeChanged, Count: 1}},
			}),
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			m := newMirror(t, None[[]state.KindNode](), runTimeout)
			runs := m.receive(t)
			id := m.handle(t, "VerifySiretWorker", workerArgs)
			next(t, runs)
			if test.candidateFirst {
				assert.Equal(t, http.StatusNoContent, result(t, m.candidate, id, test.candidate))
			}
			assert.Equal(t, http.StatusNoContent, result(t, m.reference, id, `{"ok":true}`))
			if !test.candidateFirst {
				assert.Equal(t, http.StatusNoContent, result(t, m.candidate, id, test.candidate))
			}
			if expected, ok := test.expected.Get(); ok {
				assert.Equal(t, expected, m.quarantine(t).Reason, assert.Exclude[string]())
				return
			}
			m.assertCompared(t, "VerifySiretWorker")
		})
	}
}

func TestRunResultsOfOtherRules(t *testing.T) {
	tests := []struct {
		name      string
		eventType string
		payload   string
		reference string
		candidate string
		expected  Option[model.QuarantineReason]
	}{
		{
			name: "CompareAcceptsResults", eventType: "CompareRates", payload: tick,
			reference: `{"at":"2026-11-24T01:00:00Z"}`, candidate: `{"at":"2026-11-24T05:00:00Z"}`,
		},
		{
			name: "CompareRejectsResults", eventType: "CompareRates", payload: tick,
			reference: `{"at":"2026-11-24T01:00:00Z"}`, candidate: `{"at":"2026-11-25T01:00:00Z"}`,
			expected: Some(model.QuarantineReason{
				Kind:    model.QuarantineDivergent,
				Traffic: Some(model.Traffic{Direction: model.Ingress, Protocol: script.Protocol, Route: "CompareRates"}),
			}),
		},
		{name: "IgnoreDoesNotCompareResults", eventType: "IgnoredRates", payload: tick, reference: `{"ok":true}`, candidate: `{"ok":false}`},
		{name: "UndecidedResultsCompareAsMatch", eventType: "RefreshRates", payload: tick, reference: tick, candidate: tick},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			m := newMirror(t, None[[]state.KindNode](), runTimeout)
			runs := m.receive(t)
			id := m.handle(t, test.eventType, test.payload)
			assert.Equal(t, test.eventType, next(t, runs).Type)
			assert.Equal(t, http.StatusNoContent, result(t, m.reference, id, test.reference))
			assert.Equal(t, http.StatusNoContent, result(t, m.candidate, id, test.candidate))
			if expected, ok := test.expected.Get(); ok {
				assert.Equal(t, expected, m.quarantine(t).Reason, assert.Exclude[string]())
				return
			}
			m.assertCompared(t, test.eventType)
		})
	}
}

// compareScript declares only compare rules, which call script functions that nothing else needs.
const compareScript = `import { egress, ingress } from "spectre";
import type { Tick } from "proact";

const sameDay = (reference: Tick, candidate: Tick) => reference.at.slice(0, 10) === candidate.at.slice(0, 10);
ingress.event("CompareRates").compare<Tick>(sameDay);
egress.event("CompareAudit").compare<Tick>(sameDay);
`

func TestCompareRulesRunTheirFunctionsAlone(t *testing.T) {
	m := newMirrorWith(t, compareScript, None[[]state.KindNode](), runTimeout)
	runs := m.receive(t)
	id := m.handle(t, "CompareRates", tick)
	next(t, runs)
	assert.Equal(t, http.StatusNoContent, m.trigger(t, m.reference, "CompareAudit", `{"at":"2026-11-24T01:00:00Z"}`, Some(id)))
	assert.Equal(t, http.StatusNoContent, m.trigger(t, m.candidate, "CompareAudit", `{"at":"2026-11-24T05:00:00Z"}`, Some(id)))
	assert.Equal(t, http.StatusNoContent, result(t, m.reference, id, `{"at":"2026-11-24T01:00:00Z"}`))
	assert.Equal(t, http.StatusNoContent, result(t, m.candidate, id, `{"at":"2026-11-24T05:00:00Z"}`))
	m.assertCompared(t, "CompareRates")
	m.assertTriggersSettled(t, id)
}

func TestRunResultIsRejected(t *testing.T) {
	m := newMirror(t, None[[]state.KindNode](), runTimeout)
	runs := m.receive(t)
	id := m.handle(t, "RefreshRates", tick)
	next(t, runs)
	assert.Equal(t, http.StatusNoContent, result(t, m.reference, id, `{}`))
	assert.Equal(t, http.StatusConflict, result(t, m.reference, id, `{}`))
	assert.Equal(t, http.StatusNotFound, result(t, m.candidate, typeid.Must(typeid.New[engine.RequestID]()), `{}`))
	status, _ := post(t, m.candidate+"/events/not-a-run/result", `{}`, None[engine.RequestID]())
	assert.Equal(t, http.StatusBadRequest, status)
	assert.Equal(t, http.StatusBadRequest, result(t, m.candidate, id, `{`))
}

func TestRunExpires(t *testing.T) {
	t.Run("WithoutCandidateResultQuarantines", func(t *testing.T) {
		m := newMirror(t, None[[]state.KindNode](), 200*time.Millisecond)
		runs := m.receive(t)
		id := m.handle(t, "RefreshRates", tick)
		next(t, runs)
		assert.Equal(t, http.StatusNoContent, result(t, m.reference, id, `{}`))
		assert.Equal(t, model.QuarantineReason{
			Kind:    model.QuarantineUnable,
			Traffic: Some(model.Traffic{Direction: model.Ingress, Protocol: script.Protocol, Route: "RefreshRates"}),
			Detail:  "the candidate reported no result within the run timeout",
		}, m.quarantine(t).Reason)
	})
	t.Run("WithoutReferenceResultIsDropped", func(t *testing.T) {
		m := newMirror(t, None[[]state.KindNode](), 200*time.Millisecond)
		runs := m.receive(t)
		id := m.handle(t, "RefreshRates", tick)
		next(t, runs)
		assert.Equal(t, http.StatusNoContent, result(t, m.candidate, id, `{}`))
		// The next run expires after this one, and the candidate reports no result for it, so
		// the candidate is quarantined once both have expired. Only the second may have caused it.
		later := m.handle(t, "CompareRates", tick)
		next(t, runs)
		assert.Equal(t, http.StatusNoContent, result(t, m.reference, later, tick))
		assert.Equal(t, model.QuarantineReason{
			Kind:    model.QuarantineUnable,
			Traffic: Some(model.Traffic{Direction: model.Ingress, Protocol: script.Protocol, Route: "CompareRates"}),
		}, m.quarantine(t).Reason, assert.Exclude[string]())
		assert.Equal(t, http.StatusNotFound, result(t, m.reference, id, `{}`))
	})
}

func TestTriggers(t *testing.T) {
	tests := []struct {
		name string
		// trigger reports the triggers of one shadowed run.
		trigger  func(t *testing.T, m *mirror, id Option[engine.RequestID])
		expected Option[model.QuarantineReason]
	}{
		{
			name: "PairWithMappedPayload",
			trigger: func(t *testing.T, m *mirror, id Option[engine.RequestID]) {
				t.Helper()
				assert.Equal(t, http.StatusNoContent, m.trigger(t, m.reference, "VerifySiretWorker", workerArgs, id))
				assert.Equal(t, http.StatusNoContent, m.trigger(t, m.candidate, "VerifySiretJob", jobArgs, id))
			},
		},
		{
			name: "OptionalReferenceTriggerMayBeLeftOut",
			trigger: func(t *testing.T, m *mirror, id Option[engine.RequestID]) {
				t.Helper()
				assert.Equal(t, http.StatusNoContent, m.trigger(t, m.reference, "RecordAudit", tick, id))
			},
		},
		{
			name: "ReferenceTriggerOutsideRequestIsNotPaired",
			trigger: func(t *testing.T, m *mirror, _ Option[engine.RequestID]) {
				t.Helper()
				assert.Equal(t, http.StatusNoContent, m.trigger(t, m.reference, "VerifySiretWorker", workerArgs, None[engine.RequestID]()))
			},
		},
		{
			name: "CandidatePayloadDiffers",
			trigger: func(t *testing.T, m *mirror, id Option[engine.RequestID]) {
				t.Helper()
				assert.Equal(t, http.StatusNoContent, m.trigger(t, m.reference, "VerifySiretWorker", workerArgs, id))
				assert.Equal(t, http.StatusNoContent, m.trigger(t, m.candidate, "VerifySiretJob",
					`{"merchantToken":"MT1","legalEntityToken":"LE1","merchantExists":false}`, id))
			},
			expected: Some(model.QuarantineReason{
				Kind:        model.QuarantineDivergent,
				Traffic:     Some(model.Traffic{Direction: model.Egress, Protocol: script.Protocol, Route: "VerifySiretJob"}),
				Differences: []model.Difference{{Change: model.ChangeChanged, Count: 1}},
			}),
		},
		{
			name: "CandidateLeavesOutReferenceTrigger",
			trigger: func(t *testing.T, m *mirror, id Option[engine.RequestID]) {
				t.Helper()
				assert.Equal(t, http.StatusNoContent, m.trigger(t, m.reference, "VerifySiretWorker", workerArgs, id))
			},
			expected: Some(model.QuarantineReason{
				Kind:    model.QuarantineUnmatched,
				Traffic: Some(model.Traffic{Direction: model.Egress, Protocol: script.Protocol, Route: "VerifySiretJob"}),
			}),
		},
		{
			name: "CompareAcceptsPayloadsTheFunctionAccepts",
			trigger: func(t *testing.T, m *mirror, id Option[engine.RequestID]) {
				t.Helper()
				assert.Equal(t, http.StatusNoContent, m.trigger(t, m.reference, "CompareAudit", `{"at":"2026-11-24T01:00:00Z"}`, id))
				assert.Equal(t, http.StatusNoContent, m.trigger(t, m.candidate, "CompareAudit", `{"at":"2026-11-24T05:00:00Z"}`, id))
			},
		},
		{
			name: "CompareRejectsPayloadsTheFunctionRejects",
			trigger: func(t *testing.T, m *mirror, id Option[engine.RequestID]) {
				t.Helper()
				assert.Equal(t, http.StatusNoContent, m.trigger(t, m.reference, "CompareAudit", `{"at":"2026-11-24T01:00:00Z"}`, id))
				assert.Equal(t, http.StatusNoContent, m.trigger(t, m.candidate, "CompareAudit", `{"at":"2026-11-25T01:00:00Z"}`, id))
			},
			expected: Some(model.QuarantineReason{
				Kind:    model.QuarantineDivergent,
				Traffic: Some(model.Traffic{Direction: model.Egress, Protocol: script.Protocol, Route: "CompareAudit"}),
			}),
		},
		{
			name: "NormalisedPayloadsPairByWhatNormaliseReturns",
			trigger: func(t *testing.T, m *mirror, id Option[engine.RequestID]) {
				t.Helper()
				assert.Equal(t, http.StatusNoContent, m.trigger(t, m.reference, "DayAudit", `{"at":"2026-11-24T01:00:00Z"}`, id))
				assert.Equal(t, http.StatusNoContent, m.trigger(t, m.candidate, "DayAudit", `{"at":"2026-11-24T05:00:00Z"}`, id))
			},
		},
		{
			name: "UndeclaredTypesPairByPayload",
			trigger: func(t *testing.T, m *mirror, id Option[engine.RequestID]) {
				t.Helper()
				assert.Equal(t, http.StatusNoContent, m.trigger(t, m.reference, "SendEmail", `{"to":"a"}`, id))
				assert.Equal(t, http.StatusNoContent, m.trigger(t, m.candidate, "SendEmail", `{"to":"a"}`, id))
			},
		},
		{
			name: "IgnoredReferenceTriggerIsNotPaired",
			trigger: func(t *testing.T, m *mirror, id Option[engine.RequestID]) {
				t.Helper()
				assert.Equal(t, http.StatusNoContent, m.trigger(t, m.reference, "IgnoredAudit", tick, id))
			},
		},
		{
			name: "IgnoredCandidateTriggerQuarantines",
			trigger: func(t *testing.T, m *mirror, id Option[engine.RequestID]) {
				t.Helper()
				assert.Equal(t, http.StatusNoContent, m.trigger(t, m.reference, "IgnoredAudit", tick, id))
				assert.Equal(t, http.StatusNoContent, m.trigger(t, m.candidate, "IgnoredAudit", tick, id))
			},
			expected: Some(model.QuarantineReason{
				Kind:    model.QuarantineUnmatched,
				Traffic: Some(model.Traffic{Direction: model.Egress, Protocol: script.Protocol, Route: "IgnoredAudit"}),
			}),
		},
		{
			name: "CandidateTriggerOutsideRequest",
			trigger: func(t *testing.T, m *mirror, _ Option[engine.RequestID]) {
				t.Helper()
				assert.Equal(t, http.StatusConflict, m.trigger(t, m.candidate, "VerifySiretJob", jobArgs, None[engine.RequestID]()))
			},
			expected: Some(model.QuarantineReason{
				Kind:    model.QuarantinePairing,
				Traffic: Some(model.Traffic{Direction: model.Egress, Protocol: script.Protocol, Route: "VerifySiretJob"}),
			}),
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			m := newMirror(t, None[[]state.KindNode](), runTimeout)
			runs := m.receive(t)
			id := m.handle(t, "RefreshRates", tick)
			next(t, runs)
			test.trigger(t, m, Some(id))
			if expected, ok := test.expected.Get(); ok {
				assert.Equal(t, expected, m.quarantine(t).Reason, assert.Exclude[string]())
				return
			}
			m.assertTriggersSettled(t, id)
		})
	}
}

func TestCandidateHandleQuarantines(t *testing.T) {
	m := newMirror(t, None[[]state.KindNode](), runTimeout)
	status, _ := m.report(t, m.candidate, report{Kind: "handle", Type: "VerifySiretJob", Payload: json.RawMessage(jobArgs)}, None[engine.RequestID]())
	assert.Equal(t, http.StatusConflict, status)
	assert.Equal(t, model.QuarantineReason{
		Kind:    model.QuarantineUnmatched,
		Traffic: Some(model.Traffic{Direction: model.Ingress, Protocol: script.Protocol, Route: "VerifySiretJob"}),
	}, m.quarantine(t).Reason, assert.Exclude[string]())
}

func TestReportIsRejected(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{name: "UnknownKind", body: `{"kind":"start","type":"RefreshRates","payload":{}}`},
		{name: "MissingType", body: `{"kind":"handle","payload":{}}`},
		{name: "MissingPayload", body: `{"kind":"handle","type":"RefreshRates"}`},
		{name: "UnknownField", body: `{"kind":"handle","type":"RefreshRates","payload":{},"run_id":"x"}`},
		{name: "TwoValues", body: `{"kind":"handle","type":"RefreshRates","payload":{}} {}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			m := newMirror(t, None[[]state.KindNode](), runTimeout)
			status, _ := post(t, m.reference+"/events", test.body, None[engine.RequestID]())
			assert.Equal(t, http.StatusBadRequest, status)
		})
	}
}

func TestMigrationState(t *testing.T) {
	nodes := Some([]state.KindNode{
		{ID: "verify-siret", Migrated: true, Settings: state.Settings{"types": {"VerifySiretWorker": {}}}},
		{ID: "refresh-rates", Migrated: false, Settings: state.Settings{"types": {"RefreshRates": {}}}},
	})
	t.Run("MigratedTypeIsShadowed", func(t *testing.T) {
		m := newMirror(t, nodes, runTimeout)
		runs := m.receive(t)
		m.handle(t, "VerifySiretWorker", workerArgs)
		next(t, runs)
	})
	t.Run("PendingTypeIsNotShadowed", func(t *testing.T) {
		m := newMirror(t, nodes, runTimeout)
		m.receive(t)
		id := m.handle(t, "RefreshRates", tick)
		assert.Equal(t, http.StatusNoContent, m.trigger(t, m.reference, "RecordAudit", tick, Some(id)))
		m.assertNotQuarantined(t)
		// The reference's events count even though the candidate gets none of them.
		reference := func(route model.Route) map[model.Protocol]model.RouteRequests {
			return map[model.Protocol]model.RouteRequests{script.Protocol: {Routes: map[model.Route]model.SideCounts{route: {Reference: 1}}}}
		}
		assert.Equal(t, model.Requests{Ingress: reference("RefreshRates"), Egress: reference("RecordAudit")}, m.requests.Requests())
	})
	t.Run("UnlistedTypeQuarantines", func(t *testing.T) {
		m := newMirror(t, Some([]state.KindNode{}), runTimeout)
		m.receive(t)
		m.handle(t, "RefreshRates", tick)
		assert.Equal(t, model.QuarantineReason{
			Kind:    model.QuarantineUnlisted,
			Traffic: Some(model.Traffic{Direction: model.Ingress, Protocol: script.Protocol, Route: "RefreshRates"}),
			Detail:  "event type RefreshRates is in no node of the migration state",
		}, m.quarantine(t).Reason)
	})
}

func TestReferenceCannotReceive(t *testing.T) {
	m := newMirror(t, None[[]state.KindNode](), runTimeout)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, m.reference+"/events", nil)
	assert.NoError(t, err)
	response, err := http.DefaultClient.Do(request)
	assert.NoError(t, err)
	defer response.Body.Close()
	assert.Equal(t, http.StatusNotFound, response.StatusCode)
}
