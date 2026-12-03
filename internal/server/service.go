package server

import (
	"context"
	"io"
	"net"
	"net/http"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"google.golang.org/protobuf/proto"

	"github.com/block/spectre/internal/httpservice/authz"
	"github.com/block/spectre/internal/httpservice/endearly"
	"github.com/block/spectre/internal/httpservice/health"
	"github.com/block/spectre/internal/httpservice/logging"
	"github.com/block/spectre/internal/logger"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/netaddr"
	"github.com/block/spectre/internal/server/storage"
	"github.com/block/spectre/internal/server/web"
	"github.com/block/spectre/internal/server/wire"
	pb "github.com/block/spectre/spectrepb"
	"github.com/block/spectre/spectrepb/spectrepbconnect"
)

const (
	// watchSpacing is the least time between a watch's listings, so that many
	// mirrors' keepalives cost one listing.
	watchSpacing = 500 * time.Millisecond
	// watchRefresh bounds how late a watch shows a state expiring.
	watchRefresh = 5 * time.Second
)

// Service serves the SPECTRE service API.
type Service struct {
	store  *storage.Repository
	config ServeConfig
}

// NewService returns a SPECTRE server that keeps mirror states and divergences
// in store, and lists state and call totals within their configured TTLs.
func NewService(store storage.Store, config ServeConfig) *Service {
	return &Service{store: storage.NewRepository(store), config: config}
}

// Handler serves the API and the web frontend.
func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	server := connect.NewServer()
	spectrepbconnect.RegisterSpectreServiceHandler(server, s)
	connecthttp.Mount(mux, server)
	// Connect mounts each service's own path, so the frontend takes the rest.
	mux.Handle("/", web.Handler())
	return mux
}

// Update keeps the state a mirror streams. Every message stores the whole state,
// and a state or quarantine also records the divergence of each quarantine.
func (s *Service) Update(ctx context.Context, updates spectrepbconnect.SpectreServiceUpdateServerStream) (*pb.UpdateResponse, error) {
	var state Option[model.State]
	var measured time.Time
	for {
		message, err := updates.Receive()
		if errors.Is(err, io.EOF) {
			return &pb.UpdateResponse{}, nil
		}
		if err != nil {
			return nil, errors.WithStack(err)
		}
		current, err := nextState(state, message)
		if err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, err.Error()).WithCause(err)
		}
		now := time.Now()
		if message.GetState() != nil {
			measured = now
		}
		state = Some(current)
		// The mirror measured its uptime when it sent the whole state.
		stored := current
		stored.Uptime += now.Sub(measured)
		kind := model.CallsReport
		if message.GetKeepalive() != nil {
			kind = model.Keepalive
		} else if message.GetState() != nil || message.GetQuarantine() != nil {
			kind = model.StateReport
		}
		if err := s.store.Observe(ctx, stored, now, now.Add(-s.config.CallsTTL), kind); err != nil {
			return nil, connect.NewError(connect.CodeUnavailable, err.Error()).WithCause(err)
		}
	}
}

// ListDivergences returns the states of the mirrors that sent an update within
// the TTL, and every recorded divergence.
func (s *Service) ListDivergences(ctx context.Context, request *pb.ListDivergencesRequest) (*pb.ListDivergencesResponse, error) {
	return s.list(ctx, wire.FilterFromMessage(request))
}

// WatchDivergences sends what ListDivergences returns whenever it changes. A
// state expires without any write, so it also lists again every watchRefresh.
func (s *Service) WatchDivergences(ctx context.Context, request *pb.WatchDivergencesRequest, stream spectrepbconnect.SpectreServiceWatchDivergencesServerStream) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// Subscribing before the first listing means no change can fall between them.
	changes, err := s.store.Changes(ctx)
	if err != nil {
		return connect.NewError(connect.CodeUnavailable, err.Error()).WithCause(err)
	}
	filter := wire.FilterFromMessage(request.GetFilter())
	refresh := time.NewTicker(watchRefresh)
	defer refresh.Stop()
	var sent *pb.ListDivergencesResponse
	for {
		snapshot, err := s.list(ctx, filter)
		if err != nil {
			return err
		}
		if !proto.Equal(snapshot, sent) {
			if err := stream.Send(&pb.WatchDivergencesResponse{Snapshot: snapshot}); err != nil {
				return errors.WithStack(err)
			}
			sent = snapshot
		}
		// Changes that arrive meanwhile coalesce into one pending signal.
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(watchSpacing):
		}
		select {
		case <-ctx.Done():
			return nil
		case <-changes:
		case <-refresh.C:
		}
	}
}

