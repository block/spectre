package socket

import (
	"context"
	"io"
	"net/http"

	"github.com/alecthomas/errors"

	"github.com/block/spectre/internal/httpservice"
	"github.com/block/spectre/internal/logger"
	"github.com/block/spectre/internal/protocols"
)

// server answers the candidate's discarded sockets.
type server struct {
	sockets map[string]protocols.Socket
}

func newServer(sockets map[string]protocols.Socket) *server {
	return &server{sockets: sockets}
}

// Serve answers every socket until ctx ends or one fails. With no sockets, it waits for ctx.
func (s *server) Serve(ctx context.Context, listeners protocols.Listeners) error {
	ctx = logger.WithSubsystem(ctx, subsystem)
	if len(s.sockets) == 0 {
		<-ctx.Done()
		return nil
	}
	discarded := []httpservice.Binding{}
	for name := range s.sockets {
		discarded = append(discarded, httpservice.NewBinding(listeners.Streams[protocols.CandidateListener(name)], http.HandlerFunc(discard)))
	}
	lifecycle := httpservice.NewLifecycle(func(context.Context) {}, func() {}, func(context.Context) error { return nil })
	return errors.Wrap(httpservice.Serve(ctx, httpservice.NewServeConfig(), discarded, lifecycle), "serve discarded sockets")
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
