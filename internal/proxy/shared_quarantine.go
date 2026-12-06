package proxy

import (
	"context"
	"sync"
	"sync/atomic"

	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/model"
)

// SharedQuarantine is the quarantine of one candidate process, shared by the Candidates of
// every direction that sends it work. It knows nothing of them; each direction follows it.
type SharedQuarantine struct {
	// mu orders Quarantine with Stop, so nothing quarantines once Stop returns.
	mu      sync.Mutex
	stopped bool
	// status is the first quarantine of any direction, and is never replaced.
	status atomic.Pointer[model.Quarantine]
	// quarantined receives status once, when it is set. It is buffered, so
	// quarantine never waits for its single consumer.
	quarantined chan model.Quarantine
	// ctx outlives any call, because it signals a quarantine for the process lifetime.
	ctx    context.Context //nolint:containedctx // Directions follow its cancellation.
	cancel context.CancelFunc
}

// NewSharedQuarantine is the quarantine of a candidate no direction has quarantined yet.
func NewSharedQuarantine() *SharedQuarantine {
	ctx, cancel := context.WithCancel(context.Background())
	return &SharedQuarantine{quarantined: make(chan model.Quarantine, 1), ctx: ctx, cancel: cancel}
}

// Quarantine keeps and reports status unless a direction already quarantined or it is
// stopped, reporting whether it did. A direction calls it under its own lock.
func (q *SharedQuarantine) Quarantine(status model.Quarantine) (first bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.stopped || !q.status.CompareAndSwap(nil, &status) {
		return false
	}
	q.quarantined <- status
	q.cancel()
	return true
}

// Stop ignores every later Quarantine, because work that shutdown cancels is not the
// candidate's fault. Call it before cancelling any direction's work.
func (q *SharedQuarantine) Stop() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.stopped = true
}

// Status reports the quarantine of any direction, if any. Every direction checks it
// under its own lock, so none admits work once Quarantine returns.
func (q *SharedQuarantine) Status() Option[model.Quarantine] {
	status := q.status.Load()
	if status == nil {
		return None[model.Quarantine]()
	}
	return Some(*status)
}

// Quarantined returns a channel that receives the quarantine once, when it begins.
// Only one receiver gets it, so it has a single consumer.
func (q *SharedQuarantine) Quarantined() <-chan model.Quarantine {
	return q.quarantined
}

// Context is cancelled by the first Quarantine, so every direction can stop its work.
func (q *SharedQuarantine) Context() context.Context {
	return q.ctx
}