// list returns the filtered status, forgetting states and calls past their TTLs.
func (s *Service) list(ctx context.Context, filter model.DivergenceFilter) (*pb.ListDivergencesResponse, error) {
	now := time.Now()
	status, err := s.store.List(ctx, now.Add(-s.config.StateTTL), now.Add(-s.config.CallsTTL))
	if err != nil {
		return nil, connect.NewError(connect.CodeUnavailable, err.Error()).WithCause(err)
	}
	return wire.ListResponse(status.Filter(filter)), nil
}

// ClearDivergences removes the divergences of one service environment.
func (s *Service) ClearDivergences(ctx context.Context, request *pb.ClearDivergencesRequest) (*pb.ClearDivergencesResponse, error) {
	service, environment := request.GetService(), request.GetEnvironment()
	if service == "" || environment == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, "clearing divergences needs a service and environment")
	}
	now := time.Now()
	if err := s.store.Clear(ctx, service, environment, now, now.Add(-s.config.CallsTTL)); err != nil {
		return nil, connect.NewError(connect.CodeUnavailable, err.Error()).WithCause(err)
	}
	return &pb.ClearDivergencesResponse{}, nil
}

// Serve runs a SPECTRE server until ctx is cancelled. Mesh mTLS secures it, so it serves
// plaintext HTTP/1 and unencrypted HTTP/2; an optional policy authorizes each API request.
func Serve(ctx context.Context, config ServeConfig) error {
	listener, err := netaddr.ParseListen(config.Listen).Listen(ctx)
	if err != nil {
		return errors.Wrap(err, "listen for SPECTRE server requests")
	}
	return ServeListener(ctx, config, listener)
}

// ServeListener runs a SPECTRE server on listener, ignoring the configured
// address, until ctx is cancelled. It closes listener.
func ServeListener(ctx context.Context, config ServeConfig, listener net.Listener) error {
	store, err := storage.Open(ctx, config.Storage)
	if err != nil {
		return errors.Join(errors.Wrap(err, "open state storage"), listener.Close())
	}
	defer store.Close()
	api, err := authz.New(ctx, config.Authz, NewService(store, config).Handler())
	if err != nil {
		return errors.Join(err, listener.Close())
	}
	// Health endpoints answer before the policy runs, so probes need no authorization. Ending
	// streams early also covers requests the policy denies, so it wraps the policy too.
	handler := health.New(logging.New(endearly.New(api), logger.EventReceived))
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetHTTP2(true)
	protocols.SetUnencryptedHTTP2(true)
	server := &http.Server{
		Handler:           handler,
		Protocols:         protocols,
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return context.WithoutCancel(ctx) },
	}
	stop := context.AfterFunc(ctx, func() {
		handler.SetReady(false)
		_ = server.Close() //nolint:errcheck // Close only reports listener errors, and the server is stopping.
	})
	defer stop()
	handler.SetReady(true)
	logger.FromContext(ctx).InfoContext(ctx, "SPECTRE server listening", "address", listener.Addr().String())
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return errors.Wrap(err, "serve SPECTRE server requests")
	}
	return nil
}

// nextState applies a streamed update to the state a stream has built. A
// stream must begin with the whole state, and a keepalive leaves it as it is.
func nextState(state Option[model.State], message *pb.UpdateRequest) (model.State, error) {
	current, started := state.Get()
	if message.GetKeepalive() != nil {
		if !started {
			return model.State{}, errors.New("an update stream must begin with the mirror's state")
		}
		return current, nil
	}
	update, err := wire.UpdateFromMessage(message)
	if err != nil {
		return model.State{}, errors.WithStack(err)
	}
	switch update := update.(type) {
	case model.State:
		return update, nil
	case model.QuarantineUpdate:
		if !started {
			return model.State{}, errors.New("an update stream must begin with the mirror's state")
		}
		return current.Quarantined(update.Direction, update.Quarantine), nil
	case model.Calls:
		if !started {
			return model.State{}, errors.New("an update stream must begin with the mirror's state")
		}
		current.Calls = update
		return current, nil
	case model.Requests:
		if !started {
			return model.State{}, errors.New("an update stream must begin with the mirror's state")
		}
		current.Requests = update
		return current, nil
	}
	return current, nil
}
