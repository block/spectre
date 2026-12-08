//go:build linux

package landlock

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/alecthomas/assert/v2"
	"golang.org/x/sys/unix"
)

func TestRestrictScopesAbstractSockets(t *testing.T) {
	version, err := abi()
	if err != nil || version < scopedABI {
		t.Skipf("the kernel cannot scope abstract unix sockets: ABI %d, %v", version, err)
	}
	abstract := fmt.Sprintf("@spectre-landlock-test-%d", os.Getpid())
	path := filepath.Join(t.TempDir(), "path.sock")
	for _, address := range []string{abstract, path} {
		listener, err := net.Listen("unix", address)
		assert.NoError(t, err)
		t.Cleanup(func() { _ = listener.Close() })
	}
	type dialed struct{ abstract, path error }
	done := make(chan dialed, 1)
	go func() {
		// The thread stays restricted, so it never returns to the pool.
		runtime.LockOSThread()
		if err := restrict(); err != nil {
			done <- dialed{abstract: err, path: err}
			return
		}
		done <- dialed{abstract: dial(abstract), path: dial(path)}
	}()
	assert.Equal(t, dialed{abstract: unix.EPERM}, <-done)
}

// dial connects to a unix socket from the calling thread; a leading @ names an abstract one.
func dial(address string) error {
	socket, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(socket)
	return unix.Connect(socket, &unix.SockaddrUnix{Name: address})
}
