package http_test

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"
)

const forecastRule = `spectre.egress.http("POST weather.example/spectre.sample.v1.WeatherService/GetForecast")`

func TestMapsRequestsBeforePairing(t *testing.T) {
	var calls atomic.Int32
	upstream := newUpstream(t, func(writer http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = io.WriteString(writer, "reference")
	})
	harness := newHarness(t, upstream)
	harness.rules(t, forecastRule+`.map<GetForecastRequest, GetForecastRequest>(
  (request, side) => ({ location: side === "reference" ? request.location.toLowerCase() : request.location }),
);
`+forecastRule+`.match<GetForecastRequest>();`)
	harness.Start(t)

	send(t, harness.Reference, dependencyHost, `{"location":"LONDON"}`)
	candidate := send(t, harness.Candidate, dependencyHost, london)

	assert.Equal(t, responseView{Status: http.StatusOK, Body: "reference"}, responseView{Status: candidate.Status, Body: candidate.Body})
	assert.Equal(t, int32(1), calls.Load())
}

func TestPairsRequestsAfterNormalising(t *testing.T) {
	upstream := newUpstream(t, func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(writer, "reference")
	})
	for name, test := range map[string]struct {
		candidate string
		status    int
	}{
		"Equivalent": {candidate: `{"location":"London"}`, status: http.StatusOK},
		"Different":  {candidate: `{"location":"paris"}`, status: http.StatusBadGateway},
	} {
		t.Run(name, func(t *testing.T) {
			harness := newHarness(t, upstream)
			harness.Engine.MatchWindow = 200 * time.Millisecond
			harness.rules(t, forecastRule+`.match<GetForecastRequest>((request) => ({ location: request.location.toLowerCase() }));`)
			harness.Start(t)

			send(t, harness.Reference, dependencyHost, `{"location":"LONDON"}`)

			assert.Equal(t, test.status, send(t, harness.Candidate, dependencyHost, test.candidate).Status)
		})
	}
}

func TestComparesRequestsPairedByRoute(t *testing.T) {
	upstream := newUpstream(t, func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(writer, "reference")
	})
	for name, test := range map[string]struct {
		candidate string
		status    int
		reason    string
	}{
		"Accepted":  {candidate: `{"location":"London"}`, status: http.StatusOK},
		"Divergent": {candidate: `{"location":"paris"}`, status: http.StatusBadGateway, reason: "request differences: ~ $"},
	} {
		t.Run(name, func(t *testing.T) {
			harness := newHarness(t, upstream)
			harness.rules(t, forecastRule+`.compare<GetForecastRequest>(
  (reference, candidate) => reference.location.toLowerCase() === candidate.location.toLowerCase(),
);`)
			harness.Start(t)

			send(t, harness.Reference, dependencyHost, `{"location":"LONDON"}`)
			response := send(t, harness.Candidate, dependencyHost, test.candidate)

			assert.Equal(t, test.status, response.Status)
			if test.reason != "" {
				assert.Contains(t, harness.QuarantineReason(t), test.reason)
			}
		})
	}
}

func TestIgnoresRequestsOnBothSides(t *testing.T) {
	var calls atomic.Int32
	upstream := newUpstream(t, func(writer http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = io.WriteString(writer, "reference")
	})
	harness := newHarness(t, upstream)
	harness.Engine.MatchWindow = 50 * time.Millisecond
	harness.rules(t, forecastRule+`.ignore();`)
	harness.Start(t)

	reference := send(t, harness.Reference, dependencyHost, london)
	candidate := send(t, harness.Candidate, dependencyHost, london)

	assert.Equal(t, "reference", reference.Body)
	assert.Equal(t, http.StatusBadGateway, candidate.Status)
	assert.Contains(t, harness.QuarantineReason(t), "candidate sent a request whose rule ignores the reference's")
	assert.Equal(t, int32(1), calls.Load())
}

func TestLetsCandidateLeaveOutOptionalRequests(t *testing.T) {
	upstream := newUpstream(t, func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(writer, "reference")
	})
	harness := newHarness(t, upstream)
	harness.Engine.MatchWindow = 50 * time.Millisecond
	harness.rules(t, forecastRule+`.optional().match<GetForecastRequest>();`)
	harness.Start(t)

	send(t, harness.Reference, dependencyHost, london)

	type leftOut struct {
		Event string `json:"event"`
	}
	assert.Equal(t, 1, len(waitForRecords[leftOut](t, harness.Logs, "Candidate left out an optional reference request", 1)))
	assert.False(t, strings.Contains(harness.Logs.String(), "Candidate quarantined"))
}

// rules replaces the egress rules the harness declares.
func (h *harness) rules(t *testing.T, declarations string) {
	t.Helper()
	script := `
import * as spectre from "spectre";
import type { GetForecastRequest } from "spectre.sample.v1";
` + declarations
	assert.NoError(t, os.WriteFile(filepath.Join(h.Engine.Comparison.ScriptsDir, "egress.ts"), []byte(script), 0o600))
}
