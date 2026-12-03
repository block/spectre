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
	// ReferenceListen receives the reference's events. It must stay local, because any
	// caller on it is trusted to be the reference.
	ReferenceListen string `name:"event-reference-listen" placeholder:"ADDRESS" help:"Address the reference reports its events and run results to, on a loopback IP or unix socket: host:port, or unix:<path|@abstract>. Setting it turns the event protocol on."`
	// CandidateListen receives the candidate's events and serves the runs it must handle.
	CandidateListen string `name:"event-candidate-listen" default:"127.0.0.1:50081" help:"Address the candidate receives runs from and reports its events and run results to, on a loopback IP or unix socket: host:port, or unix:<path|@abstract>."`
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

// Enabled reports whether the event protocol is served.
func (c Config) Enabled() bool {
	return c.ReferenceListen != ""
}

// Validate checks the parsed config.
func (c Config) Validate() error {
	if !c.Enabled() {
		return nil
	}
	if !isLocal(c.ReferenceListen) {
		return errors.New("event reference listener must use a loopback IP address or a unix socket")
	}
	if !isLocal(c.CandidateListen) {
		return errors.New("event candidate listener must use a loopback IP address or a unix socket")
	}
	if c.RunQueue <= 0 {
		return errors.New("event run queue must be positive")
	}
	if c.RunTimeout <= 0 {
		return errors.New("event run timeout must be positive")
	}
	return nil
}

func isLocal(listen string) bool {
	address := netaddr.ParseListen(listen)
	return address.IsUnix() || address.IsLoopback()
}
