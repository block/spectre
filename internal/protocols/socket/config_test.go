package socket_test

import (
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/block/spectre/internal/protocols/socket"
)

func TestConfigValidate(t *testing.T) {
	forward := socket.Socket{Listen: "unix:@flags.sock", Policy: socket.Forward, Target: "unix:@launchdarkly.sock"}
	discard := socket.Socket{Listen: "unix:@traces.sock", Policy: socket.Discard}
	for name, test := range map[string]struct {
		sockets map[string]socket.Socket
		err     string
	}{
		"Default":               {},
		"ForwardedAndDiscarded": {sockets: map[string]socket.Socket{"launchdarkly": forward, "datadog": discard}},
		"NoListen": {
			sockets: map[string]socket.Socket{"datadog": {Policy: socket.Discard}},
			err:     "socket datadog: needs a listen address",
		},
		"ForwardWithoutTarget": {
			sockets: map[string]socket.Socket{"launchdarkly": {Listen: "unix:@flags.sock", Policy: socket.Forward}},
			err:     "socket launchdarkly: forwards, so it needs a target",
		},
		"DiscardWithTarget": {
			sockets: map[string]socket.Socket{"datadog": {Listen: "unix:@traces.sock", Policy: socket.Discard, Target: "unix:@datadog.sock"}},
			err:     "socket datadog: discards, so it takes no target",
		},
		"UnknownPolicy": {
			sockets: map[string]socket.Socket{"datadog": {Listen: "unix:@traces.sock", Policy: "mirror"}},
			err:     `socket datadog: has policy "mirror", which is neither forward nor discard`,
		},
		"OneAddressTwice": {
			sockets: map[string]socket.Socket{"launchdarkly": forward, "flags": {Listen: "unix:@flags.sock", Policy: socket.Discard}},
			err:     "sockets flags and launchdarkly both listen on unix:@flags.sock",
		},
	} {
		t.Run(name, func(t *testing.T) {
			config := socket.NewConfig()
			config.Sockets = test.sockets
			err := config.Validate()
			if test.err == "" {
				assert.NoError(t, err)
				return
			}
			assert.EqualError(t, err, test.err)
		})
	}
}
