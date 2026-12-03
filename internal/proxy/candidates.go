// Package proxy admits candidate work and budgets shared memory for every protocol.
package proxy

import (
	"context"
	"sync"
	"time"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/logger"
	"github.com/block/spectre/internal/model"
)

// Candidates admits one direction's candidate work and tracks it so quarantine and
// shutdown can cancel everything in flight. Quarantine lasts for the process lifetime.
type Candidates struct {
	maxInFlight int
	shared      *SharedQuarantine
	// unfollow stops closing these candidates when shared is quarantined.
	unfollow func() bool

	// mu serializes admission with quarantine and shutdown.
	mu         sync.Mutex
	closing    bool
	quarantine Option[model.Quarantine]
	// quarantined receives the quarantine once, when it begins. It is buffered,
	// so quarantine never waits for its single consumer.
	quarantined chan model.Quarantine
	runs        map[*CandidateRun]struct{}
	// inFlight counts the runs that Start admitted, which alone count toward maxInFlight.
	inFlight int
	idle     chan struct{}
}

// NewCandidates tracks one direction's candidate work, quarantining beyond the configured
// concurrent runs. It follows shared, so a quarantine in any direction of shared stops it too.
func NewCandidates(config CandidatesConfig, shared *SharedQuarantine) *Candidates {
	idle := make(chan struct{})
	close(idle)
	candidates := &Candidates{
		maxInFlight: config.CandidateMaxInFlight,
		shared:      shared,
		quarantined: make(chan model.Quarantine, 1),
		runs:        make(map[*CandidateRun]struct{}),
		idle:        idle,
	}
	// Each direction closes itself, on its own goroutine, once any direction quarantines.
	candidates.unfollow = context.AfterFunc(shared.Context(), candidates.Close)
	return candidates
}

// CandidateRun is one admitted unit of candidate work. Its pointer gives the
// non-comparable cancellation function a stable map identity.
type CandidateRun struct {
	cancelContext context.CancelFunc
	// counted is whether the run counts toward the in-flight limit.
	counted bool
}

func newCandidateRun(cancel context.CancelFunc, counted bool) *CandidateRun {
	return &CandidateRun{cancelContext: cancel, counted: counted}
}

func (r *CandidateRun) cancel() {
	r.cancelContext()
}

func (r *CandidateRun) isCounted() bool {
	return r.counted
}

// Start admits candidate work that cancel stops, returning None when it is refused.
// Exceeding the concurrency limit quarantines the candidate.
func (c *Candidates) Start(ctx context.Context, cancel context.CancelFunc) Option[*CandidateRun] {
	run, capacityExceeded := c.admit(cancel, true)
	if capacityExceeded {
		c.Quarantine(ctx, model.QuarantineReason{Kind: model.QuarantineCapacity, Detail: "candidate concurrency limit exceeded"})
	}
	return run
}

// Subscribe admits a subscription, such as a stream the candidate receives work from, that
// quarantine and shutdown cancel. It is not work, so it never counts toward the in-flight limit.
func (c *Candidates) Subscribe(cancel context.CancelFunc) Option[*CandidateRun] {
	run, _ := c.admit(cancel, false)
	return run
}

func (c *Candidates) admit(cancel context.CancelFunc, counted bool) (run Option[*CandidateRun], capacityExceeded bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closing || c.shared.Quarantined() {
		return None[*CandidateRun](), false
	}
	if counted && c.inFlight >= c.maxInFlight {
		return None[*CandidateRun](), true
	}
	// Replacing the closed channel before registration keeps Shutdown's snapshot valid.
	if len(c.runs) == 0 {
		c.idle = make(chan struct{})
	}
	admitted := newCandidateRun(cancel, counted)
	c.runs[admitted] = struct{}{}
	if counted {
		c.inFlight++
	}
	return Some(admitted), false
}

// Finish releases an admitted run once all of its work has stopped.
func (c *Candidates) Finish(run *CandidateRun) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, active := c.runs[run]; !active {
		return
	}
	delete(c.runs, run)
	if run.isCounted() {
		c.inFlight--
	}
	if len(c.runs) == 0 {
		close(c.idle)
	}
}

// Quarantine refuses all further candidate work in every direction following the shared
// quarantine, which then cancel their active runs. Only the first reason of any direction is kept and reported.
func (c *Candidates) Quarantine(ctx context.Context, reason model.QuarantineReason) {
	// Publish quarantine before cancelling active runs so concurrent admission
	// cannot send more traffic to the candidate.
	c.mu.Lock()
	if !c.shared.Quarantine() {
		c.mu.Unlock()
		return
	}
	status := model.Quarantine{Reason: reason, Since: time.Now()}
	c.quarantine = Some(status)
	c.quarantined <- status
	c.mu.Unlock()

	// Logging may acquire output locks, so keep it off the reference request path
	// that detected the quarantine. Each direction cancels its runs on its own goroutine.
	go func() {
		logger.FromContext(ctx).ErrorContext(context.WithoutCancel(ctx), "Candidate quarantined", "event", logger.EventQuarantine, "reason", reason.String())
	}()
}

// QuarantineStatus reports this direction's quarantine, if any.
func (c *Candidates) QuarantineStatus() Option[model.Quarantine] {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.quarantine
}

// CandidateQuarantined reports whether any direction has quarantined the candidate,
// which stops the work of every direction.
func (c *Candidates) CandidateQuarantined() bool {
	return c.shared.Quarantined()
}

// Quarantined returns a channel that receives the quarantine once, when it
// begins. Only one receiver gets it, so it has a single consumer.
func (c *Candidates) Quarantined() <-chan model.Quarantine {
	return c.quarantined
}

// Close refuses further candidate work and cancels active runs without waiting.
func (c *Candidates) Close() {
	c.close()
}

// Shutdown refuses further candidate work and waits for active runs to finish.
func (c *Candidates) Shutdown(ctx context.Context) error {
	c.unfollow()
	idle := c.close()
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return errors.Wrap(ctx.Err(), "wait for candidate requests")
	}
}

// close cancels active runs and returns a channel closed once they finish.
func (c *Candidates) close() (idle <-chan struct{}) {
	c.mu.Lock()
	c.closing = true
	idle = c.idle
	runs := c.snapshot()
	c.mu.Unlock()
	// Candidate work is non-critical and must not extend server shutdown.
	for _, run := range runs {
		run.cancel()
	}
	return idle
}

// snapshot copies the active runs. Callers hold c.mu.
func (c *Candidates) snapshot() []*CandidateRun {
	runs := make([]*CandidateRun, 0, len(c.runs))
	for run := range c.runs {
		runs = append(runs, run)
	}
	return runs
}
