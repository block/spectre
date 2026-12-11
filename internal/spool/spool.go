// Package spool holds byte streams too large to keep in memory, such as HTTP bodies.
//
// Data stays in memory while a shared budget allows, then moves to a file deleted on
// creation, so its space returns on release or exit. Readers follow the one writer.
package spool

import (
	"io"
	"os"
	"sync"
	"sync/atomic"

	"github.com/alecthomas/errors"

	"github.com/block/spectre/internal/proxy"
)

// ErrReleased is returned by writes to a spool after it is released.
var ErrReleased = errors.New("spool is released")

// Store creates spools that share its memory and disk budgets.
type Store struct {
	dir          string
	memory       *proxy.Budget
	streamMemory int
	disk         *proxy.Budget
}

// New returns a store with the configured directory and budgets.
func New(config Config) (*Store, error) {
	if err := config.Validate(); err != nil {
		return nil, err
	}
	if config.Dir != "" {
		info, err := os.Stat(config.Dir)
		if err != nil {
			return nil, errors.Wrap(err, "spool directory")
		}
		if !info.IsDir() {
			return nil, errors.Errorf("spool directory %s is not a directory", config.Dir)
		}
	}
	return &Store{
		dir:          config.Dir,
		memory:       proxy.NewBudget(config.MemoryBytes),
		streamMemory: config.StreamMemoryBytes,
		disk:         proxy.NewBudget(config.DiskBytes),
	}, nil
}

// Memory is the memory budget that spools share. Copies decoded from a spool
// that outlive it may reserve from it too.
func (s *Store) Memory() *proxy.Budget {
	return s.memory
}

// Create returns an empty spool, which its owner must release.
func (s *Store) Create() *Spool {
	return newSpool(s, newTier("memory", s.memory.Child(s.streamMemory), newMemoryBuffer()))
}

// diskTier returns an empty tier in a new file, deleted as soon as it is created
// so its space is freed once it is closed.
func (s *Store) diskTier() (*tier, error) {
	file, err := os.CreateTemp(s.dir, "spectre-spool-*")
	if err != nil {
		return nil, errors.Wrap(err, "create spool file")
	}
	if err := os.Remove(file.Name()); err != nil {
		return nil, errors.Join(errors.Wrap(err, "delete spool file"), file.Close())
	}
	return newTier("disk", s.disk, file), nil
}

// Spool is one byte stream, kept in memory and then on disk. Its owner and each
// reader hold a reference, and its data is freed once all are gone.
type Spool struct {
	store *Store

	// mu guards everything below. changed wakes readers when data arrives, the
	// writer closes, or a reader closes.
	mu      sync.Mutex
	changed *sync.Cond
	// data holds everything written, in memory until that budget refuses a write.
	data    *tier
	spilled bool
	closed  bool
	// failure is why the data ended incomplete, once closed.
	failure    error
	references int
	released   bool
}

func newSpool(store *Store, data *tier) *Spool {
	spool := &Spool{store: store, data: data, references: 1}
	spool.changed = sync.NewCond(&spool.mu)
	return spool
}

// Write appends data, in memory while the shared budget allows and then on disk.
// A failed write closes the spool with its error.
func (s *Spool) Write(data []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.released:
		return 0, errors.WithStack(ErrReleased)
	case s.closed:
		return 0, errors.New("write to a closed spool")
	case len(data) == 0:
		return 0, nil
	}
	written, err := s.write(data)
	s.changed.Broadcast()
	if err != nil {
		s.finish(err)
	}
	return written, err
}

// Close ends the data as complete. Only the first Close or CloseWithError has any effect.
func (s *Spool) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.finish(nil)
	return nil
}

// CloseWithError ends the data as incomplete, so readers return err once they reach its end.
func (s *Spool) CloseWithError(err error) {
	if err == nil {
		err = errors.New("spool closed without a reason")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.finish(err)
}

// Size is the number of bytes written so far.
func (s *Spool) Size() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return int64(s.data.Size())
}

