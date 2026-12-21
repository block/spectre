package statsd

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/comparison"
	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/comparison/rules"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols/statsd/metric"
	"github.com/block/spectre/internal/protocols/statsd/scripted"
	"github.com/block/spectre/internal/proxy"
)

// feeplansScript maps the Java candidate's framework metrics onto the Ruby reference's.
const feeplansScript = `
	egress.statsd("jvm.**").ignore();
	egress.statsd("framework.actions.service_api.response_codes").tag("code", (code) => code !== undefined && code.endsWith("s")).ignore();
	egress.statsd("framework.actions.service_api.response_codes").map((m) => ({ name: "http.responses", tags: { endpoint: m.tags.api, code: m.tags.code } }));
	egress.statsd("framework.http.response_codes").map((m, side) => side === "reference"
		? { name: "http.responses", tags: { endpoint: m.tags.controller + "#" + m.tags.action, code: m.tags.code } }
		: { name: "ignored.response_codes" });
	egress.statsd("ignored.**").ignore();
	egress.statsd("framework.actions.*.*.response_times").map((m) => ({ name: "http.latency", tags: { endpoint: m.name.split(".")[3] } }));
	egress.statsd("http.responses").compare({ total: { upper: 0.1, lower: 0.1 } });
	egress.statsd("http.latency").compare({ count: { upper: 0.1, lower: 0.1 }, p95: { upper: 0.2, lower: 1 } });
	egress.statsd("queue.depth").compare({ mean: {} });
`

func TestResolverMapsComparesAndIgnores(t *testing.T) {
	resolve := newTestResolver(t)
	for name, test := range map[string]struct {
		side     model.Side
		series   metric.Series
		outcome  outcome
		resolved string
	}{
		"Ignored":         {side: model.Candidate, series: series("jvm.gc.pause", metric.Timer, map[string]string{}), outcome: ignored, resolved: "jvm.gc.pause"},
		"IgnoredByTag":    {side: model.Candidate, series: series("framework.actions.service_api.response_codes", metric.Counter, map[string]string{"code": "200s"}), outcome: ignored, resolved: "framework.actions.service_api.response_codes{code:200s}"},
		"MappedCandidate": {side: model.Candidate, series: series("framework.actions.service_api.response_codes", metric.Counter, map[string]string{"api": "fees#show", "code": "200"}), outcome: compared, resolved: "http.responses{code:200,endpoint:fees#show}"},
		"MappedReference": {side: model.Reference, series: series("framework.http.response_codes", metric.Counter, map[string]string{"controller": "fees", "action": "show", "code": "200"}), outcome: compared, resolved: "http.responses{code:200,endpoint:fees#show}"},
		"IgnoredBySide":   {side: model.Candidate, series: series("framework.http.response_codes", metric.Counter, map[string]string{}), outcome: ignored, resolved: "ignored.response_codes"},
		"MappedByName":    {side: model.Candidate, series: series("framework.actions.Fees.show.response_times", metric.Distribution, map[string]string{}), outcome: compared, resolved: "http.latency{endpoint:show}"},
		"Matched":         {side: model.Reference, series: series("ruby.gc.count", metric.Gauge, map[string]string{}), outcome: compared, resolved: "ruby.gc.count"},
	} {
		t.Run(name, func(t *testing.T) {
			resolutions, fresh, err := resolve.resolve(t.Context(), test.side, []metric.Series{test.series})
			assert.NoError(t, err)
			assert.Equal(t, []int{0}, fresh)
			assert.Equal(t, test.outcome, resolutions[0].outcome)
			assert.Equal(t, test.resolved, resolutions[0].series.String())

			_, fresh, err = resolve.resolve(t.Context(), test.side, []metric.Series{test.series})
			assert.NoError(t, err)
			assert.Equal(t, 0, len(fresh))
		})
	}
}

