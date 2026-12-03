package engine

import (
	"context"

	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/schema"
)

// countingAcceptor counts each request before its acceptor decides it, so a
// request counts even when the engine refuses it.
type countingAcceptor struct {
	Acceptor
	requests  RequestCounter
	direction model.Direction
	side      model.Side
	protocol  model.Protocol
}

func newCountingAcceptor(acceptor Acceptor, requests RequestCounter, direction model.Direction, side model.Side,
	protocol model.Protocol,
) *countingAcceptor {
	return &countingAcceptor{Acceptor: acceptor, requests: requests, direction: direction, side: side, protocol: protocol}
}

func (a *countingAcceptor) ProcessRequest(ctx context.Context, requestID Option[RequestID], route model.Route, ignored Option[string],
	request func(ctx context.Context) (schema.Value, error),
) (Decision, error) {
	a.requests.CountRequest(a.direction, a.side, a.protocol, route)
	return a.Acceptor.ProcessRequest(ctx, requestID, route, ignored, request) //nolint:wrapcheck // The acceptor's own error.
}

// Bypassed counts the reference requests a server sends past the engine, such as those after a
// quarantine, so request counts still show all of the reference's traffic.
type Bypassed struct {
	requests  Option[RequestCounter]
	direction model.Direction
	protocol  model.Protocol
}

func newBypassed(requests Option[RequestCounter], direction model.Direction, protocol model.Protocol) Bypassed {
	return Bypassed{requests: requests, direction: direction, protocol: protocol}
}

// Count counts one reference request on route.
func (b Bypassed) Count(route model.Route) {
	if requests, ok := b.requests.Get(); ok {
		requests.CountRequest(b.direction, model.Reference, b.protocol, route)
	}
}