// Reader returns a reader from the start of the data, which holds the spool until
// closed. A reader of a released spool fails.
func (s *Spool) Reader() *Reader {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.released {
		return newReader(s, false)
	}
	s.references++
	return newReader(s, true)
}

// Release drops the owner's reference. An open writer is closed with ErrReleased,
// so readers stop waiting for it. Only the first call has any effect.
func (s *Spool) Release() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.released {
		return
	}
	s.released = true
	s.finish(errors.WithStack(ErrReleased))
	s.drop()
}

// write appends data to the current tier, spilling to disk the first time memory
// refuses it. Callers hold s.mu.
func (s *Spool) write(data []byte) (int, error) {
	if !s.spilled {
		// A memory write fails only when its budget refuses it.
		if written, err := s.data.Write(data); err == nil {
			return written, nil
		}
		if err := s.spill(); err != nil {
			return 0, err
		}
	}
	return s.data.Write(data)
}

// spill copies the data into a disk tier, which replaces the memory tier. Callers hold s.mu.
func (s *Spool) spill() error {
	disk, err := s.store.diskTier()
	if err != nil {
		return err
	}
	if _, err := io.Copy(disk, io.NewSectionReader(s.data, 0, int64(s.data.Size()))); err != nil {
		return errors.Join(err, disk.Close())
	}
	// A reader may still be copying from the memory tier, so it is abandoned, not closed.
	s.data.abandon()
	s.data, s.spilled = disk, true
	return nil
}

// finish closes the data with failure, unless it is already closed. Callers hold s.mu.
func (s *Spool) finish(failure error) {
	if s.closed {
		return
	}
	s.closed = true
	s.failure = failure
	s.changed.Broadcast()
}

// drop releases one reference, and frees the data with the last. Callers hold s.mu.
func (s *Spool) drop() {
	s.references--
	s.changed.Broadcast()
	if s.references > 0 {
		return
	}
	// Nothing reads the data any more, so a close error loses nothing.
	_ = s.data.Close()
}

// read copies the data at offset into data, waiting for more until the spool or
// the reader closes.
func (s *Spool) read(data []byte, offset int64, closed *atomic.Bool) (int, error) {
	source, available, err := s.next(len(data), offset, closed)
	if err != nil {
		return 0, err
	}
	// The reader holds the spool, so the tier stays open while it reads.
	return source.ReadAt(data[:available], offset)
}

// next waits for data past offset, and returns the tier holding it with how many
// bytes, up to wanted, are available.
func (s *Spool) next(wanted int, offset int64, closed *atomic.Bool) (*tier, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for !closed.Load() && offset >= int64(s.data.Size()) && !s.closed {
		s.changed.Wait()
	}
	size := int64(s.data.Size())
	switch {
	case closed.Load():
		return nil, 0, errors.Wrap(io.ErrClosedPipe, "read closed spool reader")
	case offset < size:
		return s.data, int(min(int64(wanted), size-offset)), nil
	case s.failure != nil:
		return nil, 0, s.failure
	}
	return nil, 0, io.EOF
}

// closeReader drops a reader's reference, waking it if it waits.
func (s *Spool) closeReader() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.drop()
}

// Reader streams a spool from the start, waiting for the writer at the end of
// the data written so far.
type Reader struct {
	spool *Spool
	// closed is read by the spool while the reader waits, so Close can wake it. A
	// reader holds a reference to the spool until closed, so one that starts closed holds none.
	closed atomic.Bool
	offset int64
}

func newReader(spool *Spool, held bool) *Reader {
	reader := &Reader{spool: spool}
	reader.closed.Store(!held)
	return reader
}

// Read copies the next data, waiting for the writer if there is none yet. It
// returns io.EOF once the spool closes complete, or the spool's failure.
func (r *Reader) Read(data []byte) (int, error) {
	if len(data) == 0 {
		return 0, nil
	}
	read, err := r.spool.read(data, r.offset, &r.closed)
	r.offset += int64(read)
	return read, err
}

// Close drops the reader's reference. A blocked Read returns io.ErrClosedPipe.
func (r *Reader) Close() error {
	if r.closed.CompareAndSwap(false, true) {
		r.spool.closeReader()
	}
	return nil
}
