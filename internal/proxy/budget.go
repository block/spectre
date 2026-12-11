package proxy

import (
	. "github.com/alecthomas/types/optional"
	"golang.org/x/sync/semaphore"
)

// Budget caps buffered memory shared across every in-flight request.
// Reservations never block, so a full budget fails immediately.
type Budget struct {
	limit     int
	available *semaphore.Weighted
	// parent is also charged for every reservation, so a child caps one user of it.
	parent Option[*Budget]
}

// NewBudget returns a budget that allows at most limit reserved bytes.
func NewBudget(limit int) *Budget {
	return newBudget(limit, None[*Budget]())
}

func newBudget(limit int, parent Option[*Budget]) *Budget {
	return &Budget{limit: limit, available: semaphore.NewWeighted(int64(limit)), parent: parent}
}

// Child returns a budget that allows at most limit reserved bytes, each also
// reserved from b.
func (b *Budget) Child(limit int) *Budget {
	return newBudget(limit, Some(b))
}

// Limit reports the total number of bytes the budget allows.
func (b *Budget) Limit() int {
	return b.limit
}

// Reserve claims size bytes and reports whether they fit in the remaining budget.
func (b *Budget) Reserve(size int) (reserved bool) {
	if !b.available.TryAcquire(int64(size)) {
		return false
	}
	if parent, ok := b.parent.Get(); ok && !parent.Reserve(size) {
		b.available.Release(int64(size))
		return false
	}
	return true
}

// Release returns size previously reserved bytes to the budget.
// Releasing more than is reserved panics.
func (b *Budget) Release(size int) {
	b.available.Release(int64(size))
	if parent, ok := b.parent.Get(); ok {
		parent.Release(size)
	}
}
