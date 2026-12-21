package message

import (
	"context"

	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/comparison/rules"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/schema"
)

// Pairing is how a request that a claim or an offer builds pairs with the other side's.
type Pairing struct {
	Route model.Route
	// Payload is the request as the rule declares it, which compare rules check.
	Payload schema.Value
	// Paired is what pairs the request, as in ResolvedRequest.
	Paired schema.Value
	// Compare is the check, if the rule that decides requests to the pattern compares them.
	Compare Option[rules.ActionCompare]
	// Optional reports whether the candidate may leave out the reference's request.
	Optional bool
}

// Claim waits for the reference's reply to a request that a combine function built for source, and
// returns it decoded as reply.
type Claim func(ctx context.Context, source string, pairing Pairing, reply schema.TypeRef) (schema.Value, error)

// Offered is a reply that a replacement's using function gives the candidate's request to a target.
type Offered struct {
	Pairing Pairing
	Reply   schema.Value
}
