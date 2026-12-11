package spool_test

import (
	"bytes"
	"io"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"
	"github.com/alecthomas/errors"

	"github.com/block/spectre/internal/spool"
)

func newStore(t *testing.T, memory, disk int) (*spool.Store, string) {
	t.Helper()
	return newStoreWith(t, spool.Config{MemoryBytes: memory, StreamMemoryBytes: memory, DiskBytes: disk})
}

func newStoreWith(t *testing.T, config spool.Config) (*spool.Store, string) {
	t.Helper()
	config.Dir = t.TempDir()
	store, err := spool.New(config)
	assert.NoError(t, err)
	return store, config.Dir
}

func TestSpoolKeepsData(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789"), 2000)
	tests := []struct {
		name         string
		memory       int
		streamMemory int
		// spilled is whether the data reaches the directory, which then lists no files.
		spilled bool
	}{
		{name: "InMemory", memory: len(data) * 2, streamMemory: len(data)},
		{name: "SpillsToDisk", memory: 8 * 1024, streamMemory: len(data), spilled: true},
		{name: "SpillsAtStreamLimit", memory: len(data) * 2, streamMemory: 8 * 1024, spilled: true},
		{name: "OnlyDisk", memory: 0, streamMemory: len(data), spilled: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			store, dir := newStoreWith(t, spool.Config{MemoryBytes: test.memory, StreamMemoryBytes: test.streamMemory, DiskBytes: len(data)})
			spooled := store.Create()
			for chunk := range slices.Chunk(data, 3000) {
				_, err := spooled.Write(chunk)
				assert.NoError(t, err)
			}
			assert.NoError(t, spooled.Close())
			assert.Equal(t, int64(len(data)), spooled.Size())
			first, second := spooled.Reader(), spooled.Reader()
			assert.Equal(t, data, readAll(t, first))
			assert.Equal(t, data, readAll(t, second))
			entries, err := os.ReadDir(dir)
			assert.NoError(t, err)
			assert.Equal(t, 0, len(entries))
			// Memory is reserved only while the data is in memory.
			assert.Equal(t, !test.spilled, !store.Memory().Reserve(test.memory))
			assert.NoError(t, first.Close())
			assert.NoError(t, second.Close())
			spooled.Release()
		})
	}
}

func TestSpoolReleaseFreesBudgets(t *testing.T) {
	store, _ := newStore(t, 0, 8192)
	data := bytes.Repeat([]byte("x"), 8192)
	held := store.Create()
	_, err := held.Write(data)
	assert.NoError(t, err)
	assert.NoError(t, held.Close())
	reader := held.Reader()
	held.Release()
	// The reader still holds the data, so a second spool finds no room.
	refused := store.Create()
	_, err = refused.Write([]byte("y"))
	assert.Error(t, err)
	refused.Release()
	assert.Equal(t, data, readAll(t, reader))
	assert.NoError(t, reader.Close())
	fits := store.Create()
	_, err = fits.Write(data)
	assert.NoError(t, err)
	fits.Release()
}

func TestSpoolDiskLimit(t *testing.T) {
	store, _ := newStore(t, 0, 10)
	spooled := store.Create()
	defer spooled.Release()
	_, err := spooled.Write([]byte("0123456789"))
	assert.NoError(t, err)
	_, err = spooled.Write([]byte("a"))
	assert.EqualError(t, err, "spooled data exceeds the 10 byte disk limit")
	_, err = spooled.Write([]byte("b"))
	assert.EqualError(t, err, "write to a closed spool")
	reader := spooled.Reader()
	defer reader.Close()
	data, err := io.ReadAll(reader)
	assert.Equal(t, []byte("0123456789"), data)
	assert.EqualError(t, err, "spooled data exceeds the 10 byte disk limit")
}

func TestSpoolReaderFollowsWriter(t *testing.T) {
	store, _ := newStore(t, 4096, 1<<20)
	spooled := store.Create()
	defer spooled.Release()
	reader := spooled.Reader()
	defer reader.Close()
	read := make(chan []byte)
	go func() {
		data, _ := io.ReadAll(reader)
		read <- data
	}()
	data := bytes.Repeat([]byte("abc"), 5000)
	for chunk := range slices.Chunk(data, 1000) {
		_, err := spooled.Write(chunk)
		assert.NoError(t, err)
	}
	assert.NoError(t, spooled.Close())
	assert.Equal(t, data, <-read)
}

func TestSpoolEnds(t *testing.T) {
	failure := errors.New("upstream reset")
	tests := []struct {
		name string
		end  func(spooled *spool.Spool, reader *spool.Reader)
		want string
	}{
		{name: "CloseWithError", end: func(spooled *spool.Spool, _ *spool.Reader) { spooled.CloseWithError(failure) }, want: "upstream reset"},
		{name: "Release", end: func(spooled *spool.Spool, _ *spool.Reader) { spooled.Release() }, want: "spool is released"},
		{name: "ReaderClose", end: func(_ *spool.Spool, reader *spool.Reader) { _ = reader.Close() }, want: "read closed spool reader: io: read/write on closed pipe"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			store, _ := newStore(t, 4096, 4096)
			spooled := store.Create()
			defer spooled.Release()
			_, err := spooled.Write([]byte("partial"))
			assert.NoError(t, err)
			reader := spooled.Reader()
			defer reader.Close()
			buffer := make([]byte, 64)
			n, err := reader.Read(buffer)
			assert.NoError(t, err)
			assert.Equal(t, "partial", string(buffer[:n]))
			read := make(chan error)
			go func() {
				_, err := reader.Read(buffer)
				read <- err
			}()
			// The read waits for more data until the spool or reader ends.
			select {
			case err := <-read:
				t.Fatalf("read returned before the end: %v", err)
			case <-time.After(10 * time.Millisecond):
			}
			test.end(spooled, reader)
			assert.EqualError(t, <-read, test.want)
		})
	}
}

func TestSpoolReaderAfterRelease(t *testing.T) {
	store, _ := newStore(t, 4096, 4096)
	spooled := store.Create()
	spooled.Release()
	_, err := spooled.Write([]byte("late"))
	assert.IsError(t, err, spool.ErrReleased)
	reader := spooled.Reader()
	_, err = reader.Read(make([]byte, 1))
	assert.IsError(t, err, io.ErrClosedPipe)
	assert.NoError(t, reader.Close())
}

func TestNewRejectsMissingDirectory(t *testing.T) {
	config := spool.NewConfig()
	config.Dir = t.TempDir() + "/missing"
	_, err := spool.New(config)
	assert.Error(t, err)
}

func readAll(t *testing.T, reader io.Reader) []byte {
	t.Helper()
	data, err := io.ReadAll(reader)
	assert.NoError(t, err)
	return data
}
