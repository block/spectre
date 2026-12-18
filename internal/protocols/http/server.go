package http

import (
	"context"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/httpservice"
	"github.com/block/spectre/internal/logger"
	"github.com/block/spectre/internal/protocols"
)

// IngressListener receives client traffic. Provider.Listens and server.Serve agree on its name.
const IngressListener = "ingress"

const (
	// The log subsystems of the two proxies.
	ingressSubsystem = "ingress"
	egressSubsystem  = "egress"
)

// pairedEgress is egress on the paired socket whose listeners it serves, with its backend transport.
type pairedEgress struct {
	egress    *Egress
	socket    string
	transport *httpservice.Transport
}

// server serves ingress and any egress together, and stops both when either stops.
// Ingress stays unready until both backends accept, so no mirrored traffic starts early.
type server struct {
	ingress          *Ingress
	ingressTransport *httpservice.Transport
	egress           Option[pairedEgress]
}

// newServer serves ingress and egress, and closes the idle connections of their transports once they stop.
func newServer(ingress *Ingress, ingressTransport *httpservice.Transport, egress Option[pairedEgress]) *server {
	return &server{ingress: ingress, ingressTransport: ingressTransport, egress: egress}
}

// Serve runs the proxies until ctx is done or one fails, then stops the other.
func (s *server) Serve(ctx context.Context, listeners protocols.Listeners) error {
	defer s.closeIdleConnections()
	ingress := listeners.Streams[IngressListener]
	if ingress == nil {
		return errors.New("HTTP ingress listener is not open")
	}
	serves := []func(ctx context.Context) error{
		func(ctx context.Context) error {
			return s.ingress.Serve(logger.WithSubsystem(ctx, ingressSubsystem), ingress)
		},
	}
	if paired, ok := s.egress.Get(); ok {
		reference := listeners.Streams[protocols.ReferenceListener(paired.socket)]
		candidate := listeners.Streams[protocols.CandidateListener(paired.socket)]
		if reference == nil || candidate == nil {
			return errors.Errorf("HTTP egress listeners of socket %s are not open", paired.socket)
		}
		serves = append(serves, func(ctx context.Context) error {
			return paired.egress.Serve(logger.WithSubsystem(ctx, egressSubsystem), reference, candidate)
		})
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan error, len(serves))
	for _, serve := range serves {
		go func() { results <- serve(ctx) }()
	}
	errs := []error{<-results}
	cancel()
	for range len(serves) - 1 {
		errs = append(errs, <-results)
	}
	return errors.Join(errs...)
}

func (s *server) closeIdleConnections() {
	s.ingressTransport.CloseIdleConnections()
	if paired, ok := s.egress.Get(); ok {
		paired.transport.CloseIdleConnections()
	}
}
