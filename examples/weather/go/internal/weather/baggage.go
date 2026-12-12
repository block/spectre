package weather

import (
	"net/http"
	"strings"
)

// requestIDKey names the baggage member that SPECTRE ingress adds to each request.
const requestIDKey = "spectre_request_id"

// tagStatement appends the SPECTRE request ID of request to statement, so that
// SPECTRE pairs it with the reference's statements for the same request.
func tagStatement(request *http.Request, statement string) string {
	id, ok := requestID(request.Header)
	if !ok {
		return statement
	}
	return statement + " /* " + id + " */"
}

func requestID(header http.Header) (id string, ok bool) {
	for _, line := range header.Values("Baggage") {
		for member := range strings.SplitSeq(line, ",") {
			key, value, _ := strings.Cut(member, "=")
			value, _, _ = strings.Cut(value, ";")
			value = strings.TrimSpace(value)
			if strings.TrimSpace(key) == requestIDKey && validRequestID(value) {
				return value, true
			}
		}
	}
	return "", false
}

// validRequestID keeps anything but an ID's own characters out of a comment.
func validRequestID(id string) bool {
	suffix, ok := strings.CutPrefix(id, "srid_")
	if !ok || suffix == "" {
		return false
	}
	for _, char := range suffix {
		if (char < '0' || char > '9') && (char < 'a' || char > 'z') {
			return false
		}
	}
	return true
}
