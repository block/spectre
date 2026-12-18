package socket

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

// server relays the candidate's forwarded sockets and answers its discarded ones.
type server struct {
	sockets map[string]protocols.Socket
}

func newServer(sockets map[string]protocols.Socket) *server {
	return &server{sockets: sockets}
}

// Serve serves every socket until ctx ends or one fails, which stops the others.
// With no sockets, it waits for ctx.
func (s *server) Serve(ctx context.Context, listeners protocols.Listeners) error {
	ctx = logger.WithSubsystem(ctx, subsystem)
	if len(s.sockets) == 0 {
		<-ctx.Done()
		return nil
	}
	group, ctx := errgroup.WithContext(ctx)
	discarded := []httpservice.Binding{}
	for name, socket := range s.sockets {
		listener := listeners.Streams[protocols.CandidateListener(name)]
		switch socket.Policy {
		case protocols.Forward:
			group.Go(func() error { return forward(ctx, name, listener, netaddr.ParseListen(socket.Target.Address)) })
		case protocols.Discard:
			discarded = append(discarded, httpservice.NewBinding(listener, http.HandlerFunc(discard)))
		case protocols.Pair:
			return errors.Errorf("socket %s is paired, which the socket provider does not serve", name)
		}
	}
	if len(discarded) > 0 {
		lifecycle := httpservice.NewLifecycle(func(context.Context) {}, func() {}, func(context.Context) error { return nil })
		group.Go(func() error {
			return errors.Wrap(httpservice.Serve(ctx, httpservice.NewServeConfig(), discarded, lifecycle), "serve discarded sockets")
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
		logger.FromContext(request.Context()).DebugContext(request.Context(), "Could not answer a discarded request", "error", err)
	}
}
