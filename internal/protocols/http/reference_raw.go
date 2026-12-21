package http

import (
	"context"

	"github.com/block/spectre/internal/engine"
	"github.com/block/spectre/internal/schema"
)

// referenceRaw is what the engine hands a candidate request that claims a reference request's reply.
type referenceRaw interface {
	engine.Raw
	// referencePayload is the reference's request as its rule declares it.
	referencePayload(ctx context.Context) (schema.Value, error)
}
