//go:build integration

package it

import (
	"testing"

	. "github.com/alecthomas/types/optional"
	"github.com/alicebob/miniredis/v2"
	goredis "github.com/redis/go-redis/v9"

	"github.com/block/spectre/internal/engine"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols"
	redisscripted "github.com/block/spectre/internal/protocols/redis/scripted"
	"github.com/block/spectre/internal/proxies"
)

const (
	redisProtocol = redisscripted.Protocol
	redisSocket   = "cache"
)

// Redis is the mirror's Redis socket: the server behind it, and the clients that reach it
// through the proxy as each service does.
type Redis struct {
	// Name identifies the paired dependency.
	Name string
	// Server is the Redis server that only the reference's commands reach.
	Server *miniredis.Miniredis
	// Reference speaks RESP3 and Candidate RESP2, as Ruby's redis-client and Jedis do.
	Reference *goredis.Client
	Candidate *goredis.Client
}

// newRedis is a Redis socket that Start opens.
func newRedis(name string) *Redis {
	return &Redis{Name: name}
}

// open starts the Redis server, and connects the clients through the proxy's listeners.
func (r *Redis) open(t *testing.T, _ *watch, listeners proxies.Listeners) proxyFlags {
	t.Helper()
	r.Server = miniredis.RunT(t)
	reference, candidate := openStreams(t, listeners, redisProtocol, r.Name)
	r.Reference = newRedisClient(t, reference.Addr().String(), 3)
	r.Candidate = newRedisClient(t, candidate.Addr().String(), 2)
	return proxyFlags{sockets: map[string]protocols.Socket{r.Name: {
		Policy: protocols.Pair, Protocol: redisProtocol, Reference: reference.Addr().String(), Candidate: candidate.Addr().String(),
		Target: protocols.Target{Address: r.Server.Addr()},
	}}}
}

// newRedisClient connects to address in a RESP version, without retrying failed commands.
func newRedisClient(t *testing.T, address string, protocol int) *goredis.Client {
	t.Helper()
	client := goredis.NewClient(&goredis.Options{Addr: address, Protocol: protocol, MaxRetries: -1})
	t.Cleanup(func() { _ = client.Close() })
	return client
}

// InTestRedisRequest wraps a command in the envelope that carries the ID of the one mirrored
// request the test stands in for, as services must.
func InTestRedisRequest(arguments ...any) []any { //nolint:noany // go-redis takes command arguments as any.
	return InRedisRequest(TestRequestID(), arguments...)
}

// InRedisRequest wraps a command in the envelope that carries a mirrored request's ID.
func InRedisRequest(requestID engine.RequestID, arguments ...any) []any { //nolint:noany // go-redis takes command arguments as any.
	return append([]any{"SPECTRE.EXEC", requestID.String()}, arguments...) //nolint:noany // As above.
}

// RedisQuarantine is the reason for Redis traffic of route that quarantined the candidate.
func RedisQuarantine(kind model.QuarantineKind, route string, detail string) model.QuarantineReason {
	return model.QuarantineReason{
		Kind:    kind,
		Traffic: Some(model.Traffic{Direction: model.Egress, Protocol: redisProtocol, Route: model.Route(route)}),
		Detail:  detail,
	}
}
