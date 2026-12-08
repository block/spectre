//go:build !linux

package landlock

import "github.com/alecthomas/errors"

// restrictAndExec reports that scoping abstract unix sockets needs Linux.
func restrictAndExec(_ string, _ []string) error {
	return errors.New("running a command under Landlock requires Linux")
}
