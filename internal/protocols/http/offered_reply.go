package http

import (
	"context"

	"github.com/block/spectre/internal/schema"
)

// offeredReply is a reply that a replacement builds for the reference's request to a target, which a
// candidate request to the target claims. It holds no resources.
type offeredReply struct {
	// request is the target request as its rule declares it.
	request schema.Value
	reply   schema.Value
}

func newOfferedReply(request, reply schema.Value) *offeredReply {
	return &offeredReply{request: request, reply: reply}
}

func (o *offeredReply) Release() {}

// answer is the reply to give the candidate's request.
func (o *offeredReply) answer() schema.Value {
	return o.reply
}

//nolint:unparam // Implements referenceRaw.
func (o *offeredReply) referencePayload(context.Context) (schema.Value, error) {
	return o.request, nil
}
