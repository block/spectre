//go:build !linux

package sandbox_test

import (
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/block/spectre/internal/sandbox"
)

func TestExecRequiresLinux(t *testing.T) {
	err := sandbox.Exec(t.Context(), sandbox.Config{Command: []string{"true"}})
	assert.EqualError(t, err, "sandboxing a command requires Linux")
}
