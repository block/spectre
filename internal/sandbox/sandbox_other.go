//go:build !linux

package sandbox

import "github.com/alecthomas/errors"

// restrictAndExec reports that scoping abstract unix sockets needs Linux.
func restrictAndExec(_ string, _ []string) error {
	return errors.New("sandboxing a command requires Linux")
}
