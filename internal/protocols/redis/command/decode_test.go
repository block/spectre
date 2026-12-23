package command_test

import (
	"encoding/json"
	"testing"

	"github.com/alecthomas/assert/v2"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/protocols/redis/command"
)

func TestDecodeReadsWhatCommandsWrite(t *testing.T) {
	for name, written := range map[string]command.Command{
		"Set":      command.Set{Key: "k", Value: "v", Expiry: Some(command.Expiry{AfterMs: Some[int64](1000)}), Condition: Some("NX")},
		"HSet":     command.HSet{Key: "k", Fields: map[string]string{"a": "1"}},
		"Del":      command.Del{Keys: []string{"a", "b"}},
		"Expire":   command.Expire{Key: "k", Expiry: command.Expiry{AtMs: Some[int64](5)}},
		"Generic":  command.Generic{Name: "GET", Arguments: []string{"k"}},
		"Compared": command.ComparedOf(command.Generic{Name: "GET", Arguments: []string{"k"}}),
	} {
		t.Run(name, func(t *testing.T) {
			data, err := json.Marshal(written)
			assert.NoError(t, err)
			read, err := command.Decode(data)
			assert.NoError(t, err)
			assert.Equal(t, written, read)
		})
	}
}

func TestDecodeRejectsUnknownCommands(t *testing.T) {
	for name, data := range map[string]string{
		"NotObject":    `"GET"`,
		"UnknownKind":  `{"kind":"get","key":"k"}`,
		"UnknownField": `{"kind":"generic","name":"GET","arguments":[],"key":"k"}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := command.Decode([]byte(data))
			assert.Error(t, err)
		})
	}
}
