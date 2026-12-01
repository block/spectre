package script

import (
	"slices"

	. "github.com/alecthomas/types/optional"
	"github.com/grafana/sobek"

	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/model"
)

const (
	pairsMethod    = "pairs"
	optionalMethod = "optional"
	matchMethod    = "match"
	payloadMethod  = "payload"
	resultMethod   = "result"
)

// definition defines the event binding's members in one runtime.
type definition struct {
	scope     *javascript.Scope
	runtime   *sobek.Runtime
	declared  *Declarations
	callbacks *runtimeCallbacks
	// types holds each direction's declared reference event types, so each has one rule there.
	types map[model.Direction]map[string]bool
}

func define(scope *javascript.Scope) (javascript.Members[Declarations, Callbacks], error) {
	return newDefinition(scope).members()
}

func newDefinition(scope *javascript.Scope) *definition {
	return &definition{
		scope:     scope,
		runtime:   scope.Runtime(),
		declared:  &Declarations{},
		callbacks: newRuntimeCallbacks(scope),
		types:     map[model.Direction]map[string]bool{model.Ingress: {}, model.Egress: {}},
	}
}

// members defines ingress.event and egress.event.
func (d *definition) members() (javascript.Members[Declarations, Callbacks], error) {
	return javascript.Members[Declarations, Callbacks]{
		Ingress: Some(d.runtime.ToValue(func(call sobek.FunctionCall) sobek.Value { return d.rule(call, model.Ingress) })),
		Egress:  Some(d.runtime.ToValue(func(call sobek.FunctionCall) sobek.Value { return d.rule(call, model.Egress) })),
		Declared: func() Declarations {
			return Declarations{Handled: slices.Clone(d.declared.Handled), Triggered: slices.Clone(d.declared.Triggered)}
		},
		Instance: newCallbacks(d.callbacks),
	}, nil
}

// defineMethod binds owner.method on object, panicking if sobek rejects it.
func (d *definition) defineMethod(object *sobek.Object, owner, method string, fn func(sobek.FunctionCall) sobek.Value) {
	if err := object.Set(method, fn); err != nil {
		panic(d.runtime.NewTypeError("define spectre.%s.%s: %v", owner, method, err))
	}
}

// pending is a rule whose payload comparison is not yet declared. Only egress rules are optional.
type pending struct {
	direction model.Direction
	// owner names the rule's interface in errors.
	owner     string
	eventType string
	candidate string
	optional  bool
}

// rule starts a direction's rule for a reference event type, which no other rule there may have.
func (d *definition) rule(call sobek.FunctionCall, direction model.Direction) sobek.Value {
	qualified := string(direction) + ".event"
	if len(call.Arguments) != 1 {
		panic(d.runtime.NewTypeError("spectre.%s requires an event type", qualified))
	}
	eventType := d.scope.StringArgument(call, 0, qualified, "event type")
	if d.types[direction][eventType] {
		panic(d.runtime.NewTypeError("spectre.%s event type %q already has a rule", qualified, eventType))
	}
	d.types[direction][eventType] = true
	owner := "IngressEventRule"
	if direction == model.Egress {
		owner = "EgressEventRule"
	}
	return d.ruleObject(pending{direction: direction, owner: owner, eventType: eventType, candidate: eventType})
}

func (d *definition) ruleObject(rule pending) sobek.Value {
	object := d.runtime.NewObject()
	d.defineMethod(object, rule.owner, pairsMethod, func(call sobek.FunctionCall) sobek.Value {
		qualified := rule.owner + "." + pairsMethod
		if len(call.Arguments) != 1 {
			panic(d.runtime.NewTypeError("spectre.%s requires an event type", qualified))
		}
		rule.candidate = d.scope.StringArgument(call, 0, qualified, "event type")
		return d.ruleObject(rule)
	})
	if rule.direction == model.Egress {
		d.defineMethod(object, rule.owner, optionalMethod, func(call sobek.FunctionCall) sobek.Value {
			if len(call.Arguments) != 0 {
				panic(d.runtime.NewTypeError("spectre.%s.%s takes no arguments", rule.owner, optionalMethod))
			}
			rule.optional = true
			return d.ruleObject(rule)
		})
	}
	d.defineMethod(object, rule.owner, matchMethod, func(call sobek.FunctionCall) sobek.Value {
		qualified := rule.owner + "." + matchMethod
		if len(call.Arguments) != 1 {
			panic(d.runtime.NewTypeError("spectre.%s requires a type name", qualified))
		}
		return d.declare(rule, Comparison{Compared: d.scope.TypeNameArgument(call, 0, qualified, "type name")})
	})
	d.defineMethod(object, rule.owner, payloadMethod, func(call sobek.FunctionCall) sobek.Value {
		return d.declare(rule, mapped(d.mapping(call, rule.owner+"."+payloadMethod)))
	})
	return object
}

// declare records a rule. An egress rule's triggers pair under the candidate's type, and an
// ingress rule returns the object that declares how its run results compare.
func (d *definition) declare(rule pending, payload Comparison) sobek.Value {
	event := Event{Type: rule.eventType, Candidate: rule.candidate, Payload: payload}
	if rule.direction == model.Egress {
		d.scope.DeclareEndpoint(javascript.NewEndpoint(model.Egress, Protocol, event.Candidate, payload.Compared, rule.optional))
		d.declared.Triggered = append(d.declared.Triggered, event)
		return sobek.Undefined()
	}
	index := len(d.declared.Handled)
	d.declared.Handled = append(d.declared.Handled, Handled{Event: event})
	result := d.runtime.NewObject()
	d.defineMethod(result, "IngressEventResult", resultMethod, func(call sobek.FunctionCall) sobek.Value {
		const qualified = "IngressEventResult." + resultMethod
		switch len(call.Arguments) {
		case 1:
			compared := d.scope.TypeNameArgument(call, 0, qualified, "type name")
			d.declared.Handled[index].Result = Some(Comparison{Compared: compared})
		case 3:
			d.declared.Handled[index].Result = Some(mapped(d.mapping(call, qualified)))
		default:
			panic(d.runtime.NewTypeError("spectre.%s requires a type, or two types and a function", qualified))
		}
		return sobek.Undefined()
	})
	return result
}

// mapped compares values as the mapping's To type.
func mapped(mapping Mapping) Comparison {
	return Comparison{Compared: mapping.To, Map: Some(mapping)}
}

// mapping receives the two type names compile inserts before a mapping function.
func (d *definition) mapping(call sobek.FunctionCall, qualified string) Mapping {
	if len(call.Arguments) != 3 {
		panic(d.runtime.NewTypeError("spectre.%s requires a function", qualified))
	}
	from := d.scope.TypeNameArgument(call, 0, qualified, "From type name")
	to := d.scope.TypeNameArgument(call, 1, qualified, "To type name")
	function, ok := sobek.AssertFunction(call.Argument(2))
	if !ok {
		panic(d.runtime.NewTypeError("spectre.%s requires a function", qualified))
	}
	return newMapping(d.callbacks.add(function), from, to)
}