func TestResolverRejectsATagFunctionThatReturnsANonBoolean(t *testing.T) {
	resolve := newScriptResolver(t, `egress.statsd("http.**").tag("code", ((code: string | undefined) => code) as never).ignore();`)
	_, _, err := resolve.resolve(t.Context(), model.Reference, []metric.Series{series("http.responses", metric.Counter, map[string]string{"code": "200"})})
	assert.EqualError(t, err, "StatsD rules for http.responses{code:200}: StatsD tag function returned a value that is not a boolean")
}

func TestResolverRejectsAMapWithANonFiniteScale(t *testing.T) {
	resolve := newScriptResolver(t, `egress.statsd("http.**").map((m) => ({ name: m.name, scale: Infinity }));`)
	_, _, err := resolve.resolve(t.Context(), model.Reference, []metric.Series{series("http.latency", metric.Timer, map[string]string{})})
	assert.EqualError(t, err, "StatsD rules for http.latency: map function: must return a finite scale")
}

func TestResolverRejectsAMapThatReturnsNothing(t *testing.T) {
	resolve := newScriptResolver(t, `egress.statsd("http.**").map(() => undefined as never);`)
	_, _, err := resolve.resolve(t.Context(), model.Reference, []metric.Series{series("http.latency", metric.Timer, map[string]string{})})
	assert.EqualError(t, err, "StatsD rules for http.latency: map function: must return a metric; ignore() drops series")
}

func TestResolverResolvesMatchOptionalAndCompareFunctions(t *testing.T) {
	resolve := newScriptResolver(t, `
		egress.statsd("exact").match();
		egress.statsd("pooled.*").match((m) => ({ name: "pooled" }));
		egress.statsd("retries").optional().compare({ total: { upper: 0.1 } });
		egress.statsd("checked").compare((reference, candidate) => true);
	`)
	for name, test := range map[string]struct {
		series   metric.Series
		expected resolution
	}{
		"Match":      {series: series("exact", metric.Counter, nil), expected: resolution{outcome: compared, series: series("exact", metric.Counter, nil), scale: 1, comparison: scripted.Exact()}},
		"Normalised": {series: series("pooled.a", metric.Counter, nil), expected: resolution{outcome: compared, series: series("pooled", metric.Counter, nil), scale: 1, comparison: scripted.Exact()}},
		"Optional": {series: series("retries", metric.Counter, nil), expected: resolution{outcome: compared, series: series("retries", metric.Counter, nil), scale: 1, optional: true,
			comparison: scripted.Comparison{Checks: []scripted.Check{{Statistic: metric.Total, Tolerance: scripted.Tolerance{Upper: 0.1}}}}}},
		"Function":  {series: series("checked", metric.Counter, nil), expected: resolution{outcome: compared, series: series("checked", metric.Counter, nil), scale: 1, comparison: scripted.Exact(), function: Some(0)}},
		"Undecided": {series: series("other", metric.Counter, nil), expected: resolution{outcome: compared, series: series("other", metric.Counter, nil), scale: 1, comparison: scripted.Exact()}},
	} {
		t.Run(name, func(t *testing.T) {
			resolutions, _, err := resolve.resolve(t.Context(), model.Candidate, []metric.Series{test.series})
			assert.NoError(t, err)
			assert.Equal(t, []resolution{test.expected}, resolutions)
		})
	}
}

