package authz

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/alecthomas/errors"

	"github.com/block/spectre/internal/logger"
)

// handler denies each request the policy does not allow, and delegates the rest.
type handler struct {
	next   http.Handler
	policy *policy
}

// New compiles the policy that config names into middleware around next. Without a
// policy it returns next, so every request is allowed.
func New(ctx context.Context, config Config, next http.Handler) (http.Handler, error) {
	if config.Policy == "" {
		return next, nil
	}
	compiled, err := compile(ctx, config)
	if err != nil {
		return nil, errors.Wrapf(err, "load authorization policy %s", config.Policy)
	}
	return &handler{next: next, policy: compiled}, nil
}

// ServeHTTP answers 403 Forbidden when the policy returns anything but true, throws,
// or runs out of time. A reason from deny is logged, never sent to the client.
func (h *handler) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	ctx := request.Context()
	allowed, reason, err := h.policy.allow(ctx, request)
	if allowed && err == nil {
		h.next.ServeHTTP(writer, request)
		return
	}
	attributes := []slog.Attr{slog.String("method", request.Method), slog.String("path", request.URL.Path)}
	if denied, ok := reason.Get(); ok {
		attributes = append(attributes, slog.String("reason", denied))
	}
	if err != nil {
		attributes = append(attributes, slog.String("error", err.Error()))
	}
	logger.FromContext(ctx).LogAttrs(ctx, slog.LevelWarn, "Request denied by authorization policy", attributes...)
	http.Error(writer, http.StatusText(http.StatusForbidden), http.StatusForbidden)
}
