// Package javascripttest provides a script binding of a made-up protocol, for testing the
// code that every protocol shares without depending on a real protocol.
package javascripttest

import (
	_ "embed"

	. "github.com/alecthomas/types/optional"
	"github.com/grafana/sobek"

	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/model"
)

// Protocol is the protocol of the binding.
const Protocol model.Protocol = "fake"

//go:embed members.d.ts
var members string

// Binding returns a binding that adds egress.fake(pattern) to the script API. Its rules
// type-check their type arguments and have no other effect.
func Binding() javascript.Binding {
	binding, _ := javascript.NewBinding(
		Protocol,
		members,
		"",
		nil,
		func(scope *javascript.Scope) (javascript.Members[struct{}, struct{}], error) {
			runtime := scope.Runtime()
			egress := func(call sobek.FunctionCall) sobek.Value {
				scope.StringArgument(call, 0, "egress.fake", "pattern")
				rule := runtime.NewObject()
				err := rule.Set("match", func(call sobek.FunctionCall) sobek.Value {
					scope.TypeNameArgument(call, 0, "match", "type name")
					return sobek.Undefined()
				})
				if err != nil {
					panic(runtime.NewTypeError("define match: %v", err))
				}
				return rule
			}
			return javascript.Members[struct{}, struct{}]{
				Egress:   Some(runtime.ToValue(egress)),
				Declared: func() (struct{}, error) { return struct{}{}, nil },
			}, nil
		},
	)
	return binding
}
