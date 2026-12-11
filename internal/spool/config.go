package spool

import (
	"github.com/alecthomas/errors"
	"github.com/alecthomas/kong"
)

// Config contains the command-line configuration for spooling.
type Config struct {
	// Dir holds spool files. Empty means the system temporary directory.
	Dir string `placeholder:"DIR" help:"Directory for spool files, which are deleted as soon as they are created. Defaults to the system temporary directory."`
	// MemoryBytes is shared by every spool before any spills to disk.
	MemoryBytes int `default:"33554432" help:"Maximum bytes spooled in memory across all requests and responses. Beyond it, spools move to disk."`
	// StreamMemoryBytes stops one spool from taking all of MemoryBytes.
	StreamMemoryBytes int `default:"4194304" help:"Maximum bytes one request or response keeps in memory. Beyond it, that spool moves to disk."`
	// DiskBytes is shared by every spool once it spills to disk.
	DiskBytes int `default:"1073741824" help:"Maximum bytes spooled to disk across all requests and responses. Beyond it, the candidate is quarantined."`
}

// NewConfig returns the default spool configuration.
func NewConfig() Config {
	config := Config{}
	if err := kong.ApplyDefaults(&config); err != nil {
		panic(errors.Wrap(err, "apply spool defaults"))
	}
	return config
}

// Validate checks that the limits are usable.
func (c Config) Validate() error {
	if c.MemoryBytes < 0 {
		return errors.New("spool memory size must not be negative")
	}
	if c.StreamMemoryBytes < 0 {
		return errors.New("spool stream memory size must not be negative")
	}
	if c.DiskBytes < 0 {
		return errors.New("spool disk size must not be negative")
	}
	return nil
}
