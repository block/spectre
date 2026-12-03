// Package reporter streams a mirror's state to the SPECTRE server.
//
// Each stream starts with the whole state, so one can fail without losing any.
// Failed streams retry with backoff; aged ones are replaced to spread load.
package reporter

import (
	"context"
	"crypto/rand"
	mathrand "math/rand/v2"
	"time"

	"github.com/alecthomas/errors"

	"github.com/block/spectre/internal"
	"github.com/block/spectre/internal/logger"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/server/client"
)

// Config configures how a mirror reports to the SPECTRE server.
type Config struct {
	Client            client.Config `embed:""`
	KeepaliveInterval time.Duration `name:"server-keepalive-interval" default:"30s" help:"How often to send changed counts, or else a keepalive, on a stream to the SPECTRE server that is otherwise quiet."`
	StreamMaxAge      time.Duration `name:"server-stream-max-age" default:"10m" help:"How long a stream to the SPECTRE server lasts, with jitter, before it is replaced, so streams spread across servers."`
	Service           string        `required:"" help:"Service the mirror runs, reported to the SPECTRE server."`
	Environment       string        `required:"" help:"Environment the mirror runs in, such as production-us-west-2, reported to the SPECTRE server."`
	Revision          string        `required:"" help:"Commit of the candidate the mirror runs, reported to the SPECTRE server."`
}

// Validate checks that the stream intervals are positive.
func (c Config) Validate() error {
	if c.KeepaliveInterval <= 0 || c.StreamMaxAge <= 0 {
		return errors.New("server keepalive interval and stream max age must be positive")
	}
	return nil
}

// Retries of a failed stream back off between these delays.
const (
	minRetryDelay = time.Second
	maxRetryDelay = time.Minute
)

// Source is a proxy whose quarantine a mirror reports.
type Source struct {
	Direction model.Direction
	// Quarantined receives the proxy's quarantine once, when it begins.
	Quarantined <-chan model.Quarantine
}

// Reporter streams a mirror's state to the SPECTRE server.
type Reporter struct {
	config  Config
	client  *client.Client
	sources []Source
	// calls returns the requests the ingress proxy has received on each route.
	calls func() model.Calls
	// requests returns the requests each side has sent through each proxy while it mirrored.
	requests func() model.Requests
	started  time.Time
	run      string
	// quarantines belongs to the goroutine that runs streams.
	quarantines map[model.Direction]model.Quarantine
}

// New reports the state of a mirror, its counts, and its sources through server.
func New(config Config, server *client.Client, calls func() model.Calls, requests func() model.Requests, sources ...Source) *Reporter {
	return &Reporter{
		config:      config,
		client:      server,
		sources:     sources,
		calls:       calls,
		requests:    requests,
		started:     time.Now(),
		run:         rand.Text(),
		quarantines: map[model.Direction]model.Quarantine{},
	}
}

// Run keeps a stream open until ctx ends, replacing it when it fails, with
// backoff, or when it ages. Failures are only logged.
func (r *Reporter) Run(ctx context.Context) {
	// Each source sends once, so sending never blocks.
	quarantines := make(chan model.QuarantineUpdate, len(r.sources))
	for _, source := range r.sources {
		go forward(ctx, source, quarantines)
	}
	delay := minRetryDelay
	for {
		opened := time.Now()
		err := r.stream(ctx, quarantines)
		if ctx.Err() != nil {
			return
		}
		// Only consecutive quick failures back off further.
		if err == nil || time.Since(opened) > maxRetryDelay {
			delay = minRetryDelay
		}
		if err == nil {
			continue
		}
		wait := jitter(delay)
		logger.FromContext(ctx).WarnContext(ctx, "Lost the stream to the SPECTRE server", "error", err, "retry", wait)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		delay = min(delay*2, maxRetryDelay)
	}
}

// stream sends on one stream until it fails or ctx ends. It returns nil once
// the stream ages and the server accepts it closing.
func (r *Reporter) stream(ctx context.Context, quarantines <-chan model.QuarantineUpdate) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	updates, err := r.client.OpenUpdates(ctx)
	if err != nil {
		return errors.Wrap(err, "open stream")
	}
	state := r.state()
	if err := updates.Send(state); err != nil {
		return failed(updates, err)
	}
	sentCalls, sentRequests := state.Calls, state.Requests
	keepalive := time.NewTimer(r.config.KeepaliveInterval)
	defer keepalive.Stop()
	age := time.NewTimer(jitter(r.config.StreamMaxAge))
	defer age.Stop()
	for {
		select {
		case <-ctx.Done():
			cancel()
			_ = updates.CloseAndReceive() //nolint:errcheck // Cancelling has already aborted the stream.
			return errors.WithStack(ctx.Err())
		case <-age.C:
			return errors.Wrap(updates.CloseAndReceive(), "close aged stream")
		case <-keepalive.C:
			err = r.sendCounts(updates, &sentCalls, &sentRequests)
		case update := <-quarantines:
			// Recorded first, so the next stream's state holds it if this send fails.
			r.quarantines[update.Direction] = update.Quarantine
			err = updates.Send(update)
		}
		if err != nil {
			return failed(updates, err)
		}
		keepalive.Reset(r.config.KeepaliveInterval)
	}
}

// state returns the mirror's whole state, to send at once.
func (r *Reporter) state() model.State {
	return model.State{
		Service:        r.config.Service,
		Environment:    r.config.Environment,
		Revision:       r.config.Revision,
		SpectreVersion: internal.Version,
		Uptime:         time.Since(r.started),
		Run:            r.run,
		Quarantines:    r.quarantines,
		Calls:          r.calls(),
		Requests:       r.requests(),
	}
}

// sendCounts sends each count that differs from what was sent, or else a keepalive.
func (r *Reporter) sendCounts(updates *client.Updates, calls *model.Calls, requests *model.Requests) error {
	sent := false
	if current := r.calls(); !current.Equal(*calls) {
		if err := updates.Send(current); err != nil {
			return errors.WithStack(err)
		}
		*calls, sent = current, true
	}
	if current := r.requests(); !current.Equal(*requests) {
		if err := updates.Send(current); err != nil {
			return errors.WithStack(err)
		}
		*requests, sent = current, true
	}
	if sent {
		return nil
	}
	return errors.WithStack(updates.Keepalive())
}

// forward sends the source's quarantine to quarantines once it begins.
func forward(ctx context.Context, source Source, quarantines chan<- model.QuarantineUpdate) {
	select {
	case quarantine := <-source.Quarantined:
		quarantines <- model.QuarantineUpdate{Direction: source.Direction, Quarantine: quarantine}
	case <-ctx.Done():
	}
}

// failed closes a stream whose send failed. A send fails once the server has
// ended the stream, and closing returns why it did.
func failed(updates *client.Updates, err error) error {
	if closeErr := updates.CloseAndReceive(); closeErr != nil {
		return errors.Wrap(closeErr, "stream ended")
	}
	return errors.Wrap(err, "send on stream")
}

// jitter returns a random duration between half of d and d.
func jitter(d time.Duration) time.Duration {
	return d/2 + mathrand.N(d/2+1)
}
