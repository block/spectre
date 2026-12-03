package proxies

import (
	"context"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/engine"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols"
	"github.com/block/spectre/internal/proxy"
	"github.com/block/spectre/internal/state"
)

// shared is what every protocol shares: one engine, candidate admission per direction, where
// a quarantine in either stops both, and the counters. The mirror closes and shuts it down, never a protocol.
type shared struct {
	Engine             *engine.Engine
	IngressCandidates  *proxy.Candidates
	EgressCandidates   *proxy.Candidates
	IngressQuarantiner *nodeQuarantiner
	Calls              *proxy.CallCounter
	Requests           *proxy.RequestCounter
}

// newShared loads the scripts once and builds the engine, which quarantines each
// direction's candidates through that direction's admission.
func newShared(ctx context.Context, config engine.Config, candidates proxy.CandidatesConfig,
	bindings []javascript.Binding, migration Option[state.State],
) (*shared, error) {
	quarantine := proxy.NewSharedQuarantine()
	ingressCandidates := proxy.NewCandidates(candidates, quarantine)
	egressCandidates := proxy.NewCandidates(candidates, quarantine)
	ingressQuarantiner := newNodeQuarantiner(ingressCandidates, migration)
	calls, requests := proxy.NewCallCounter(), proxy.NewRequestCounter()
	pairing, err := engine.NewEngine(ctx, config, bindings, ingressQuarantiner, egressCandidates,
		Some[engine.CallCounter](calls), Some[engine.RequestCounter](requests))
	if err != nil {
		return nil, errors.Wrap(err, "configure engine")
	}
	return &shared{
		Engine:             pairing,
		IngressCandidates:  ingressCandidates,
		EgressCandidates:   egressCandidates,
		IngressQuarantiner: ingressQuarantiner,
		Calls:              calls,
		Requests:           requests,
	}, nil
}

// close stops candidate work without waiting, so servers do not wait on it as they
// stop. Call it before cancelling the servers.
func (s *shared) close() {
	s.Engine.Close()
	s.IngressCandidates.Close()
	s.EgressCandidates.Close()
}

// shutdown waits for the candidate work and engine tasks that outlive the servers.
// Call it after every server has stopped.
func (s *shared) shutdown(ctx context.Context) error {
	return errors.Join(
		errors.WithStack(s.IngressCandidates.Shutdown(ctx)),
		errors.WithStack(s.EgressCandidates.Shutdown(ctx)),
		errors.WithStack(s.Engine.Shutdown(ctx)),
	)
}

// quarantines reports the ingress quarantine, or else the egress one.
func (s *shared) quarantines() protocols.QuarantineStatus {
	return newEitherQuarantine(s.IngressCandidates, s.EgressCandidates)
}

// eitherQuarantine reports the first of two directions' quarantines.
type eitherQuarantine struct {
	first, second protocols.QuarantineStatus
}

func newEitherQuarantine(first, second protocols.QuarantineStatus) eitherQuarantine {
	return eitherQuarantine{first: first, second: second}
}

// QuarantineStatus is the first direction's quarantine, or else the second's.
func (e eitherQuarantine) QuarantineStatus() Option[model.Quarantine] {
	if quarantine, ok := e.first.QuarantineStatus().Get(); ok {
		return Some(quarantine)
	}
	return e.second.QuarantineStatus()
}