func TestWindowVerdicts(t *testing.T) {
	responses := resolution{outcome: compared, series: series("http.responses", metric.Counter, map[string]string{"code": "200", "endpoint": "fees#show"}), scale: 1,
		comparison: scripted.Comparison{Checks: []scripted.Check{{Statistic: metric.Total, Tolerance: scripted.Tolerance{Upper: 0.1, Lower: 0.1}}}}}
	latencyComparison := scripted.Comparison{Checks: []scripted.Check{
		{Statistic: metric.Count, Tolerance: scripted.Tolerance{Upper: 0.5, Lower: 0.5}},
		{Statistic: metric.P95, Tolerance: scripted.Tolerance{Upper: 0.2, Lower: 1}},
	}}
	latency := resolution{outcome: compared, series: series("http.latency", metric.Timer, map[string]string{}), scale: 1, comparison: latencyComparison}
	wholeMilliseconds := resolution{outcome: compared, series: series("http.latency", metric.Timer, map[string]string{}), scale: 1,
		comparison: scripted.Comparison{Checks: []scripted.Check{{Statistic: metric.P95, Tolerance: scripted.Tolerance{Upper: 0.2, Lower: 0.2, Slack: 1}}}}}
	enlarged := resolution{outcome: compared, series: series("http.latency", metric.Timer, map[string]string{}), scale: 1e10, comparison: latencyComparison}
	latencyAsCounter := resolution{outcome: compared, series: series("http.latency", metric.Counter, map[string]string{}), scale: 1, comparison: latencyComparison}
	depth := resolution{outcome: compared, series: series("queue.depth", metric.Gauge, map[string]string{}), scale: 1,
		comparison: scripted.Comparison{Checks: []scripted.Check{{Statistic: metric.Mean, Tolerance: scripted.Tolerance{}}}}}
	exact := resolution{outcome: compared, series: series("queue.exact", metric.Gauge, map[string]string{}), scale: 1, comparison: scripted.Exact()}
	optionalExact := resolution{outcome: compared, series: series("queue.exact", metric.Gauge, map[string]string{}), scale: 1, optional: true, comparison: scripted.Exact()}
	optional := resolution{outcome: compared, series: series("http.retries", metric.Counter, map[string]string{}), scale: 1,
		comparison: scripted.Comparison{Checks: []scripted.Check{{Statistic: metric.Total, Tolerance: scripted.Tolerance{Upper: 0.1, Lower: 1}}}}}
	changed := func(statistics ...metric.Statistic) []model.Difference {
		differences := []model.Difference{}
		for _, statistic := range statistics {
			differences = append(differences, model.Difference{Path: string(statistic), Change: model.ChangeChanged, Count: 1})
		}
		return differences
	}
	for name, test := range map[string]struct {
		resolved    resolution
		reference   []string
		candidate   []string
		minimum     float64
		kind        model.QuarantineKind
		differences []model.Difference
		detail      string
	}{
		"WithinTolerance":    {resolved: responses, reference: []string{"r:10|c"}, candidate: []string{"r:9|c"}},
		"SampleRateCounted":  {resolved: responses, reference: []string{"r:10|c"}, candidate: []string{"r:5|c|@0.5"}},
		"CandidateLeftOut":   {resolved: responses, reference: []string{"r:10|c"}, kind: model.QuarantineUnmatched, detail: "candidate left out counter http.responses{code,endpoint} that the reference sent: running total below the 10% lower bound"},
		"LeftOutWithinLower": {resolved: optional, reference: []string{"r:3|c"}},
		"CandidateExtra":     {resolved: responses, candidate: []string{"r:3|c"}, kind: model.QuarantineUnmatched, detail: "candidate sent counter http.responses{code,endpoint} that the reference did not: running total above the 10% upper bound"},
		"Divergent":          {resolved: responses, reference: []string{"r:20|c"}, candidate: []string{"r:10|c"}, kind: model.QuarantineDivergent, differences: changed(metric.Total), detail: "counter http.responses{code,endpoint}: running total below the 10% lower bound"},
		"BelowMinimumTotal":  {resolved: responses, reference: []string{"r:20|c"}, candidate: []string{"r:10|c"}, minimum: 50},
		"FasterCandidate":    {resolved: latency, reference: []string{"r:100:100|ms"}, candidate: []string{"r:10:10|ms"}},
		"SlowerCandidate":    {resolved: latency, reference: []string{"r:100:100|ms"}, candidate: []string{"r:200:200|ms"}, kind: model.QuarantineDivergent, differences: changed(metric.P95), detail: "distribution http.latency: p95 above the 20% upper bound"},
		"FewerSamples":       {resolved: latency, reference: []string{"r:1:1:1:1|ms"}, candidate: []string{"r:1|ms"}, kind: model.QuarantineDivergent, differences: changed(metric.Count), detail: "distribution http.latency: running count below the 50% lower bound"},
		"FewerAndSlower":     {resolved: latency, reference: []string{"r:1:1:1:1|ms"}, candidate: []string{"r:5|ms"}, kind: model.QuarantineDivergent, differences: changed(metric.Count, metric.P95), detail: "distribution http.latency: running count below the 50% lower bound, p95 above the 20% upper bound"},
		"WithinSlack":        {resolved: wholeMilliseconds, reference: []string{"r:0:1:1|ms"}, candidate: []string{"r:0:0:0|ms"}},
		"BeyondSlack":        {resolved: wholeMilliseconds, reference: []string{"r:1:1:1|ms"}, candidate: []string{"r:3:3:3|ms"}, kind: model.QuarantineDivergent, differences: changed(metric.P95), detail: "distribution http.latency: p95 above the 20% upper bound with 1 of slack"},
		"TooLargeForSketch":  {resolved: enlarged, reference: []string{"r:1e300|ms"}, candidate: []string{"r:1|ms"}, kind: model.QuarantineUnable, detail: "distribution http.latency has a scaled value too large to take percentiles of"},
		"StatisticNotOfType": {resolved: latencyAsCounter, reference: []string{"r:1|c"}, candidate: []string{"r:1|c"}, kind: model.QuarantineUnable, detail: "the StatsD rule compares count and p95, which counter http.latency does not have"},
		"GaugeMissing":       {resolved: depth, reference: []string{"r:3|g"}, kind: model.QuarantineUnmatched, detail: "candidate left out gauge queue.depth that the reference sent"},
		"GaugeDiffers":       {resolved: depth, reference: []string{"r:3|g"}, candidate: []string{"r:4|g"}, kind: model.QuarantineDivergent, differences: changed(metric.Mean), detail: "gauge queue.depth: mean above the 0% upper bound"},
		"ExactEqual":         {resolved: exact, reference: []string{"r:3|g"}, candidate: []string{"r:3|g"}},
		"ExactDiffers":       {resolved: exact, reference: []string{"r:3|g"}, candidate: []string{"r:4|g"}, kind: model.QuarantineDivergent, differences: changed(metric.Mean), detail: "gauge queue.exact: mean above the 0% upper bound"},
		"ExactLeftOut":       {resolved: exact, reference: []string{"r:3|g"}, kind: model.QuarantineUnmatched, detail: "candidate left out gauge queue.exact that the reference sent"},
		"OptionalLeftOut":    {resolved: optionalExact, reference: []string{"r:3|g"}},
		"OptionalExtra":      {resolved: optionalExact, candidate: []string{"r:3|g"}, kind: model.QuarantineUnmatched, detail: "candidate sent gauge queue.exact that the reference did not"},
	} {
		t.Run(name, func(t *testing.T) {
			start := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
			indexes, err := newSketchMapping()
			assert.NoError(t, err)
			counted := newWindow(start, indexes)
			for side, datagrams := range map[model.Side][]string{model.Reference: test.reference, model.Candidate: test.candidate} {
				for _, datagram := range datagrams {
					samples, err := metric.Parse([]byte(datagram))
					assert.NoError(t, err)
					counted.add(side, samples[0], test.resolved)
				}
			}
			reason, failed := None[model.QuarantineReason]().Get()
			for _, judged := range counted.judge(newRunningTotals(), test.minimum, None[rules.Callbacks]()) {
				if reason, failed = judged.reason.Get(); failed {
					break
				}
			}
			if test.kind == "" {
				assert.False(t, failed, reason.Detail)
				return
			}
			assert.True(t, failed)
			assert.Equal(t, model.QuarantineReason{
				Kind:        test.kind,
				Traffic:     Some(model.Traffic{Direction: model.Egress, Protocol: scripted.Protocol, Route: test.resolved.series.Route()}),
				Differences: test.differences,
				Detail:      test.detail,
			}, reason)
		})
	}
}

