// Package baggage reads and writes the SPECTRE request ID that the W3C baggage header
// carries on each call a mirrored request or a shadowed run makes.
package baggage

import (
	"net/http"
	"strings"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"go.jetify.com/typeid"

	"github.com/block/spectre/internal/engine"
)

const headerName = "Baggage"

// splitBaggage separates a header's baggage members from the values of its SPECTRE request ID members.
func splitBaggage(header http.Header) (others, requestIDs []string) {
	for _, line := range header.Values(headerName) {
		for member := range strings.SplitSeq(line, ",") {
			member = strings.TrimSpace(member)
			if member == "" {
				continue
			}
			key, value, _ := strings.Cut(member, "=")
			if strings.TrimSpace(key) != engine.RequestIDKey {
				others = append(others, member)
				continue
			}
			value, _, _ = strings.Cut(value, ";")
			requestIDs = append(requestIDs, strings.TrimSpace(value))
		}
	}
	return others, requestIDs
}

func setBaggage(header http.Header, members []string) {
	if len(members) == 0 {
		header.Del(headerName)
		return
	}
	header.Set(headerName, strings.Join(members, ","))
}

// SetRequestID replaces any SPECTRE request ID in a header's baggage with id.
func SetRequestID(header http.Header, id engine.RequestID) {
	others, _ := splitBaggage(header)
	setBaggage(header, append(others, engine.RequestIDKey+"="+id.String()))
}

// RemoveRequestID removes every SPECTRE request ID from a header's baggage and returns their
// values. A header without one is left untouched.
func RemoveRequestID(header http.Header) (values []string) {
	others, values := splitBaggage(header)
	if len(values) > 0 {
		setBaggage(header, others)
	}
	return values
}

// TakeRequestID removes the SPECTRE request ID from a header's baggage and returns it. Errors
// never quote the value, because quarantine reasons are reported outside the mirror.
func TakeRequestID(header http.Header) (Option[engine.RequestID], error) {
	values := RemoveRequestID(header)
	if len(values) == 0 {
		return None[engine.RequestID](), nil
	}
	for _, value := range values[1:] {
		if value != values[0] {
			return None[engine.RequestID](), errors.New("baggage carries conflicting SPECTRE request IDs")
		}
	}
	id, err := typeid.Parse[engine.RequestID](values[0])
	if err != nil {
		return None[engine.RequestID](), errors.New("baggage carries a malformed SPECTRE request ID")
	}
	return Some(id), nil
}
