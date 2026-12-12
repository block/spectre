package cli

import (
	"fmt"

	"github.com/alecthomas/errors"

	"github.com/block/spectre/internal/skills"
)

// skillsCommand groups the commands for the agent skills built into spectre.
type skillsCommand struct { //nolint:singleusestruct // A Kong command group; folding it would flatten its subcommands.
	Install skillsInstallCommand `cmd:"" help:"Install the agent skills that guide an LLM through a SPECTRE migration, replacing older versions of them."`
}

type skillsInstallCommand struct {
	Skills skills.Config `embed:""`
}

func (c *skillsInstallCommand) Run(out Output, bundle skills.Bundle) error {
	installed, err := bundle.Install(c.Skills)
	if err != nil {
		return errors.WithStack(err)
	}
	for _, dir := range installed {
		if _, err := fmt.Fprintf(out.Writer, "installed %s\n", dir); err != nil {
			return errors.Wrap(err, "write installed skill")
		}
	}
	return nil
}
