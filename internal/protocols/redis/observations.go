package redis

import (
	"context"
	"sync"

	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols/redis/command"
	"github.com/block/spectre/internal/protocols/redis/resp"
)

// observation is a relayed reply and the command whose session effects must be followed in order.
type observation struct {
	answered pending
	reply    resp.Value
	size     int
}

// observations keeps script execution off the reference relay, bounding queued replies by its budget.
type observations struct {
	server *Server
	follow func(answered pending, reply resp.Value)
	mu     sync.Mutex
	queue  []observation
	closed bool
	wake   chan struct{}
}

func newObservations(server *Server, follow func(answered pending, reply resp.Value)) *observations {
	return &observations{server: server, follow: follow, wake: make(chan struct{}, 1)}
}

func (o *observations) add(ctx context.Context, answered pending, reply resp.Value) {
	if !o.server.offering() {
		return
	}
	size := reply.Size()
	for _, argument := range answered.sent.Arguments {
		size += len(argument)
	}
	observed := observation{answered: answered, reply: reply, size: size}
	if !o.server.reserve(observed.size) {
		//nolint:typeboundary // An unobserved command is routed by name, without keys.
		route := model.Route(command.Name(answered.sent.Arguments))
		o.server.quarantine(ctx, model.QuarantineCapacity, route, "queued Redis replies exceed the Redis saved replies size")
		return
	}
	o.mu.Lock()
	o.queue = append(o.queue, observed)
	o.mu.Unlock()
	o.signal()
}

func (o *observations) close() {
	o.mu.Lock()
	o.closed = true
	o.mu.Unlock()
	o.signal()
}

func (o *observations) signal() {
	select {
	case o.wake <- struct{}{}:
	default:
	}
}

func (o *observations) run() {
	for range o.wake {
		o.mu.Lock()
		queued, closed := o.queue, o.closed
		o.queue = nil
		o.mu.Unlock()
		for index, each := range queued {
			queued[index] = observation{}
			o.server.release(each.size)
			if o.server.offering() {
				o.follow(each.answered, each.reply)
			}
		}
		if closed {
			return
		}
	}
}
