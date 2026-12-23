// Package scripted is the Redis binding of the spectre script module. Scripts declare the shared
// rules for commands selected by pattern: map, match, compare, ignore and replacements.
package scripted

import (
	_ "embed"

	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/comparison/rules"
	"github.com/block/spectre/internal/model"
)

// Protocol is "redis".
const Protocol model.Protocol = "redis"

// TransactionRoute is the route of the MULTI blocks that pair as one.
const TransactionRoute model.Route = "MULTI"

//go:embed members.d.ts
var membersDeclaration string

//go:embed payloads.d.ts
var payloadsDeclaration string

// Handle reads the rules that scripts declared through the Redis binding. Only the Redis server holds it.
type Handle = javascript.Handle[Declarations, rules.Callbacks]

// Declarations are the Redis rules that scripts declare, selected by pattern, and the expiry
// tolerances in milliseconds of their compare rules.
type Declarations = rules.Declared[Selector, int64]

// NewBinding returns the Redis binding, which the script loader adds to its bindings, and the
// handle through which only the Redis server reads it.
func NewBinding() (javascript.Binding, Handle) {
	return javascript.NewBinding(Protocol, membersDeclaration, payloadsDeclaration, nil, define)
}
