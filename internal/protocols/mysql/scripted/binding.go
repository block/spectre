package scripted

import (
	_ "embed"

	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/comparison/rules"
)

//go:embed members.d.ts
var membersDeclaration string

//go:embed payloads.d.ts
var payloadsDeclaration string

// Declared are the rules that scripts declare through the MySQL binding. Its rules have no tolerances.
type Declared = rules.Declared[Selector, struct{}]

// Handle reads the rules that scripts declared through the MySQL binding, and runs their
// functions. Only the MySQL server holds it, and its zero value reads nothing.
type Handle = javascript.Handle[Declared, rules.Callbacks]

// NewBinding returns the MySQL binding, which the script loader adds to its bindings, and the
// handle through which only the MySQL server reads it.
func NewBinding() (javascript.Binding, Handle) {
	return javascript.NewBinding(
		Protocol,
		membersDeclaration,
		payloadsDeclaration,
		map[string]javascript.TypeArguments{
			"EgressMySQLRule." + rules.ReplacesMethod:   javascript.TypeArgumentsCheckOnly,
			"EgressMySQLRule." + rules.ReplacedByMethod: javascript.TypeArgumentsCheckOnly,
		},
		define,
	)
}
