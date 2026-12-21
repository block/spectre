package script

import (
	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"github.com/grafana/sobek"

	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/comparison/rules"
)

// The objects and methods, as scripts name them.
const (
	ingressPrefix = "IngressEvent"
	egressPrefix  = "EgressEvent"
	pairsMethod   = "pairs"
	payloadMethod = "payload"
)

type builder = rules.Builder[Selector, Tolerance]

// definition defines the event binding's members in one runtime.
type definition struct {
	scope   *javascript.Scope
	runtime *sobek.Runtime
}

func newDefinition(scope *javascript.Scope) definition {
	return definition{scope: scope, runtime: scope.Runtime()}
}

func define(scope *javascript.Scope) (javascript.Members[Declarations, Callbacks], error) {
	d := newDefinition(scope)
	ingress := rules.NewBuilder(scope, d.options(ingressPrefix, false, true))
	egress := rules.NewBuilder(scope, d.options(egressPrefix, true, false))
	return javascript.Members[Declarations, Callbacks]{
		Ingress: Some(ingress.Start("ingress.event", "event type", newSelector)),
		Egress:  Some(egress.Start("egress.event", "event type", newSelector)),
		Declared: func() (Declarations, error) {
			ingressRules, ingressErr := ingress.Declared()
			egressRules, egressErr := egress.Declared()
			return Declarations{Ingress: ingressRules, Egress: egressRules}, errors.Join(ingressErr, egressErr)
		},
		Instance: Callbacks{Ingress: ingress.Callbacks(), Egress: egress.Callbacks()},
	}, nil
}

// options are the rule methods of a direction's rules, whose methods take the type names that compile inserts.
func (d definition) options(prefix string, optional, translates bool) rules.Options[Selector, Tolerance] {
	owner := prefix + "Rule."
	return rules.Options[Selector, Tolerance]{
		Prefix:   prefix,
		Optional: optional,
		Types:    map[string]int{owner + rules.MapMethod: 2, owner + rules.MatchMethod: 1, owner + rules.CompareMethod: 1},
		Modifiers: Some(func(rule *builder, object *sobek.Object, current Selector) {
			rule.Method(object, prefix+"Rule", pairsMethod, func(call sobek.FunctionCall) sobek.Value {
				narrowed := current
				narrowed.Candidate = Some(d.scope.StringArgument(call, 0, prefix+"Rule."+pairsMethod, "event type"))
				return rule.Narrowed(object, narrowed)
			})
			if translates {
				rule.Method(object, prefix+"Rule", payloadMethod, func(call sobek.FunctionCall) sobek.Value {
					narrowed := current
					narrowed.Translate = Some(d.translation(rule, call, prefix+"Rule."+payloadMethod))
					return rule.Narrowed(object, narrowed)
				})
			}
		}),
	}
}

// translation reads payload's two type names, which compile inserts before its function.
func (d definition) translation(rule *builder, call sobek.FunctionCall, qualified string) Translation {
	function, isFunction := sobek.AssertFunction(call.Argument(2))
	if len(call.Arguments) != 3 || !isFunction {
		panic(d.runtime.NewTypeError("spectre.%s requires a function", qualified))
	}
	return Translation{
		From:     d.scope.TypeNameArgument(call, 0, qualified, "From type name"),
		To:       d.scope.TypeNameArgument(call, 1, qualified, "To type name"),
		Callback: rule.Function(TranslateFunction, function),
	}
}
