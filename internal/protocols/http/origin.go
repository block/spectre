package http

import (
	"context"
	nethttp "net/http"

	"github.com/alecthomas/errors"

	"github.com/block/spectre/internal/engine"
	"github.com/block/spectre/internal/future"
	"github.com/block/spectre/internal/protocols/http/message"
	"github.com/block/spectre/internal/schema"
)

// origin is a reference request as the rules resolved it. Its recording keeps it, so that claims
// decode the response as the request's and compare rules check the candidate against it.
type origin struct {
	method string
	header nethttp.Header
	// resolved is set once the engine has identified the request, whether or not that succeeded.
	resolved *future.Future[resolution]
}

// resolution is what the rules made of a reference request, or why they failed.
type resolution struct {
	request message.ResolvedRequest
	err     error
}

func newOrigin(method string, header nethttp.Header) *origin {
	return &origin{method: method, header: header.Clone(), resolved: future.New[resolution]()}
}

// sourceResponse decodes a response to the request as the type named by a script, for replacements to read.
func (o *origin) sourceResponse(decoder *message.Decoder, name schema.TypeRef, response message.Response) engine.Content {
	return decoder.SourceResponse(o.method, o.header, name, response)
}

// resolve records what the rules make of the request.
func (o *origin) resolve(request message.ResolvedRequest, err error) {
	o.resolved.Set(resolution{request: request, err: err})
}

// referencePayload returns the request once map rules mapped it.
func (o *origin) referencePayload(ctx context.Context) (schema.Value, error) {
	resolved, err := o.resolved.Wait(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "wait for the reference request")
	}
	if resolved.err != nil {
		return nil, resolved.err
	}
	payload, ok := resolved.request.Payload.Get()
	if !ok {
		return nil, errors.New("reference request has no payload")
	}
	return payload, nil
}
