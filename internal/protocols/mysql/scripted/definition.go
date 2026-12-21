package scripted

import (
	. "github.com/alecthomas/types/optional"
	"github.com/grafana/sobek"

	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/comparison/rules"
	"github.com/block/spectre/internal/protocols/mysql/normaliser"
)

// qualified is how scripts name egress.mysql in errors.
const qualified = "egress.mysql"

// define defines egress.mysql in one runtime. Calling it with a statement pattern starts a rule.
func define(scope *javascript.Scope) (javascript.Members[Declared, rules.Callbacks], error) {
	runtime := scope.Runtime()
	parser := normaliser.NewParser()
	builder := rules.NewBuilder(scope, rules.Options[Selector, struct{}]{
		Prefix:       "EgressMySQL",
		Optional:     true,
		Replacements: true,
		Selector: func(pattern string) (Selector, error) {
			selector, err := newSelector(parser, pattern)
			selector.Replacement = true
			return selector, err
		},
	})
	mysql := runtime.ToValue(func(call sobek.FunctionCall) sobek.Value {
		if len(call.Arguments) != 1 {
			panic(runtime.NewTypeError("spectre.%s requires a statement pattern", qualified))
		}
		selector, err := newSelector(parser, scope.StringArgument(call, 0, qualified, "pattern"))
		if err != nil {
			panic(runtime.NewTypeError("spectre.%s: %v", qualified, err))
		}
		return builder.Rule(selector)
	})
	return javascript.Members[Declared, rules.Callbacks]{
		Egress:   Some(mysql),
		Declared: builder.Declared,
		Instance: builder.Callbacks(),
	}, nil
}