// Windows before the candidate's first compared metric are dropped, so a candidate that is still
// starting is not quarantined, and later windows are judged once they settle.
func TestComparatorJudgesSettledWindowsAfterTheCandidateStarts(t *testing.T) {
	quarantines := &recordingQuarantiner{}
	config := NewConfig()
	config.Window, config.Settle = time.Minute, 10*time.Second
	config.FailingWindows, config.MinTotal = 1, 0
	compare, err := newComparator(t.Context(), config, newTestResolver(t), quarantines, proxy.NewCandidates(proxy.NewCandidatesConfig(), model.Egress, proxy.NewSharedQuarantine()))
	assert.NoError(t, err)
	origin := compare.origin
	at := func(offset time.Duration) time.Time { return origin.Add(offset) }
	reference := "framework.http.response_codes:10|c|#controller:fees,action:show,code:200"
	candidate := "framework.actions.service_api.response_codes:10|c|#api:fees#show,code:200"

	compare.add(t.Context(), observation{side: model.Reference, at: at(time.Second), datagram: []byte(reference)})
	compare.add(t.Context(), observation{side: model.Candidate, at: at(50 * time.Second), datagram: []byte(candidate)})
	compare.add(t.Context(), observation{side: model.Reference, at: at(61 * time.Second), datagram: []byte(reference)})
	compare.add(t.Context(), observation{side: model.Candidate, at: at(62 * time.Second), datagram: []byte(candidate)})
	compare.add(t.Context(), observation{side: model.Reference, at: at(121 * time.Second), datagram: []byte(reference)})

	compare.judge(t.Context(), at(130*time.Second))
	assert.Equal(t, 0, len(quarantines.reasons))
	compare.judge(t.Context(), at(190*time.Second))
	assert.Equal(t, 1, len(quarantines.reasons))
	assert.Equal(t, model.QuarantineDivergent, quarantines.reasons[0].Kind)
	assert.Contains(t, quarantines.reasons[0].Detail, "running total below the 10% lower bound, in the 1m0s window from "+at(2*time.Minute).UTC().Format(time.TimeOnly))
}

