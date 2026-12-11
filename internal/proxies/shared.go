package proxies

import (
	"context"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/engine"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/proxy"
	"github.com/block/spectre/internal/spool"
	"github.com/block/spectre/internal/state"
)

// shared is what every protocol shares: one engine, candidate admission per direction under one
// quarantine, and the counters. The mirror closes and shuts it down, never a protocol.
type shared struct {
	Engine             *engine.Engine
	Quarantine         *proxy.SharedQuarantine
	IngressCandidates  *proxy.Candidates
	EgressCandidates   *proxy.Candidates
	IngressQuarantiner *nodeQuarantiner
	Calls              *proxy.CallCounter
	Requests           *proxy.RequestCounter
	Spools             *spool.Store
}

// newShared loads the scripts once and builds the engine, which quarantines each
// direction's candidates through that direction's admission.
func newShared(ctx context.Context, config engine.Config, candidates proxy.CandidatesConfig, spools spool.Config,
	bindings []javascript.Binding, migration Option[state.State],
) (*shared, error) {
	store, err := spool.New(spools)
	if err != nil {
		return nil, errors.Wrap(err, "configure spooling")
	}
	quarantine := proxy.NewSharedQuarantine()
	ingressCandidates := proxy.NewCandidates(candidates, model.Ingress, quarantine)
	egressCandidates := proxy.NewCandidates(candidates, model.Egress, quarantine)
	ingressQuarantiner := newNodeQuarantiner(ingressCandidates, migration)
	calls, requests := proxy.NewCallCounter(), proxy.NewRequestCounter()
	pairing, err := engine.NewEngine(ctx, config, bindings, ingressQuarantiner, egressCandidates,
		Some[engine.CallCounter](calls), Some[engine.RequestCounter](requests))
	if err != nil {
		return nil, errors.Wrap(err, "configure engine")
	}
	return &shared{
		Engine:             pairing,
		Quarantine:         quarantine,
		IngressCandidates:  ingressCandidates,
		EgressCandidates:   egressCandidates,
		IngressQuarantiner: ingressQuarantiner,
		Calls:              calls,
		Requests:           requests,
		Spools:             store,
	}, nil
}

// close stops candidate work without waiting, so servers do not wait on it as they stop.
// Call it before cancelling the servers, so the work they cancel never quarantines.
func (s *shared) close() {
	// Stopping first keeps the work one direction cancels from quarantining through the other.
	s.Quarantine.Stop()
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
