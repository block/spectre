package scripted

import (
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/comparison/rules"
	"github.com/block/spectre/internal/protocols/mysql/normaliser"
)

// qualified is how scripts name egress.mysql in errors.
const qualified = "egress.mysql"

// define defines egress.mysql in one runtime. Calling it with a statement pattern starts a rule.
func define(scope *javascript.Scope) (javascript.Members[Declared, rules.Callbacks], error) {
	parser := normaliser.NewParser()
	builder := rules.NewBuilder(scope, rules.Options[Selector, struct{}]{
		Prefix:     "EgressMySQL",
		Optional:   true,
		Replaces:   true,
		ReplacedBy: true,
		Selector: func(pattern string) (Selector, error) {
			selector, err := newSelector(parser, pattern)
			selector.Replacement = true
			return selector, err
		},
	})
	mysql := builder.Start(qualified, "statement pattern", func(pattern string) (Selector, error) { return newSelector(parser, pattern) })
	return javascript.Members[Declared, rules.Callbacks]{
		Egress:   Some(mysql),
		Declared: builder.Declared,
		Instance: builder.Callbacks(),
	}, nil
}
