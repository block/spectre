// Package authz authorizes HTTP requests with an admin-supplied TypeScript policy.
//
// The policy's default export allows a request only by returning true.
package authz

import (
	"strings"
	"time"

	"github.com/alecthomas/errors"
	"github.com/alecthomas/kong"
)

// Config names the authorization policy and limits how long it runs.
type Config struct {
	Policy  string        `type:"existingfile" placeholder:"FILE" help:"TypeScript policy module whose default export decides whether to allow each request to the SPECTRE API. Without it, every request is allowed."`
	Timeout time.Duration `default:"100ms" help:"How long the authorization policy may run for one request before the request is denied."`
}

// NewConfig returns the default authorization configuration, which has no policy.
func NewConfig() Config {
	config := Config{}
	if err := kong.ApplyDefaults(&config); err != nil {
		panic(errors.Wrap(err, "apply authorization defaults"))
	}
	return config
}

// Validate checks that the policy is a TypeScript module and the timeout is positive.
func (c Config) Validate() error {
	if c.Policy != "" && (!strings.HasSuffix(c.Policy, ".ts") || strings.HasSuffix(c.Policy, ".d.ts")) {
		return errors.Errorf("authorization policy %q is not a .ts TypeScript module", c.Policy)
	}
	if c.Timeout <= 0 {
		return errors.Errorf("authorization timeout %s is not positive", c.Timeout)
	}
	return nil
}
