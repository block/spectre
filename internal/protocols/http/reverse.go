package http

import (
	"context"
	"log/slog"
	nethttp "net/http"
	"net/http/httputil"
	"strings"

	"github.com/alecthomas/errors"

	"github.com/block/spectre/internal/baggage"
	"github.com/block/spectre/internal/httpservice"
	"github.com/block/spectre/internal/logger"
	"github.com/block/spectre/internal/netaddr"
)

// NewReverseProxy forwards requests to a backend target with trusted forwarding headers.
// A discarding proxy logs failures as candidate failures and writes no response.
func NewReverseProxy(ctx context.Context, target *netaddr.Endpoint, transport nethttp.RoundTripper, discard bool) (*httputil.ReverseProxy, error) {
	targetURL, isBackend := target.URL().Get()
	if !isBackend {
		return nil, errors.New("reverse proxy target is not a backend")
	}
	if configured, ok := transport.(*httpservice.Transport); ok {
		transport = configured.ForBackend(target)
	}
	return &httputil.ReverseProxy{
		Rewrite: func(request *httputil.ProxyRequest) {
			request.SetURL(targetURL)
			// A unix-socket backend is a mesh socket that routes by authority over
			// a fixed connection, so the inbound Host selects the upstream.
			if target.IsUnix() {
				request.Out.Host = request.In.Host
			}
			for name := range request.Out.Header {
				if strings.HasPrefix(nethttp.CanonicalHeaderKey(name), "X-Forwarded-") {
					request.Out.Header.Del(name)
				}
			}
			request.Out.Header.Del("X-Real-IP")
			// Only a forwarding point adds a request ID, so no sender ever chooses one.
			baggage.RemoveRequestID(request.Out.Header)
			request.SetXForwarded()
			// Drop X-Forwarded-Host so the inbound host is never forwarded as a hint.
			request.Out.Header.Del("X-Forwarded-Host")
		},
		Transport: transport,
		ErrorLog:  slog.NewLogLogger(logger.FromContext(ctx).Handler(), slog.LevelError),
		ErrorHandler: func(writer nethttp.ResponseWriter, request *nethttp.Request, err error) {
			log := logger.FromContext(request.Context())
			if discard {
				log.WarnContext(request.Context(), "Candidate request failed", "error", err)
				return
			}
			log.ErrorContext(request.Context(), "Reference request failed", "error", err)
			writer.WriteHeader(nethttp.StatusBadGateway)
		},
	}, nil
}
