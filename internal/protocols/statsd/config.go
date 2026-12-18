// Package statsd is the StatsD protocol, which relays the StatsD metrics of a
// mirror's services over datagram sockets. Reference metrics reach the metrics
// agent unchanged, and candidate metrics are discarded, so the candidate never
// reports metrics as the service.
package statsd

import (
	"time"

	"github.com/alecthomas/errors"
	"github.com/alecthomas/kong"
)

// Config contains the command-line configuration for the StatsD protocol. Its flags
// are named with the prefix statsd-. Metrics are relayed when a socket pairs StatsD.
type Config struct {
	// Window is how long each comparison of the two sides' metrics covers.
	Window time.Duration `name:"statsd-window" default:"1m" help:"Interval over which the sides' StatsD metrics are totalled and compared, when scripts declare StatsD rules."`
	// Settle is how long after a window ends its comparison waits for late metrics.
	Settle time.Duration `name:"statsd-settle" default:"10s" help:"Time after a StatsD window ends that its comparison waits for metrics still on their way."`
	// CandidateStartupTimeout bounds how long comparison waits for the candidate's first compared metric.
	CandidateStartupTimeout time.Duration `name:"statsd-candidate-startup-timeout" default:"5m" help:"Time StatsD comparison waits for the candidate's first compared metric before it compares anyway."`
	// MinTotal is the running total either side must reach before running totals are compared.
	MinTotal float64 `name:"statsd-min-total" default:"50" help:"Running total or count that either side must reach before the sides' running totals of a StatsD series are compared."`
	// FailingWindows is how many windows in a row a series must fail before the candidate is quarantined.
	FailingWindows int `name:"statsd-failing-windows" default:"3" help:"Windows in a row in which a StatsD series must differ or be missing before the candidate is quarantined. Windows without the series do not break the run."`
	// MaxSeries bounds the distinct series in a window.
	MaxSeries int `name:"statsd-max-series" default:"10000" help:"Most distinct StatsD series in one window. Beyond it the candidate is quarantined."`
}

// NewConfig returns the default StatsD configuration, which relays nothing.
func NewConfig() Config {
	config := Config{}
	if err := kong.ApplyDefaults(&config); err != nil {
		panic(errors.Wrap(err, "apply StatsD defaults"))
	}
	return config
}

// Validate checks the comparison settings.
func (c Config) Validate() error {
	if c.Window <= 0 {
		return errors.New("StatsD window must be positive")
	}
	if c.Settle < 0 || c.CandidateStartupTimeout < 0 {
		return errors.New("StatsD settle delay and candidate startup timeout must not be negative")
	}
	if c.MinTotal < 0 {
		return errors.New("StatsD minimum total must not be negative")
	}
	if c.FailingWindows <= 0 {
		return errors.New("StatsD failing windows must be positive")
	}
	if c.MaxSeries <= 0 {
		return errors.New("StatsD series limit must be positive")
	}
	return nil
}
