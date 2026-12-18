package http

import (
	"context"
	"io"
	nethttp "net/http"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/httpservice"
	"github.com/block/spectre/internal/logger"
	"github.com/block/spectre/internal/protocols"
)

const (
	// The log subsystems of the proxies and the discarded sockets.
	ingressSubsystem = "ingress"
	egressSubsystem  = "egress"
	discardSubsystem = "discard"
)

// namedIngress is the ingress of an [ingress.<name>] table whose listener it serves, with its
// backend transport.
type namedIngress struct {
	ingress   *Ingress
	name      string
	transport *httpservice.Transport
}

// pairedEgress is egress on the paired socket whose listeners it serves, with its backend transport.
type pairedEgress struct {
	egress    *Egress
	socket    string
	transport *httpservice.Transport
}

// server serves any ingress, egress and discarded sockets together, and stops them all when
// one stops. Ingress stays unready until both backends accept, so no mirrored traffic starts early.
type server struct {
	ingress   Option[namedIngress]
	egress    Option[pairedEgress]
	discarded []string
}

// newServer serves ingress, egress and the discarded sockets, and closes the idle connections
// of the transports once they stop.
func newServer(ingress Option[namedIngress], egress Option[pairedEgress], discarded []string) *server {
	return &server{ingress: ingress, egress: egress, discarded: discarded}
}

// Serve runs the proxies until ctx is done or one fails, then stops the others. With nothing
// to serve, it waits for ctx.
func (s *server) Serve(ctx context.Context, listeners protocols.Listeners) error {
	defer s.closeIdleConnections()
	serves, err := s.serves(listeners)
	if err != nil {
		return err
	}
	if len(serves) == 0 {
		<-ctx.Done()
		return nil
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

// serveFunc serves one part of the server until ctx is done.
type serveFunc func(ctx context.Context) error

// serves returns a function that serves each of ingress, egress and the discarded sockets
// that the server has, on its listeners.
func (s *server) serves(listeners protocols.Listeners) ([]serveFunc, error) {
	serves := []serveFunc{}
	for _, part := range []func(protocols.Listeners) ([]serveFunc, error){s.serveIngress, s.serveEgress, s.serveDiscarded} {
		more, err := part(listeners)
		if err != nil {
			return nil, err
		}
		serves = append(serves, more...)
	}
	return serves, nil
}

// serveIngress serves any ingress on the listener of its table.
func (s *server) serveIngress(listeners protocols.Listeners) ([]serveFunc, error) {
	named, ok := s.ingress.Get()
	if !ok {
		return nil, nil
	}
	listener := listeners.Streams[protocols.IngressListener(named.name)]
	if listener == nil {
		return nil, errors.Errorf("HTTP listener of ingress %s is not open", named.name)
	}
	return []serveFunc{func(ctx context.Context) error {
		return named.ingress.Serve(logger.WithSubsystem(ctx, ingressSubsystem), listener)
	}}, nil
}

// serveEgress serves any egress on the listeners of its paired socket.
func (s *server) serveEgress(listeners protocols.Listeners) ([]serveFunc, error) {
	paired, ok := s.egress.Get()
	if !ok {
		return nil, nil
	}
	reference := listeners.Streams[protocols.ReferenceListener(paired.socket)]
	candidate := listeners.Streams[protocols.CandidateListener(paired.socket)]
	if reference == nil || candidate == nil {
		return nil, errors.Errorf("HTTP egress listeners of socket %s are not open", paired.socket)
	}
	return []serveFunc{func(ctx context.Context) error {
		return paired.egress.Serve(logger.WithSubsystem(ctx, egressSubsystem), reference, candidate)
	}}, nil
}

// serveDiscarded answers the discarded sockets on their candidate listeners.
func (s *server) serveDiscarded(listeners protocols.Listeners) ([]serveFunc, error) {
	if len(s.discarded) == 0 {
		return nil, nil
	}
	bindings := []httpservice.Binding{}
	for _, name := range s.discarded {
		listener := listeners.Streams[protocols.CandidateListener(name)]
		if listener == nil {
			return nil, errors.Errorf("HTTP listener of discarded socket %s is not open", name)
		}
		bindings = append(bindings, httpservice.NewBinding(listener, nethttp.HandlerFunc(discard)))
	}
	return []serveFunc{func(ctx context.Context) error {
		lifecycle := httpservice.NewLifecycle(func(context.Context) {}, func() {}, func(context.Context) error { return nil })
		err := httpservice.Serve(logger.WithSubsystem(ctx, discardSubsystem), httpservice.NewServeConfig(), bindings, lifecycle)
		return errors.Wrap(err, "serve discarded sockets")
	}}, nil
}

func (s *server) closeIdleConnections() {
	if named, ok := s.ingress.Get(); ok {
		named.transport.CloseIdleConnections()
	}
	if paired, ok := s.egress.Get(); ok {
		paired.transport.CloseIdleConnections()
	}
}

// discard reads a request and answers 200 with an empty JSON object, which clients such
// as tracing agents accept as sent. A client that goes away mid-request gets no answer.
func discard(writer nethttp.ResponseWriter, request *nethttp.Request) {
	if _, err := io.Copy(io.Discard, request.Body); err != nil {
		return
	}
	writer.Header().Set("Content-Type", "application/json")
	if _, err := writer.Write([]byte("{}")); err != nil {
		logger.FromContext(request.Context()).DebugContext(request.Context(), "Could not answer a discarded request", "error", err)
	}
}
