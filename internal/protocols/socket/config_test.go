package socket_test

import (
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/block/spectre/internal/protocols/socket"
)

func TestConfigValidate(t *testing.T) {
	for name, test := range map[string]struct {
		configure func(config *socket.Config)
		err       string
	}{
		"Default": {configure: func(*socket.Config) {}},
		"ForwardedAndDiscarded": {configure: func(config *socket.Config) {
			config.CandidateForward = map[string]string{"unix:@flags.sock": "unix:@launchdarkly.sock"}
			config.CandidateDiscard = []string{"unix:@traces.sock"}
		}},
		"ForwardWithoutTarget": {configure: func(config *socket.Config) {
			config.CandidateForward = map[string]string{"unix:@flags.sock": ""}
		}, err: "socket forward needs a listen address and a target address"},
		"ForwardedAndDiscardedOnOneAddress": {configure: func(config *socket.Config) {
			config.CandidateForward = map[string]string{"unix:@flags.sock": "unix:@launchdarkly.sock"}
			config.CandidateDiscard = []string{"unix:@flags.sock"}
		}, err: "socket address unix:@flags.sock is listened on more than once"},
		"DiscardedTwice": {configure: func(config *socket.Config) {
			config.CandidateDiscard = []string{"unix:@traces.sock", "unix:@traces.sock"}
		}, err: "socket address unix:@traces.sock is listened on more than once"},
	} {
		t.Run(name, func(t *testing.T) {
			config := socket.NewConfig()
			test.configure(&config)
			err := config.Validate()
			if test.err == "" {
				assert.NoError(t, err)
				return
			}
			assert.EqualError(t, err, test.err)
		})
	}
}
