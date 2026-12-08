//go:build linux

package landlock

import (
	"os"
	"runtime"
	"unsafe"

	"github.com/alecthomas/errors"
	"golang.org/x/sys/unix"
)

// scopedABI is the first Landlock ABI version that scopes abstract unix sockets.
const scopedABI = 6

// rulesetAttr is the kernel's struct landlock_ruleset_attr as of scopedABI.
type rulesetAttr struct {
	handledAccessFS  uint64
	handledAccessNet uint64
	scoped           uint64
}

// restrictAndExec scopes the calling thread and executes program on it, which
// replaces every other thread, so the command starts with the restriction.
func restrictAndExec(program string, argv []string) error {
	// The restriction applies to this thread alone, so the exec must run on it.
	runtime.LockOSThread()
	if err := restrict(); err != nil {
		runtime.UnlockOSThread()
		return err
	}
	//nolint:forbidigo // The command inherits the environment unchanged.
	return errors.Wrap(unix.Exec(program, argv, os.Environ()), "execute command")
}

// restrict scopes the calling thread, and the processes it starts, out of abstract
// unix sockets created outside its scope. It fails on kernels without the scope.
func restrict() error {
	version, err := abi()
	if err != nil {
		return err
	}
	if version < scopedABI {
		return errors.Errorf("Landlock ABI %d is older than %d, the first that scopes abstract unix sockets (Linux 6.12)", version, scopedABI)
	}
	attr := rulesetAttr{scoped: unix.LANDLOCK_SCOPE_ABSTRACT_UNIX_SOCKET}
	ruleset, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&attr)), unsafe.Sizeof(attr), 0)
	if errno != 0 {
		return errors.Wrap(errno, "create Landlock ruleset")
	}
	defer unix.Close(int(ruleset)) //nolint:errcheck,gosec // A ruleset descriptor, closed once enforced.
	// Unprivileged processes may restrict themselves only once they cannot gain privileges.
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return errors.Wrap(err, "set no_new_privs")
	}
	if _, _, errno = unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, ruleset, 0, 0); errno != 0 {
		return errors.Wrap(errno, "enforce Landlock ruleset")
	}
	return nil
}

// abi returns the kernel's Landlock ABI version.
func abi() (version int, err error) {
	result, _, errno := unix.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION)
	if errno != 0 {
		return 0, errors.Wrap(errno, "Landlock is unavailable, so abstract unix sockets cannot be scoped")
	}
	return int(result), nil //nolint:gosec // A small version number.
}
