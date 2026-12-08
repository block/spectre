//go:build !linux

package landlock_test

import (
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/block/spectre/internal/landlock"
)

func TestExecRequiresLinux(t *testing.T) {
	err := landlock.Exec(t.Context(), landlock.Config{Command: []string{"true"}})
	assert.EqualError(t, err, "running a command under Landlock requires Linux")
}
