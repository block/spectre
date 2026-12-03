package proxy

import (
	"context"
	"sync/atomic"
)

// SharedQuarantine is the quarantine of one candidate process, shared by the Candidates of
// every direction that sends it work. It knows nothing of them; each direction follows it.
type SharedQuarantine struct {
	quarantined atomic.Bool
	// ctx outlives any call, because it signals a quarantine for the process lifetime.
	ctx    context.Context //nolint:containedctx // Directions follow its cancellation.
	cancel context.CancelFunc
}

// NewSharedQuarantine is the quarantine of a candidate no direction has quarantined yet.
func NewSharedQuarantine() *SharedQuarantine {
	ctx, cancel := context.WithCancel(context.Background())
	return &SharedQuarantine{ctx: ctx, cancel: cancel}
}

// Quarantine marks the candidate quarantined, reporting whether no direction had already.
// A direction calls it under its own lock, before it reports the quarantine.
func (q *SharedQuarantine) Quarantine() (first bool) {
	if !q.quarantined.CompareAndSwap(false, true) {
		return false
	}
	q.cancel()
	return true
}

// Quarantined reports whether any direction has quarantined the candidate. Every
// direction checks it under its own lock, so none admits work once Quarantine returns.
func (q *SharedQuarantine) Quarantined() bool {
	return q.quarantined.Load()
}

// Context is cancelled by the first Quarantine, so every direction can stop its work.
func (q *SharedQuarantine) Context() context.Context {
	return q.ctx
}
