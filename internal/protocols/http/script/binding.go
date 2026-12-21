package script

import (
	_ "embed"

	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/comparison/rules"
)

//go:embed members.d.ts
var membersDeclaration string

//go:embed payloads.d.ts
var payloadsDeclaration string

// Handle reads the rules that scripts declared through the HTTP binding, and runs their callbacks.
// Only the HTTP server holds it, and its zero value reads nothing.
type Handle = javascript.Handle[Declarations, Callbacks]

// Declarations are what scripts declare through the HTTP binding.
type Declarations struct {
	// Ingress are the ingress rules in declaration order.
	Ingress rules.Declared[IngressSelector, struct{}]
	// Egress are the egress rules in declaration order, followed by the sources and targets of
	// replacements as match rules.
	Egress rules.Declared[EgressSelector, struct{}]
}

// Callbacks are the script functions of the declared rules in one evaluator's runtime.
type Callbacks struct {
	Ingress rules.Callbacks
	Egress  rules.Callbacks
}

// New returns the HTTP binding, which the script loader adds to its bindings, and the
// handle through which only the HTTP server reads it.
func New() (javascript.Binding, Handle) {
	return javascript.NewBinding(
		Protocol,
		membersDeclaration,
		payloadsDeclaration,
		map[string]javascript.TypeArguments{
			"IngressHTTPRule." + rules.MapMethod:         javascript.TypeArgumentsEveryBody,
			"IngressHTTPRule." + rules.MatchMethod:       javascript.TypeArgumentsBody,
			"IngressHTTPRule." + rules.CompareMethod:     javascript.TypeArgumentsBody,
			"EgressHTTPRule." + rules.MapMethod:          javascript.TypeArgumentsEveryRequest,
			"EgressHTTPRule." + rules.MatchMethod:        javascript.TypeArgumentsRequest,
			"EgressHTTPRule." + rules.CompareMethod:      javascript.TypeArgumentsRequest,
			"EgressHTTPRule." + rules.ReplacesMethod:     javascript.TypeArgumentsEveryRequest,
			"EgressHTTPRule." + rules.ReplacedByMethod:   javascript.TypeArgumentsEveryRequest,
			"EgressHTTPCombination." + rules.UsingMethod: javascript.TypeArgumentsEveryRequest,
			"EgressHTTPSplit." + rules.UsingMethod:       javascript.TypeArgumentsEveryRequest,
		},
		define,
	)
}
