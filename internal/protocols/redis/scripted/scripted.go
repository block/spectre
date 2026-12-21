// Package scripted is the Redis binding of the spectre script module. Scripts declare rules
// that name the routes of commands by pattern, and say how each side's commands pair: by their
// payload or a normalised one, by name and first key then compared, or answered by replacement.
package scripted

import (
	_ "embed"

	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/comparison/javascript"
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
type Handle = javascript.Handle[Declarations, Callbacks]

// Declarations are the Redis rules that scripts declare, in declaration order.
type Declarations struct {
	Rules []Rule
}

// Rule says what happens to the commands its pattern matches.
type Rule struct {
	Pattern string
	// Optional lets the candidate leave out the reference's commands that the rule matches.
	Optional bool
	Action   Action
}

// Action is what a rule does with the commands it selects.
//
//sumtype:decl
type Action interface {
	action()
}

// ActionMatch pairs commands by their payload, or by what a normalise function returns for it.
type ActionMatch struct {
	// Normalise is the index of the rule's normalise function, if it has one.
	Normalise Option[int]
}

// ActionMap maps each side's commands with a function, then applies the later rules to the result.
type ActionMap struct {
	Callback int
}

// ActionCompare pairs commands by name and first key, then checks the rest: equal but for
// an expiry within ExpireMs, or as the compare function at Callback says.
type ActionCompare struct {
	ExpireMs Option[int64]
	Callback Option[int]
}

// ActionIgnore never pairs the reference's commands.
type ActionIgnore struct{}

// ActionCombine answers a candidate command from the reference's commands of Sources, with the
// using function at Replacement.
type ActionCombine struct {
	Replacement int
	Sources     []string
}

// ActionSplit offers the reply of a reference command to the candidate's commands of Commands,
// with the using function at Replacement.
type ActionSplit struct {
	Replacement int
	Commands    []string
}

func (ActionMatch) action()   {}
func (ActionMap) action()     {}
func (ActionCompare) action() {}
func (ActionIgnore) action()  {}
func (ActionCombine) action() {}
func (ActionSplit) action()   {}

// NewBinding returns the Redis binding, which the script loader adds to its bindings, and the
// handle through which only the Redis server reads it.
func NewBinding() (javascript.Binding, Handle) {
	return javascript.NewBinding(Protocol, membersDeclaration, payloadsDeclaration, nil, define)
}