// Totals are compared since comparison started, so a candidate that falls behind in one
// window and catches up in the next matches, once the totals are large enough to compare.
func TestComparatorComparesRunningTotals(t *testing.T) {
	quarantines := &recordingQuarantiner{}
	config := NewConfig()
	config.Window, config.Settle, config.CandidateStartupTimeout = time.Minute, 0, 0
	config.FailingWindows, config.MinTotal = 1, 15
	compare, err := newComparator(t.Context(), config, newTestResolver(t), quarantines, proxy.NewCandidates(proxy.NewCandidatesConfig(), model.Egress, proxy.NewSharedQuarantine()))
	assert.NoError(t, err)
	send := func(minute int, reference, candidate int) {
		at := compare.origin.Add(time.Duration(minute)*time.Minute + time.Second)
		compare.add(t.Context(), observation{side: model.Reference, at: at, datagram: fmt.Appendf(nil, "framework.http.response_codes:%d|c|#controller:fees,action:show,code:200", reference)})
		compare.add(t.Context(), observation{side: model.Candidate, at: at, datagram: fmt.Appendf(nil, "framework.actions.service_api.response_codes:%d|c|#api:fees#show,code:200", candidate)})
	}

	send(0, 10, 5)
	send(1, 10, 15)
	compare.judge(t.Context(), compare.origin.Add(2*time.Minute))
	assert.Equal(t, 0, len(quarantines.reasons))
	send(2, 10, 0)
	compare.judge(t.Context(), compare.origin.Add(3*time.Minute))
	assert.Equal(t, 1, len(quarantines.reasons))
	assert.Equal(t, "counter http.responses{code,endpoint}: running total below the 10% lower bound, in the 1m0s window from "+compare.origin.Add(2*time.Minute).UTC().Format(time.TimeOnly), quarantines.reasons[0].Detail)
}

