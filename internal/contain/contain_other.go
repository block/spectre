//go:build !linux

package contain

import (
	"net/netip"

	"github.com/alecthomas/errors"
)

// install reports that the packet filter rules need Linux.
func install(_ Config, _ []netip.Addr) error {
	return errors.New("containing a user's IP traffic requires Linux")
}
