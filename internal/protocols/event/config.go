package event

import (
	"time"

	"github.com/alecthomas/errors"
	"github.com/alecthomas/kong"

	"github.com/block/spectre/internal/netaddr"
)

// Config contains the command-line configuration for the event protocol. Its flags are
// named with the prefix event-.
type Config struct {
	// RunQueue bounds the runs waiting for the candidate to receive them.
	RunQueue int `name:"event-run-queue" default:"64" help:"Maximum runs waiting for the candidate to receive them. Beyond it, new runs are not shadowed."`
	// RunTimeout bounds how long a run waits for both sides' results.
	RunTimeout time.Duration `name:"event-run-timeout" default:"5m" help:"Maximum time from the reference handling an event until both sides report the run's result. A candidate that reports none in time is quarantined."`
}

// NewConfig returns the default event protocol configuration, which serves nothing.
func NewConfig() Config {
	config := Config{}
	if err := kong.ApplyDefaults(&config); err != nil {
		panic(errors.Wrap(err, "apply event defaults"))
	}
	return config
}

// Validate checks the parsed config.
func (c Config) Validate() error {
	if c.RunQueue <= 0 {
		return errors.New("event run queue must be positive")
	}
	if c.RunTimeout <= 0 {
		return errors.New("event run timeout must be positive")
	}
	return nil
}

// validateListens checks that the socket listens only locally, because any caller on the
// reference's listener is trusted to be the reference.
func validateListens(reference, candidate string) error {
	if !isLocal(reference) || !isLocal(candidate) {
		return errors.New("event socket must listen on a loopback IP address or a unix socket")
	}
	return nil
}

func isLocal(listen string) bool {
	address := netaddr.ParseListen(listen)
	return address.IsUnix() || address.IsLoopback()
}