// A difference quarantines only once it persists for the failing windows, and a window in
// which the series matches ends the run.
func TestComparatorQuarantinesOnlyAfterSuccessiveFailingWindows(t *testing.T) {
	quarantines := &recordingQuarantiner{}
	config := NewConfig()
	config.Window, config.Settle, config.CandidateStartupTimeout = time.Minute, 0, 0
	config.FailingWindows, config.MinTotal = 2, 0
	compare, err := newComparator(t.Context(), config, newScriptResolver(t, `egress.statsd("depth").compare({ mean: {} });`), quarantines, proxy.NewCandidates(proxy.NewCandidatesConfig(), model.Egress, proxy.NewSharedQuarantine()))
	assert.NoError(t, err)
	send := func(minute int, reference, candidate int) {
		at := compare.origin.Add(time.Duration(minute)*time.Minute + time.Second)
		compare.add(t.Context(), observation{side: model.Reference, at: at, datagram: fmt.Appendf(nil, "depth:%d|g", reference)})
		compare.add(t.Context(), observation{side: model.Candidate, at: at, datagram: fmt.Appendf(nil, "depth:%d|g", candidate)})
	}

	send(0, 3, 4)
	send(1, 3, 3)
	send(2, 3, 4)
	compare.judge(t.Context(), compare.origin.Add(3*time.Minute))
	assert.Equal(t, 0, len(quarantines.reasons))
	send(3, 3, 4)
	compare.judge(t.Context(), compare.origin.Add(4*time.Minute))
	assert.Equal(t, 1, len(quarantines.reasons))
	assert.Equal(t, "gauge depth: mean above the 0% upper bound, in 2 successive 1m0s windows from "+compare.origin.Add(2*time.Minute).UTC().Format(time.TimeOnly), quarantines.reasons[0].Detail)
}

// A candidate that never sends a compared metric is judged once its startup timeout passes.
func TestComparatorJudgesASilentCandidateAfterItsStartupTimeout(t *testing.T) {
	quarantines := &recordingQuarantiner{}
	config := NewConfig()
	config.Window, config.Settle, config.CandidateStartupTimeout = time.Minute, 0, 2*time.Minute
	config.FailingWindows, config.MinTotal = 1, 0
	compare, err := newComparator(t.Context(), config, newTestResolver(t), quarantines, proxy.NewCandidates(proxy.NewCandidatesConfig(), model.Egress, proxy.NewSharedQuarantine()))
	assert.NoError(t, err)
	reference := []byte("framework.http.response_codes:10|c|#controller:fees,action:show,code:200")
	for minute := range 3 {
		compare.add(t.Context(), observation{side: model.Reference, at: compare.origin.Add(time.Duration(minute)*time.Minute + time.Second), datagram: reference})
	}

	compare.judge(t.Context(), compare.origin.Add(2*time.Minute))
	assert.Equal(t, 0, len(quarantines.reasons))
	compare.judge(t.Context(), compare.origin.Add(3*time.Minute))
	assert.Equal(t, 1, len(quarantines.reasons))
	assert.Contains(t, quarantines.reasons[0].Detail, "candidate left out counter http.responses{code,endpoint} that the reference sent")
}

// Once either direction quarantines the candidate it gets no traffic, so its missing metrics never quarantine it again.
func TestComparatorStopsOnceTheCandidateIsQuarantined(t *testing.T) {
	quarantines := &recordingQuarantiner{}
	config := NewConfig()
	config.Window, config.Settle, config.CandidateStartupTimeout = time.Minute, 0, 0
	ingress := proxy.NewCandidates(proxy.NewCandidatesConfig(), model.Ingress, proxy.NewSharedQuarantine())
	compare, err := newComparator(t.Context(), config, newTestResolver(t), quarantines, ingress)
	assert.NoError(t, err)
	reference := []byte("framework.http.response_codes:10|c|#controller:fees,action:show,code:200")
	compare.add(t.Context(), observation{side: model.Reference, at: compare.origin.Add(time.Second), datagram: reference})
	ingress.Quarantine(t.Context(), model.QuarantineReason{Kind: model.QuarantineDivergent, Detail: "ingress"})

	compare.judge(t.Context(), compare.origin.Add(2*time.Minute))

	assert.Equal(t, 0, len(quarantines.reasons))
}

