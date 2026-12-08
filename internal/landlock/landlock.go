// Package landlock runs a command that cannot reach abstract unix sockets, such as
// a service mesh's or a metrics sidecar's, so a candidate sends requests and
// metrics only to the unix sockets on paths it is given.
package landlock

import (
	"context"
	"os/exec"

	"github.com/alecthomas/errors"

	"github.com/block/spectre/internal/logger"
)

// Config contains the command-line configuration of the command to run.
type Config struct {
	// Command is the program and its arguments.
	Command []string `arg:"" placeholder:"COMMAND" help:"Program to run, and its arguments, after --."`
}

// Validate checks that there is a program to run.
func (c Config) Validate() error {
	if len(c.Command) == 0 || c.Command[0] == "" {
		return errors.New("a command to run is required")
	}
	return nil
}

// Exec replaces the current process with the command, scoped so that it and its
// children cannot reach abstract unix sockets created outside it. It returns only on error.
func Exec(ctx context.Context, config Config) error {
	if err := config.Validate(); err != nil {
		return err
	}
	program, err := exec.LookPath(config.Command[0])
	if err != nil {
		return errors.Wrap(err, "find command")
	}
	logger.FromContext(ctx).InfoContext(ctx, "Running command without access to abstract unix sockets", "command", program)
	return errors.WithStack(restrictAndExec(program, config.Command))
}
