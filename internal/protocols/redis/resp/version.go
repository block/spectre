package resp

import "strconv"

// Version is the RESP version negotiated for a Redis connection.
type Version int

const (
	// Version2 encodes RESP2 replies.
	Version2 Version = 2
	// Version3 encodes RESP3 replies.
	Version3 Version = 3
)

// ParseVersion reads a version number supported by the proxy.
func ParseVersion(text string) (version Version, supported bool) {
	number, err := strconv.Atoi(text)
	if err != nil {
		return 0, false
	}
	switch number {
	case 2:
		return Version2, true
	case 3:
		return Version3, true
	}
	return 0, false
}

// Value encodes the negotiated version as a RESP integer.
func (v Version) Value() Value {
	return Int(int64(v))
}