// Each rule decides what a comparator quarantines once a window is judged.
func TestComparatorAppliesEachAction(t *testing.T) {
	for name, test := range map[string]struct {
		script    string
		reference []string
		candidate []string
		kind      model.QuarantineKind
		detail    string
	}{
		"MappedThenCompared":     {script: `egress.statsd("b").map(() => ({ name: "a" })); egress.statsd("a").compare({ total: {} });`, reference: []string{"a:10|c"}, candidate: []string{"b:10|c"}},
		"MappedThenDiverges":     {script: `egress.statsd("b").map(() => ({ name: "a" })); egress.statsd("a").compare({ total: {} });`, reference: []string{"a:10|c"}, candidate: []string{"b:11|c"}, kind: model.QuarantineDivergent, detail: "counter a: running total above the 0% upper bound"},
		"MatchedByNormalise":     {script: `egress.statsd("pool.*").match((m) => ({ name: "pool" }));`, reference: []string{"pool.1:4|c"}, candidate: []string{"pool.2:4|c"}},
		"NormalisedDiverges":     {script: `egress.statsd("pool.*").match((m) => ({ name: "pool" }));`, reference: []string{"pool.1:4|c"}, candidate: []string{"pool.2:5|c"}, kind: model.QuarantineDivergent, detail: "counter pool: running total above the 0% upper bound"},
		"FunctionAccepts":        {script: `egress.statsd("depth").compare((reference, candidate) => Math.abs(reference.mean! - candidate.mean!) <= 1);`, reference: []string{"depth:3|g"}, candidate: []string{"depth:4|g"}},
		"FunctionRejects":        {script: `egress.statsd("depth").compare((reference, candidate) => Math.abs(reference.mean! - candidate.mean!) <= 1);`, reference: []string{"depth:3|g"}, candidate: []string{"depth:5|g"}, kind: model.QuarantineDivergent, detail: "gauge depth: the compare function rejected the statistics"},
		"FunctionReadsCounts":    {script: `egress.statsd("latency").compare((reference, candidate) => reference.count === 2 && candidate.count === 1 && reference.p50 !== undefined && candidate.total === undefined);`, reference: []string{"latency:5:5|ms"}, candidate: []string{"latency:5|ms"}},
		"FunctionLeftOut":        {script: `egress.statsd("depth").compare(() => true);`, reference: []string{"depth:3|g"}, kind: model.QuarantineUnmatched, detail: "candidate left out gauge depth that the reference sent"},
		"FunctionThrows":         {script: `egress.statsd("depth").compare(() => { throw new Error("boom"); });`, reference: []string{"depth:3|g"}, candidate: []string{"depth:3|g"}, kind: model.QuarantineUnable, detail: "StatsD compare function for gauge depth failed: compare function threw an exception"},
		"IgnoredReference":       {script: `egress.statsd("noise").ignore();`, reference: []string{"noise:3|c"}},
		"IgnoredCandidate":       {script: `egress.statsd("noise").ignore();`, candidate: []string{"noise:3|c"}},
		"OptionalLeftOut":        {script: `egress.statsd("retries").optional().compare({ total: {} }); egress.statsd("noise").ignore();`, reference: []string{"retries:3|c"}, candidate: []string{"noise:1|c"}},
		"OptionalSent":           {script: `egress.statsd("retries").optional().compare({ total: {} });`, reference: []string{"retries:3|c"}, candidate: []string{"retries:3|c"}},
		"OptionalDiverges":       {script: `egress.statsd("retries").optional().compare({ total: {} });`, reference: []string{"retries:3|c"}, candidate: []string{"retries:4|c"}, kind: model.QuarantineDivergent, detail: "counter retries: running total above the 0% upper bound"},
		"RequiredLeftOut":        {script: `egress.statsd("retries").compare({ total: {} }); egress.statsd("noise").ignore();`, reference: []string{"retries:3|c"}, candidate: []string{"noise:1|c"}, kind: model.QuarantineUnmatched, detail: "candidate left out counter retries that the reference sent: running total below the 0% lower bound"},
		"UndecidedMatches":       {script: `egress.statsd("noise").ignore();`, reference: []string{"depth:3|g"}, candidate: []string{"depth:3|g"}},
		"UndecidedDiverges":      {script: `egress.statsd("noise").ignore();`, reference: []string{"depth:3|g"}, candidate: []string{"depth:4|g"}, kind: model.QuarantineDivergent, detail: "gauge depth: mean above the 0% upper bound"},
		"UndecidedLeftOut":       {script: `egress.statsd("noise").ignore();`, reference: []string{"depth:3|g"}, candidate: []string{"noise:1|g"}, kind: model.QuarantineUnmatched, detail: "candidate left out gauge depth that the reference sent"},
		"UndecidedCandidateOnly": {script: `egress.statsd("noise").ignore();`, candidate: []string{"depth:3|g"}, kind: model.QuarantineUnmatched, detail: "candidate sent gauge depth that the reference did not"},
	} {
		t.Run(name, func(t *testing.T) {
			quarantines := &recordingQuarantiner{}
			config := NewConfig()
			config.Window, config.Settle, config.CandidateStartupTimeout = time.Minute, 0, 0
			config.FailingWindows, config.MinTotal = 1, 0
			compare, err := newComparator(t.Context(), config, newScriptResolver(t, test.script), quarantines, proxy.NewCandidates(proxy.NewCandidatesConfig(), model.Egress, proxy.NewSharedQuarantine()))
			assert.NoError(t, err)
			at := compare.origin.Add(time.Second)
			for _, datagram := range test.reference {
				compare.add(t.Context(), observation{side: model.Reference, at: at, datagram: []byte(datagram)})
			}
			for _, datagram := range test.candidate {
				compare.add(t.Context(), observation{side: model.Candidate, at: at, datagram: []byte(datagram)})
			}

			compare.judge(t.Context(), compare.origin.Add(2*time.Minute))

			if test.kind == "" {
				assert.Equal(t, []model.QuarantineReason(nil), quarantines.reasons)
				return
			}
			assert.Equal(t, 1, len(quarantines.reasons))
			assert.Equal(t, test.kind, quarantines.reasons[0].Kind)
			assert.Contains(t, quarantines.reasons[0].Detail, test.detail)
		})
	}
}

