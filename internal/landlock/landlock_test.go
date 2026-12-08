package landlock_test

import (
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/block/spectre/internal/landlock"
)

func TestExecRejectsInvalidCommands(t *testing.T) {
	for _, test := range []struct {
		name    string
		command []string
		err     string
	}{
		{"Missing", nil, "a command to run is required"},
		{"Empty", []string{""}, "a command to run is required"},
		{"NotFound", []string{"spectre-landlock-test-missing"}, `find command: exec: "spectre-landlock-test-missing": executable file not found in $PATH`},
	} {
		t.Run(test.name, func(t *testing.T) {
			assert.EqualError(t, landlock.Exec(t.Context(), landlock.Config{Command: test.command}), test.err)
		})
	}
}
