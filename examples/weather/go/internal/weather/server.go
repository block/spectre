// Package weather serves the weather service's HTTP API.
package weather

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/alecthomas/errors"
)

// Server serves the endpoints migrated from the Python service.
type Server struct {
	server *http.Server
}

// NewServer routes requests to the migrated endpoints.
func NewServer(forecasts *Forecasts, locations *Locations) *Server {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/forecast", forecasts.GetForecast)
	mux.HandleFunc("GET /v1/users/{user_id}/locations", locations.ListLocations)
	// Flask answers unknown routes with this JSON body.
	mux.HandleFunc("/", func(writer http.ResponseWriter, _ *http.Request) {
		writeError(writer, http.StatusNotFound, "not found")
	})
	return &Server{server: &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}}
}

// Serve serves listener until ctx is done.
func (s *Server) Serve(ctx context.Context, listener net.Listener) error {
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := s.server.Shutdown(shutdown); err != nil { //nolint:contextcheck // shutdown outlives ctx
			slog.WarnContext(ctx, "Shutting down failed", "error", err)
		}
	}()
	err := s.server.Serve(listener)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return errors.Wrap(err, "serve HTTP")
}

// Listen listens on address, host:port or unix:<path>, replacing a stale socket.
func Listen(ctx context.Context, address string) (net.Listener, error) {
	var config net.ListenConfig
	path, isUnix := strings.CutPrefix(address, "unix:")
	if !isUnix {
		listener, err := config.Listen(ctx, "tcp", address)
		return listener, errors.Wrap(err, "listen")
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, errors.Wrap(err, "remove stale socket")
	}
	listener, err := config.Listen(ctx, "unix", path)
	return listener, errors.Wrap(err, "listen")
}

type errorResponse struct {
	Error string `json:"error"`
}

func writeError(writer http.ResponseWriter, status int, message string) {
	writeJSON(writer, status, errorResponse{Error: message})
}

func writeJSON[T any](writer http.ResponseWriter, status int, body T) {
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(status)
	if err := json.NewEncoder(writer).Encode(body); err != nil {
		slog.Warn("Writing response failed", "error", err)
	}
}