// recordingQuarantiner records quarantine reasons.
type recordingQuarantiner struct {
	reasons []model.QuarantineReason
}

func (q *recordingQuarantiner) Quarantine(_ context.Context, reason model.QuarantineReason) {
	q.reasons = append(q.reasons, reason)
}

func series(name string, metricType metric.Type, tags map[string]string) metric.Series {
	return metric.Series{Name: name, Type: metricType, Tags: tags}
}

// newTestResolver loads feeplansScript with egress imported, and resolves by its StatsD rules.
func newTestResolver(t *testing.T) *resolver {
	t.Helper()
	return newScriptResolver(t, feeplansScript)
}

// newScriptResolver resolves with the rules of one script.
func newScriptResolver(t *testing.T, script string) *resolver {
	t.Helper()
	config := comparison.NewConfig()
	config.ScriptsDir, config.Schema.SchemaDir = t.TempDir(), t.TempDir()
	assert.NoError(t, os.WriteFile(filepath.Join(config.ScriptsDir, "statsd.ts"), []byte(`import { egress } from "spectre";`+script), 0o600))
	binding, handle := scripted.NewBinding()
	loaded, err := comparison.New(t.Context(), config, []javascript.Binding{binding})
	assert.NoError(t, err)
	resolved, err := newResolver(loaded, handle)
	assert.NoError(t, err)
	return resolved
}
