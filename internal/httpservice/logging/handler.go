// Package logging provides structured HTTP request logging middleware.
package logging

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/alecthomas/errors"

	"github.com/block/spectre/internal/logger"
)

// PatternFunc returns the route pattern a request matches, if any.
type PatternFunc func(request *http.Request) (pattern string, matched bool)

// Path names a request by its path. Use it only for SPECTRE's own APIs, whose
// paths carry no request data.
func Path(request *http.Request) (pattern string, matched bool) {
	return request.URL.Path, true
}

// Handler logs each request after delegating it to the next handler.
type Handler struct {
	next    http.Handler
	event   string
	pattern PatternFunc
}

// New constructs middleware that logs to the request context's logger under
// event, e.g. "received", naming each request by pattern instead of its path.
func New(next http.Handler, event string, pattern PatternFunc) *Handler {
	return &Handler{next: next, event: event, pattern: pattern}
}

// ServeHTTP logs, at debug level, the event, method, any matched pattern,
// response status, and elapsed time.
func (h *Handler) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	start := time.Now()
	response := newResponseWriter(writer)
	h.next.ServeHTTP(response, request)
	status := response.statusCode()
	if status == 0 {
		status = http.StatusOK
	}
	attributes := []slog.Attr{slog.String("event", h.event), slog.String("method", request.Method)}
	if pattern, matched := h.pattern(request); matched {
		attributes = append(attributes, slog.String("pattern", pattern))
	}
	attributes = append(attributes, slog.Int("status", status), slog.Duration("duration", time.Since(start)))
	logger.FromContext(request.Context()).LogAttrs(request.Context(), slog.LevelDebug, "HTTP request", attributes...)
}

// responseWriter records the first committed status while preserving optional HTTP APIs.
type responseWriter struct {
	http.ResponseWriter
	status int
}

func newResponseWriter(writer http.ResponseWriter) *responseWriter {
	return &responseWriter{ResponseWriter: writer}
}

func (w *responseWriter) statusCode() int {
	return w.status
}

func (w *responseWriter) WriteHeader(status int) {
	if w.status != 0 {
		return
	}
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *responseWriter) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	written, err := w.ResponseWriter.Write(data)
	return written, errors.Wrap(err, "write HTTP response")
}

// Flush preserves streaming support required by gRPC and reverse proxies.
func (w *responseWriter) Flush() {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *responseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}
