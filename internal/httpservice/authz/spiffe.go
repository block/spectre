package authz

import (
	"strings"

	. "github.com/alecthomas/types/optional"
)

const (
	spiffeScheme = "spiffe://"
	// spiffeMaxLength is the SPIFFE specification's limit on a whole ID, in bytes.
	spiffeMaxLength = 2048
)

// spiffeID is a SPIFFE ID. Istio's IDs, which have the path /ns/NAMESPACE/sa/ACCOUNT,
// also carry their namespace and service account.
type spiffeID struct {
	TrustDomain    string
	Path           string
	Namespace      Option[string]
	ServiceAccount Option[string]
}

// parseSPIFFE parses uri as a SPIFFE ID, which the SPIFFE specification limits to
// a lowercase trust domain and a path of non-empty segments without dot segments.
func parseSPIFFE(uri string) (spiffeID, bool) {
	rest, ok := strings.CutPrefix(uri, spiffeScheme)
	if !ok || len(uri) > spiffeMaxLength {
		return spiffeID{}, false
	}
	trustDomain, path := rest, ""
	if slash := strings.IndexByte(rest, '/'); slash >= 0 {
		trustDomain, path = rest[:slash], rest[slash:]
	}
	if trustDomain == "" || strings.IndexFunc(trustDomain, isNotTrustDomainChar) >= 0 {
		return spiffeID{}, false
	}
	id := spiffeID{TrustDomain: trustDomain, Path: path}
	if path == "" {
		return id, true
	}
	segments := strings.Split(path[1:], "/")
	for _, segment := range segments {
		if !validSPIFFESegment(segment) {
			return spiffeID{}, false
		}
	}
	if len(segments) == 4 && segments[0] == "ns" && segments[2] == "sa" {
		id.Namespace, id.ServiceAccount = Some(segments[1]), Some(segments[3])
	}
	return id, true
}

func validSPIFFESegment(segment string) bool {
	if segment == "" || segment == "." || segment == ".." {
		return false
	}
	for _, char := range segment {
		if !isSPIFFEPathChar(char) {
			return false
		}
	}
	return true
}

func isNotTrustDomainChar(char rune) bool {
	return !(char >= 'a' && char <= 'z' || char >= '0' && char <= '9' || char == '.' || char == '-' || char == '_')
}

func isSPIFFEPathChar(char rune) bool {
	return char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' ||
		char == '.' || char == '-' || char == '_'
}
