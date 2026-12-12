package weather

import (
	"testing"

	"github.com/alecthomas/assert/v2"
)

func TestParseID(t *testing.T) {
	tests := []struct {
		text string
		id   int64
		ok   bool
	}{
		{text: "42", id: 42, ok: true},
		{text: ""},
		{text: "-1"},
		{text: "+1"},
		{text: "abc"},
		{text: "99999999999999999999"},
	}
	for _, test := range tests {
		id, ok := parseID(test.text)
		assert.Equal(t, test.id, id, test.text)
		assert.Equal(t, test.ok, ok, test.text)
	}
}
