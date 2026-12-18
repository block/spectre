package launchdarkly

import (
	"context"
	"io"
	"net/http"
	"net/http/httputil"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/httpservice"
	"github.com/block/spectre/internal/logger"
	"github.com/block/spectre/internal/netaddr"
	"github.com/block/spectre/internal/protocols"
)

// server serves the relay on the forwarded socket's candidate listener.
type server struct {
	// socket names the forwarded socket, which keys its listener.
	socket string
	relay  Option[*relay]
}

func newServer(socket string, relay Option[*relay]) *server {
	return &server{socket: socket, relay: relay}
}

// Serve relays the candidate's LaunchDarkly traffic until ctx ends. Without a socket, it waits for ctx.
func (s *server) Serve(ctx context.Context, listeners protocols.Listeners) error {
	ctx = logger.WithSubsystem(ctx, subsystem)
	relay, ok := s.relay.Get()
	if !ok {
		<-ctx.Done()
		return nil
	}
	listener := listeners.Streams[protocols.CandidateListener(s.socket)]
	streams, stopStreams := context.WithCancel(context.WithoutCancel(ctx))
	defer stopStreams()
	lifecycle := httpservice.NewLifecycle(func(context.Context) {}, stopStreams, func(context.Context) error { return nil })
	binding := httpservice.NewBinding(listener, relay.handler(streams))
	return errors.Wrap(httpservice.Serve(ctx, httpservice.NewServeConfig(), []httpservice.Binding{binding}, lifecycle), "serve LaunchDarkly socket")
}

// relay sends the candidate's flag reads on to LaunchDarkly, and drops its analytics events.
type relay struct {
	proxy *httputil.ReverseProxy
}

func newRelay(ctx context.Context, target *netaddr.Endpoint) *relay {
	targetURL, _ := target.URL().Get()
	transport := httpservice.NewTransport(httpservice.NewTransportConfig()).ForBackend(target)
	log := logger.FromContext(logger.WithSubsystem(ctx, subsystem))
	return &relay{proxy: &httputil.ReverseProxy{
		Rewrite: func(request *httputil.ProxyRequest) {
			request.SetURL(targetURL)
			// A unix-socket target is a sidecar that may route by authority, so the inbound Host selects it.
			if target.IsUnix() {
				request.Out.Host = request.In.Host
			}
		},
		Transport: transport,
		ErrorHandler: func(writer http.ResponseWriter, request *http.Request, err error) {
			log.WarnContext(request.Context(), "Candidate LaunchDarkly read failed", "error", err)
			writer.WriteHeader(http.StatusBadGateway)
		},
	}}
}

// handler serves the candidate's requests. Flag streams end when streams does, so shutdown
// need not wait for them.
func (r *relay) handler(streams context.Context) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.Method {
		case http.MethodGet, http.MethodHead:
			ctx, cancel := context.WithCancel(request.Context())
			defer context.AfterFunc(streams, cancel)()
			defer cancel()
			r.proxy.ServeHTTP(writer, request.WithContext(ctx))
		case http.MethodPost:
			dropEvents(writer, request)
		default:
			http.Error(writer, "SPECTRE relays only LaunchDarkly's flag reads and events", http.StatusMethodNotAllowed)
		}
	})
}

// dropEvents reads posted analytics events and answers 202, as LaunchDarkly accepts them.
func dropEvents(writer http.ResponseWriter, request *http.Request) {
	if _, err := io.Copy(io.Discard, request.Body); err != nil {
		return
	}
	logger.FromContext(request.Context()).DebugContext(request.Context(), "Dropped candidate LaunchDarkly events")
	writer.WriteHeader(http.StatusAccepted)
}
