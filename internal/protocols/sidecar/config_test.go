package sidecar_test

import (
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/block/spectre/internal/protocols/sidecar"
)

func TestConfigValidate(t *testing.T) {
	for name, test := range map[string]struct {
		configure func(config *sidecar.Config)
		err       string
	}{
		"Default": {configure: func(*sidecar.Config) {}},
		"ForwardedAndDiscarded": {configure: func(config *sidecar.Config) {
			config.CandidateForward = map[string]string{"unix:@flags.sock": "unix:@launchdarkly.sock"}
			config.CandidateDiscard = []string{"unix:@traces.sock"}
		}},
		"ForwardWithoutSidecar": {configure: func(config *sidecar.Config) {
			config.CandidateForward = map[string]string{"unix:@flags.sock": ""}
		}, err: "sidecar forward needs a listen address and a sidecar address"},
		"ForwardedAndDiscardedOnOneAddress": {configure: func(config *sidecar.Config) {
			config.CandidateForward = map[string]string{"unix:@flags.sock": "unix:@launchdarkly.sock"}
			config.CandidateDiscard = []string{"unix:@flags.sock"}
		}, err: "sidecar address unix:@flags.sock is listened on more than once"},
		"DiscardedTwice": {configure: func(config *sidecar.Config) {
			config.CandidateDiscard = []string{"unix:@traces.sock", "unix:@traces.sock"}
		}, err: "sidecar address unix:@traces.sock is listened on more than once"},
	} {
		t.Run(name, func(t *testing.T) {
			config := sidecar.NewConfig()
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
