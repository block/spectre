// Package cli is the built-in command line: its commands and the terminal
// output they write. It is the only package that writes to the terminal.
package cli

import (
	"context"

	"github.com/alecthomas/errors"
	"github.com/alecthomas/kong"

	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/contain"
	"github.com/block/spectre/internal/descriptors"
	"github.com/block/spectre/internal/landlock"
	"github.com/block/spectre/internal/logger"
	"github.com/block/spectre/internal/protocols"
	"github.com/block/spectre/internal/proxies"
	"github.com/block/spectre/internal/scaffold"
	"github.com/block/spectre/internal/server"
)

// CommandLine is the built-in command line. Extensions add to it, so custom
// binaries never copy it.
type CommandLine struct {
	Log    logger.Config   `embed:"" prefix:"log-"`
	Config kong.ConfigFlag `placeholder:"FILE" help:"Load flag values from a TOML file. Command-line flags take precedence."`
	// A deployment's own SPECTRE_VERSION must not make every command exit.
	Version kong.VersionFlag `env:"-" help:"Print the version and exit."`

	Proxy    proxyCommand    `cmd:"" help:"Run the embedded proxies in front of a candidate and a reference that run elsewhere, such as in other containers of the same pod."`
	Contain  containCommand  `cmd:"" help:"Reject a user's IPv4 and IPv6 traffic, such as a candidate's in its own container, so it reaches dependencies only through unix sockets and redirected ports. Needs Linux, root and NET_ADMIN."`
	Landlock landlockCommand `cmd:"" help:"Run a command that cannot connect to abstract unix sockets, such as a candidate's in its own container, so it reaches no sidecar it is not given a socket path for. Needs Linux 6.12 or later with Landlock."`
	Serve    serveCommand    `cmd:"" help:"Run the SPECTRE server, which mirrors stream their states to. It serves a web page of them at its address."`
	Gen      genCommand      `cmd:"" help:"Generate TypeScript schema declarations and the script API."`
	Status   statusCommand   `cmd:"" help:"List the mirrors reporting to the SPECTRE server and the divergences they reported, or clear divergences."`
	State    stateCommand    `cmd:"" help:"Describe a service's migration state."`
	Next     nextCommand     `cmd:"" help:"List the nodes to migrate next: one ingress node and the pending nodes it needs."`
	Done     doneCommand     `cmd:"" help:"Mark migrated nodes in the migration state, which must stay valid."`

	Init initCommand `cmd:"" help:"Set a service checkout up for a SPECTRE migration from a template."`
}

// NewCommandLine returns the built-in command line, with every registered protocol's
// flags on the proxy command. Kong binds what each command reads from the registry.
//
//nolint:configdefaults // Kong applies the command line's defaults when it parses.
func NewCommandLine(plugins kong.Plugins) *CommandLine {
	command := &CommandLine{}
	command.Proxy.Providers = plugins
	return command
}

// initCommand renders a template into a service checkout.
type initCommand struct {
	Init scaffold.Config `embed:""`
}

func (c *initCommand) Run(ctx context.Context) error {
	return errors.WithStack(scaffold.Init(ctx, c.Init))
}

// serveCommand runs the SPECTRE server.
type serveCommand struct {
	Serve server.ServeConfig `embed:""`
}

func (c *serveCommand) Run(ctx context.Context) error {
	return errors.WithStack(server.Serve(ctx, c.Serve))
}

// proxyCommand runs the embedded proxies in front of services that run elsewhere.
type proxyCommand struct {
	Proxy proxies.Config `embed:""`
	// Providers are the registered protocols, which Kong parses their flags into.
	Providers kong.Plugins `embed:""`
}

func (c *proxyCommand) Run(ctx context.Context, registry *protocols.Registry) error {
	proxy, err := proxies.New(ctx, c.Proxy, registry)
	if err != nil {
		return errors.WithStack(err)
	}
	return errors.WithStack(proxy.Run(ctx))
}

// containCommand rejects a user's IP traffic with the kernel's packet filter.
type containCommand struct {
	Contain contain.Config `embed:""`
}

func (c *containCommand) Run(ctx context.Context) error {
	return errors.WithStack(contain.Apply(ctx, c.Contain))
}

// landlockCommand runs a command scoped out of abstract unix sockets.
type landlockCommand struct {
	Landlock landlock.Config `embed:""`
}

func (c *landlockCommand) Run(ctx context.Context) error {
	return errors.WithStack(landlock.Exec(ctx, c.Landlock))
}

// genCommand groups the schema declaration generators.
type genCommand struct { //nolint:singleusestruct // A Kong command group; folding it would flatten its subcommands.
	Proto  protoCommand  `cmd:"" help:"Generate TypeScript schema declarations from protobuf descriptor sets."`
	Module moduleCommand `cmd:"" help:"Write the spectre script API declaration for editors."`
}

type protoCommand struct {
	Descriptors descriptors.Config `embed:""`
	Output      string             `required:"" type:"path" placeholder:"DIR" help:"Directory to write one .d.ts file per protobuf file into."`
}

func (c *protoCommand) Run(ctx context.Context) error {
	if c.Descriptors.DescriptorsDir == "" {
		return errors.New("a descriptors directory is required")
	}
	set, err := descriptors.LoadDescriptorSets(c.Descriptors)
	if err != nil {
		return errors.WithStack(err)
	}
	return errors.Wrap(descriptors.WriteDeclarations(ctx, set, c.Output), "write declarations")
}

type moduleCommand struct {
	Output string `required:"" type:"path" placeholder:"FILE" help:"Path to write the spectre.d.ts module declaration to."`
}

func (c *moduleCommand) Run(bindings []javascript.Binding) error {
	return errors.Wrap(javascript.WriteModuleDeclaration(c.Output, bindings), "write spectre module")
}
