package proxy_test

import (
	"context"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"

	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/proxy"
)

func TestCandidatesQuarantineStatus(t *testing.T) {
	candidates := proxy.NewCandidates(proxy.CandidatesConfig{CandidateMaxInFlight: 1}, proxy.NewSharedQuarantine())

	assert.False(t, candidates.QuarantineStatus().Ok())
	select {
	case <-candidates.Quarantined():
		t.Fatal("healthy candidates reported quarantine")
	default:
	}

	gap := model.QuarantineReason{Kind: model.QuarantineUnable, Detail: "schema gap"}
	candidates.Quarantine(context.Background(), gap)
	// Only the first reason is kept.
	candidates.Quarantine(context.Background(), model.QuarantineReason{Kind: model.QuarantineCapacity, Detail: "later"})

	delivered := <-candidates.Quarantined()
	status, quarantined := candidates.QuarantineStatus().Get()
	assert.True(t, quarantined)
	assert.Equal(t, model.Quarantine{Reason: gap}, status, assert.Exclude[time.Time]())
	assert.False(t, status.Since.IsZero())
	assert.Equal(t, status, delivered)
	select {
	case <-candidates.Quarantined():
		t.Fatal("a later reason was delivered")
	default:
	}
}

func TestCandidatesConcurrencyLimitQuarantines(t *testing.T) {
	candidates := proxy.NewCandidates(proxy.CandidatesConfig{CandidateMaxInFlight: 1}, proxy.NewSharedQuarantine())

	_, cancel := context.WithCancel(context.Background())
	defer cancel()
	assert.True(t, candidates.Start(context.Background(), cancel).Ok())
	assert.False(t, candidates.Start(context.Background(), cancel).Ok())

	status, quarantined := candidates.QuarantineStatus().Get()
	assert.True(t, quarantined)
	assert.Equal(t, model.QuarantineReason{Kind: model.QuarantineCapacity, Detail: "candidate concurrency limit exceeded"}, status.Reason)
}

func TestCandidatesSubscriptionIsOutsideConcurrencyLimit(t *testing.T) {
	candidates := proxy.NewCandidates(proxy.CandidatesConfig{CandidateMaxInFlight: 1}, proxy.NewSharedQuarantine())
	_, cancel := context.WithCancel(context.Background())
	defer cancel()

	subscription, subscribed := candidates.Subscribe(cancel).Get()
	assert.True(t, subscribed)
	assert.True(t, candidates.Start(context.Background(), cancel).Ok())
	assert.False(t, candidates.QuarantineStatus().Ok())

	// Ending the subscription frees no slot, because it never held one.
	candidates.Finish(subscription)
	assert.False(t, candidates.Start(context.Background(), cancel).Ok())
	status, quarantined := candidates.QuarantineStatus().Get()
	assert.True(t, quarantined)
	assert.Equal(t, model.QuarantineReason{Kind: model.QuarantineCapacity, Detail: "candidate concurrency limit exceeded"}, status.Reason)
}

func TestCandidatesQuarantineCancelsSubscriptions(t *testing.T) {
	candidates := proxy.NewCandidates(proxy.CandidatesConfig{CandidateMaxInFlight: 1}, proxy.NewSharedQuarantine())
	stream, cancel := context.WithCancel(context.Background())
	defer cancel()
	assert.True(t, candidates.Subscribe(cancel).Ok())

	candidates.Quarantine(context.Background(), model.QuarantineReason{Kind: model.QuarantineUnable, Detail: "schema gap"})
	<-stream.Done()
	assert.False(t, candidates.Subscribe(cancel).Ok())
}

func TestCandidatePairQuarantineStopsBothDirections(t *testing.T) {
	shared := proxy.NewSharedQuarantine()
	config := proxy.CandidatesConfig{CandidateMaxInFlight: 1}
	ingress, egress := proxy.NewCandidates(config, shared), proxy.NewCandidates(config, shared)
	ingressRun, cancelIngress := context.WithCancel(context.Background())
	defer cancelIngress()
	egressRun, cancelEgress := context.WithCancel(context.Background())
	defer cancelEgress()
	// Each direction keeps its own in-flight limit.
	assert.True(t, ingress.Start(context.Background(), cancelIngress).Ok())
	assert.True(t, egress.Start(context.Background(), cancelEgress).Ok())

	divergent := model.QuarantineReason{Kind: model.QuarantineDivergent, Detail: "egress differs"}
	egress.Quarantine(context.Background(), divergent)
	<-ingressRun.Done()
	<-egressRun.Done()

	assert.True(t, ingress.CandidateQuarantined())
	assert.False(t, ingress.Start(context.Background(), cancelIngress).Ok())
	assert.False(t, ingress.Subscribe(cancelIngress).Ok())
	// The stopped direction never quarantines, so only the first reason is reported.
	ingress.Quarantine(context.Background(), model.QuarantineReason{Kind: model.QuarantineDivergent, Detail: "follow-up"})
	assert.False(t, ingress.QuarantineStatus().Ok())
	select {
	case <-ingress.Quarantined():
		t.Fatal("the stopped direction reported a quarantine")
	default:
	}
	delivered := <-egress.Quarantined()
	assert.Equal(t, model.Quarantine{Reason: divergent}, delivered, assert.Exclude[time.Time]())
}
