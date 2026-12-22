package resp_test

import (
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/block/spectre/internal/protocols/redis/resp"
)

func TestParseSupportedVersions(t *testing.T) {
	for name, test := range map[string]struct {
		text      string
		version   resp.Version
		supported bool
	}{
		"RESP2":       {text: "2", version: resp.Version2, supported: true},
		"RESP3":       {text: "3", version: resp.Version3, supported: true},
		"Unsupported": {text: "4"},
		"Zero":        {text: "0"},
		"NotNumber":   {text: "redis"},
	} {
		t.Run(name, func(t *testing.T) {
			version, supported := resp.ParseVersion(test.text)
			assert.Equal(t, test.version, version)
			assert.Equal(t, test.supported, supported)
		})
	}
}
