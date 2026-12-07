package engine

import (
	"sync"
	"time"
)

// unmirroredRequests are the IDs of reference requests that reach no candidate, so egress passes their
// calls through. Each stays known for a match window after its request ends, to cover late calls.
type unmirroredRequests struct {
	window time.Duration
	mu     sync.Mutex
	ids    map[RequestID]struct{}
}

func newUnmirroredRequests(window time.Duration) *unmirroredRequests {
	return &unmirroredRequests{window: window, ids: map[RequestID]struct{}{}}
}

// start returns a new request ID, known as unmirrored until finish is called and the window passes.
func (u *unmirroredRequests) start() (id RequestID, finish func()) {
	id = newRequestID()
	u.mu.Lock()
	u.ids[id] = struct{}{}
	u.mu.Unlock()
	var once sync.Once
	return id, func() {
		once.Do(func() { time.AfterFunc(u.window, func() { u.forget(id) }) })
	}
}

func (u *unmirroredRequests) forget(id RequestID) {
	u.mu.Lock()
	delete(u.ids, id)
	u.mu.Unlock()
}

// has reports whether id belongs to a request that reaches no candidate.
func (u *unmirroredRequests) has(id RequestID) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	_, ok := u.ids[id]
	return ok
}
