package spool

import (
	"io"
	"sync"

	"github.com/alecthomas/errors"

	"github.com/block/spectre/internal/proxy"
)

// storage is where a tier keeps its bytes: a memory buffer or a deleted file.
type storage interface {
	io.Writer
	io.ReaderAt
	io.Closer
}

// tier holds data in one storage, with every byte reserved from that storage's budget.
// Its writer holds the spool's lock, but readers call ReadAt without it.
type tier struct {
	place   string
	budget  *proxy.Budget
	storage storage
	size    int
}

func newTier(place string, budget *proxy.Budget, storage storage) *tier {
	return &tier{place: place, budget: budget, storage: storage}
}

// Write appends data, or none of it if the budget refuses.
func (t *tier) Write(data []byte) (int, error) {
	if !t.budget.Reserve(len(data)) {
		return 0, errors.Errorf("spooled data exceeds the %d byte %s limit", t.budget.Limit(), t.place)
	}
	written, err := t.storage.Write(data)
	t.budget.Release(len(data) - written)
	t.size += written
	return written, errors.Wrapf(err, "write spool %s", t.place)
}

// ReadAt reads data that is already written, which never changes.
func (t *tier) ReadAt(data []byte, offset int64) (int, error) {
	read, err := t.storage.ReadAt(data, offset)
	return read, errors.Wrapf(err, "read spool %s", t.place)
}

// Size is the number of bytes written.
func (t *tier) Size() int {
	return t.size
}

// Close frees the storage and returns its reservation. Nothing may read it afterwards.
func (t *tier) Close() error {
	t.budget.Release(t.size)
	return errors.Wrapf(t.storage.Close(), "close spool %s", t.place)
}

// abandon returns the reservation but leaves the storage open for reads already
// under way, which the garbage collector frees once they finish.
func (t *tier) abandon() {
	t.budget.Release(t.size)
}

// memoryBuffer is storage in a slice. Its writes never fail.
type memoryBuffer struct {
	mu   sync.RWMutex
	data []byte
}

func newMemoryBuffer() *memoryBuffer {
	return &memoryBuffer{}
}

func (m *memoryBuffer) Write(data []byte) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data = append(m.data, data...)
	return len(data), nil
}

func (m *memoryBuffer) ReadAt(data []byte, offset int64) (int, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if offset >= int64(len(m.data)) {
		return 0, io.EOF
	}
	read := copy(data, m.data[offset:])
	if read < len(data) {
		return read, io.EOF
	}
	return read, nil
}

// Close drops the slice, even while whatever holds the buffer stays reachable.
func (m *memoryBuffer) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data = nil
	return nil
}
