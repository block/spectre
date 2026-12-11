package spool

import (
	"io"
	"testing"

	"github.com/alecthomas/assert/v2"
)

func TestReleaseDropsMemoryWhileSpoolIsReachable(t *testing.T) {
	store, err := New(Config{Dir: t.TempDir(), MemoryBytes: 4096, StreamMemoryBytes: 4096, DiskBytes: 4096})
	assert.NoError(t, err)
	spooled := store.Create()
	buffer, ok := spooled.data.storage.(*memoryBuffer)
	assert.True(t, ok)
	_, err = spooled.Write([]byte("held"))
	assert.NoError(t, err)
	spooled.Release()
	_, err = buffer.ReadAt(make([]byte, 1), 0)
	assert.IsError(t, err, io.EOF)
	assert.True(t, store.Memory().Reserve(4096))
}
