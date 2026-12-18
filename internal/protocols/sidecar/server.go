package sidecar

import (
	"context"
	"io"
	"net/http"

	"github.com/alecthomas/errors"
	"golang.org/x/sync/errgroup"

	"github.com/block/spectre/internal/httpservice"
	"github.com/block/spectre/internal/logger"
	"github.com/block/spectre/internal/netaddr"
	"github.com/block/spectre/internal/protocols"
)

// server relays the candidate's forwarded sidecars and answers its discarded ones.
type server struct {
	config Config
}

func newServer(config Config) *server {
	return &server{config: config}
}

// Serve serves every sidecar listener until ctx ends or one fails, which stops the others.
// With no listeners, it waits for ctx.
func (s *server) Serve(ctx context.Context, listeners protocols.Listeners) error {
	ctx = logger.WithSubsystem(ctx, subsystem)
	if len(s.config.CandidateForward) == 0 && len(s.config.CandidateDiscard) == 0 {
		<-ctx.Done()
		return nil
	}
	group, ctx := errgroup.WithContext(ctx)
	for listen, sidecar := range s.config.CandidateForward {
		group.Go(func() error { return forward(ctx, listeners.Streams[listen], netaddr.ParseListen(sidecar)) })
	}
	if len(s.config.CandidateDiscard) > 0 {
		bindings := make([]httpservice.Binding, 0, len(s.config.CandidateDiscard))
		for _, listen := range s.config.CandidateDiscard {
			bindings = append(bindings, httpservice.NewBinding(listeners.Streams[listen], http.HandlerFunc(discard)))
		}
		lifecycle := httpservice.NewLifecycle(func(context.Context) {}, func() {}, func(context.Context) error { return nil })
		group.Go(func() error {
			return errors.Wrap(httpservice.Serve(ctx, httpservice.NewServeConfig(), bindings, lifecycle), "serve discarded sidecars")
		})
	}
	return errors.WithStack(group.Wait())
}

// discard reads a request and answers 200 with an empty JSON object, which clients such
// as tracing agents accept as sent. A client that goes away mid-request gets no answer.
func discard(writer http.ResponseWriter, request *http.Request) {
	if _, err := io.Copy(io.Discard, request.Body); err != nil {
		return
	}
	writer.Header().Set("Content-Type", "application/json")
	if _, err := writer.Write([]byte("{}")); err != nil {
		logger.FromContext(request.Context()).DebugContext(request.Context(), "Could not answer a discarded sidecar request", "error", err)
	}
}
