// Package protocolstest configures registered providers in tests, as the command line does.
package protocolstest

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/alecthomas/assert/v2"
	"github.com/alecthomas/kong"
	kongtoml "github.com/alecthomas/kong-toml"
)

// Configure parses args into the configs of the providers that plugins came from, so the Kong
// tags supply the defaults. It ignores the environment, which a test must not depend on.
func Configure(t *testing.T, plugins kong.Plugins, args ...string) {
	t.Helper()
	configure(t, plugins, args)
}

// ConfigureFile parses args as Configure does, and the TOML config file text for what
// they leave unset, as --config does.
func ConfigureFile(t *testing.T, plugins kong.Plugins, text string, args ...string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "spectre.toml")
	assert.NoError(t, os.WriteFile(file, []byte(text), 0o600))
	configure(t, plugins, args, kong.Configuration(kongtoml.Loader, file))
}

func configure(t *testing.T, plugins kong.Plugins, args []string, options ...kong.Option) {
	t.Helper()
	var command struct {
		Providers kong.Plugins `embed:""`
	}
	command.Providers = plugins
	parser, err := kong.New(&command, options...)
	assert.NoError(t, err)
	_, err = parser.Parse(args)
	assert.NoError(t, err)
}
