package socket

import (
	"context"
	"io"
	"net"
	"sync"

	"github.com/alecthomas/errors"

	"github.com/block/spectre/internal/logger"
	"github.com/block/spectre/internal/netaddr"
)

// forward relays each connection accepted on the named socket's listener to the target until
// ctx ends, then closes the listener and every relayed connection.
func forward(ctx context.Context, name string, listener net.Listener, target *netaddr.Endpoint) error {
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(ctx, func() { _ = listener.Close() })
	defer stop()
	logger.FromContext(ctx).InfoContext(ctx, "Relaying the candidate to a target", "socket", name, "listen", listener.Addr().String(), "target", target.Address())
	var relays sync.WaitGroup
	err := acceptAll(ctx, listener, target, &relays)
	cancel()
	relays.Wait()
	return err
}

// acceptAll starts a relay for each connection on listener, until ctx ends or accepting fails.
func acceptAll(ctx context.Context, listener net.Listener, target *netaddr.Endpoint, relays *sync.WaitGroup) error {
	for {
		candidate, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil //nolint:nilerr // Closing the listener when ctx ends fails Accept.
			}
			return errors.Wrapf(err, "accept on %s", listener.Addr())
		}
		relays.Go(func() { relay(ctx, candidate, target) })
	}
}

// relay copies bytes both ways between the candidate and the target. When either side
// stops sending, or ctx ends, it closes both.
func relay(ctx context.Context, candidate net.Conn, target *netaddr.Endpoint) {
	defer candidate.Close() //nolint:errcheck // The relay is over either way.
	upstream, err := target.Dial(ctx)
	if err != nil {
		logger.FromContext(ctx).WarnContext(ctx, "Candidate could not reach a relay target", "error", err)
		return
	}
	defer upstream.Close() //nolint:errcheck // The relay is over either way.
	stop := context.AfterFunc(ctx, func() {
		_ = candidate.Close()
		_ = upstream.Close()
	})
	defer stop()
	copied := make(chan error, 2)
	go func() { copied <- copyStream(upstream, candidate) }()
	go func() { copied <- copyStream(candidate, upstream) }()
	if err := <-copied; err != nil {
		logger.FromContext(ctx).DebugContext(ctx, "Socket relay ended", "error", err)
	}
}

// copyStream copies from source to destination until either fails or source ends.
func copyStream(destination io.Writer, source io.Reader) error {
	_, err := io.Copy(destination, source)
	return errors.Wrap(err, "copy")
}
