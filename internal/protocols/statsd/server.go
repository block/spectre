package statsd

import (
	"context"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/engine"
	"github.com/block/spectre/internal/httpservice/health"
	"github.com/block/spectre/internal/logger"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/netaddr"
	"github.com/block/spectre/internal/protocols"
)

// server forwards the reference's metrics and discards the candidate's, comparing them when it can.
type server struct {
	config Config
	// socket is the paired socket, which is empty when StatsD is not relayed.
	socket      protocols.NamedSocket
	health      *health.Handler
	quarantiner engine.Quarantiner
	quarantines protocols.QuarantineStatus
	resolver    *resolver
}

func newServer(config Config, socket protocols.NamedSocket, side protocols.Side, resolver *resolver) *server {
	return &server{config: config, socket: socket, health: side.Health, quarantiner: side.Quarantiner, quarantines: side.Quarantines, resolver: resolver}
}

// Serve relays the open listeners until ctx ends or one fails, which stops the other.
// With no listeners, it waits for ctx.
func (s *server) Serve(ctx context.Context, listeners protocols.Listeners) error {
	ctx, cancel := context.WithCancel(logger.WithSubsystem(ctx, subsystem))
	defer cancel()
	s.health.SetReady(true)
	reference, hasReference := listeners.Datagrams[protocols.ReferenceListener(s.socket.Name)]
	candidate, hasCandidate := listeners.Datagrams[protocols.CandidateListener(s.socket.Name)]
	observers := map[model.Side]func([]byte){model.Reference: unobserved, model.Candidate: unobserved}
	comparing := None[*comparator]()
	if hasReference && hasCandidate && s.resolver.hasRules() {
		compare, err := newComparator(ctx, s.config, s.resolver, s.quarantiner, s.quarantines)
		if err != nil {
			return err
		}
		observers[model.Reference], observers[model.Candidate] = compare.observe(model.Reference), compare.observe(model.Candidate)
		comparing = Some(compare)
		logger.FromContext(ctx).InfoContext(ctx, "Comparing StatsD metrics", "window", s.config.Window)
	}
	relays := []func() error{}
	if hasReference {
		forward := netaddr.ParsePacket(s.socket.Socket.Target.Address)
		relays = append(relays, func() error { return Forward(ctx, reference, forward, observers[model.Reference]) })
	}
	if hasCandidate {
		relays = append(relays, func() error { return Discard(ctx, candidate, observers[model.Candidate]) })
	}
	if compare, ok := comparing.Get(); ok {
		relays = append(relays, func() error {
			compare.run(ctx)
			return nil
		})
	}
	if len(relays) == 0 {
		<-ctx.Done()
		return nil
	}
	finished := make(chan error, len(relays))
	for _, relay := range relays {
		go func() {
			err := relay()
			cancel()
			finished <- err
		}()
	}
	relayErrors := []error{}
	for range relays {
		relayErrors = append(relayErrors, <-finished)
	}
	return errors.Join(relayErrors...)
}

// unobserved is the observer of a side whose metrics are not compared.
func unobserved([]byte) {}
