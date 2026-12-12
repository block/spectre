package weather

import (
	"net/http"
	"testing"

	"github.com/alecthomas/assert/v2"
)

func TestTagStatement(t *testing.T) {
	tests := []struct {
		name     string
		baggage  []string
		expected string
	}{
		{name: "NoBaggage", expected: "SELECT 1"},
		{name: "OnlyMember", baggage: []string{"spectre_request_id=srid_01abc"}, expected: "SELECT 1 /* srid_01abc */"},
		{name: "AmongOthers", baggage: []string{"user=7", "tenant=a, spectre_request_id = srid_01abc;p=1"}, expected: "SELECT 1 /* srid_01abc */"},
		{name: "OtherPrefix", baggage: []string{"spectre_request_id=req_01abc"}, expected: "SELECT 1"},
		{name: "CommentInjection", baggage: []string{"spectre_request_id=srid_1*/DROP"}, expected: "SELECT 1"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
			assert.NoError(t, err)
			for _, value := range test.baggage {
				request.Header.Add("Baggage", value)
			}
			assert.Equal(t, test.expected, tagStatement(request, "SELECT 1"))
		})
	}
}
