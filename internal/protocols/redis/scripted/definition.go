package scripted

import (
	"math"
	"slices"

	. "github.com/alecthomas/types/optional"
	"github.com/grafana/sobek"

	"github.com/block/spectre/internal/comparison/javascript"
)

// The objects and methods, as scripts name them.
const (
	ruleObject     = "EgressRedisRule"
	optionalMethod = "optional"
	matchMethod    = "match"
	mapMethod      = "map"
	compareMethod  = "compare"
	ignoreMethod   = "ignore"
	replacesMethod = "replaces"
	usingMethod    = "using"
	commandsMethod = "commands"
	// expireProperty is the RedisComparison property that bounds how far expiries differ.
	expireProperty = "expireMs"
)

// definition defines the Redis binding's members in one runtime.
type definition struct {
	scope     *javascript.Scope
	runtime   *sobek.Runtime
	declared  *Declarations
	callbacks *runtimeCallbacks
}

func define(scope *javascript.Scope) (javascript.Members[Declarations, Callbacks], error) {
	return newDefinition(scope).members()
}

func newDefinition(scope *javascript.Scope) *definition {
	return &definition{scope: scope, runtime: scope.Runtime(), declared: &Declarations{}, callbacks: newRuntimeCallbacks(scope)}
}

// members defines egress.redis, and egress.redis.commands, and returns it.
func (d *definition) members() (javascript.Members[Declarations, Callbacks], error) {
	redis := d.runtime.ToValue(func(call sobek.FunctionCall) sobek.Value {
		if len(call.Arguments) != 1 {
			panic(d.runtime.NewTypeError("spectre.egress.redis requires a pattern"))
		}
		return d.rule(d.pattern(call, 0, "egress.redis"), false)
	}).ToObject(d.runtime)
	d.defineMethod(redis, "egress.redis."+commandsMethod, commandsMethod, d.commands)
	return javascript.Members[Declarations, Callbacks]{
		Egress:   Some[sobek.Value](redis),
		Declared: func() Declarations { return Declarations{Rules: slices.Clone(d.declared.Rules)} },
		Instance: newCallbacks(d.callbacks),
	}, nil
}

// pattern reads a call's pattern argument, throwing a TypeError for one that is not valid.
func (d *definition) pattern(call sobek.FunctionCall, index int, qualified string) string {
	pattern := d.scope.StringArgument(call, index, qualified, "pattern")
	if _, err := compile(pattern); err != nil {
		panic(d.runtime.NewTypeError("spectre.%s: %v", qualified, err))
	}
	return pattern
}

// rule is the object that declares what happens to the commands of pattern.
func (d *definition) rule(pattern string, optional bool) sobek.Value {
	object := d.runtime.NewObject()
	declare := func(action Action) sobek.Value {
		d.declared.Rules = append(d.declared.Rules, Rule{Pattern: pattern, Optional: optional, Action: action})
		return sobek.Undefined()
	}
	d.defineMethod(object, ruleObject+"."+optionalMethod, optionalMethod, func(call sobek.FunctionCall) sobek.Value {
		d.noArguments(call, optionalMethod)
		return d.rule(pattern, true)
	})
	d.defineMethod(object, ruleObject+"."+matchMethod, matchMethod, func(call sobek.FunctionCall) sobek.Value {
		if len(call.Arguments) == 0 || sobek.IsUndefined(call.Argument(0)) {
			return declare(ActionMatch{})
		}
		normalise := d.function(call, ruleObject+"."+matchMethod)
		return declare(ActionMatch{Normalise: Some(d.callbacks.add(normaliseFunction, normalise))})
	})
	d.defineMethod(object, ruleObject+"."+mapMethod, mapMethod, func(call sobek.FunctionCall) sobek.Value {
		mapping := d.function(call, ruleObject+"."+mapMethod)
		return declare(ActionMap{Callback: d.callbacks.add(mapFunction, mapping)})
	})
	d.defineMethod(object, ruleObject+"."+compareMethod, compareMethod, func(call sobek.FunctionCall) sobek.Value {
		return declare(d.comparison(call))
	})
	d.defineMethod(object, ruleObject+"."+ignoreMethod, ignoreMethod, func(call sobek.FunctionCall) sobek.Value {
		d.noArguments(call, ignoreMethod)
		return declare(ActionIgnore{})
	})
	d.defineMethod(object, ruleObject+"."+replacesMethod, replacesMethod, func(call sobek.FunctionCall) sobek.Value {
		sources := d.patterns(call, ruleObject+"."+replacesMethod)
		return d.using("EgressRedisCombination", func(replacement int) Action {
			return ActionCombine{Replacement: replacement, Sources: sources}
		}, declare)
	})
	return object
}

// commands starts a replacement of one reference command by the candidate's commands.
func (d *definition) commands(call sobek.FunctionCall) sobek.Value {
	patterns := d.patterns(call, "egress.redis."+commandsMethod)
	object := d.runtime.NewObject()
	d.defineMethod(object, "EgressRedisCommands."+replacesMethod, replacesMethod, func(call sobek.FunctionCall) sobek.Value {
		const qualified = "EgressRedisCommands." + replacesMethod
		if len(call.Arguments) != 1 {
			panic(d.runtime.NewTypeError("spectre.%s requires one source pattern", qualified))
		}
		source := d.pattern(call, 0, qualified)
		return d.using("EgressRedisSplit", func(replacement int) Action {
			return ActionSplit{Replacement: replacement, Commands: patterns}
		}, func(action Action) sobek.Value {
			d.declared.Rules = append(d.declared.Rules, Rule{Pattern: source, Action: action})
			return sobek.Undefined()
		})
	})
	return object
}

// using is the object whose using method declares a replacement's action with its function.
func (d *definition) using(owner string, action func(replacement int) Action, declare func(Action) sobek.Value) sobek.Value {
	object := d.runtime.NewObject()
	d.defineMethod(object, owner+"."+usingMethod, usingMethod, func(call sobek.FunctionCall) sobek.Value {
		using := d.function(call, owner+"."+usingMethod)
		return declare(action(d.callbacks.add(usingFunction, using)))
	})
	return object
}

// comparison reads compare's argument: a RedisComparison or a function.
func (d *definition) comparison(call sobek.FunctionCall) ActionCompare {
	const qualified = ruleObject + "." + compareMethod
	if len(call.Arguments) != 1 {
		panic(d.runtime.NewTypeError("spectre.%s requires a comparison or a function", qualified))
	}
	if compare, isFunction := sobek.AssertFunction(call.Argument(0)); isFunction {
		return ActionCompare{Callback: Some(d.callbacks.add(compareFunction, compare))}
	}
	object, isObject := call.Argument(0).(*sobek.Object)
	if !isObject || !slices.Equal(object.Keys(), []string{expireProperty}) {
		panic(d.runtime.NewTypeError("spectre.%s requires a function or { %s }", qualified, expireProperty))
	}
	milliseconds, whole := wholeMilliseconds(object.Get(expireProperty))
	if !whole {
		panic(d.runtime.NewTypeError("spectre.%s %s must be a whole number of at least 0", qualified, expireProperty))
	}
	return ActionCompare{ExpireMs: Some(milliseconds)}
}

// wholeMilliseconds reads a whole number of milliseconds that is at least 0.
func wholeMilliseconds(value sobek.Value) (milliseconds int64, whole bool) {
	number := value.ToFloat()
	if math.IsNaN(number) || number < 0 {
		return 0, false
	}
	return int64(number), number == math.Trunc(number)
}

// patterns reads a call's patterns, of which there must be at least one.
func (d *definition) patterns(call sobek.FunctionCall, qualified string) []string {
	if len(call.Arguments) == 0 {
		panic(d.runtime.NewTypeError("spectre.%s requires patterns", qualified))
	}
	patterns := make([]string, 0, len(call.Arguments))
	for index := range call.Arguments {
		patterns = append(patterns, d.pattern(call, index, qualified))
	}
	return patterns
}

// function reads a call's only argument, which must be a function.
func (d *definition) function(call sobek.FunctionCall, qualified string) sobek.Callable {
	function, isFunction := sobek.AssertFunction(call.Argument(0))
	if len(call.Arguments) != 1 || !isFunction {
		panic(d.runtime.NewTypeError("spectre.%s requires a function", qualified))
	}
	return function
}

func (d *definition) noArguments(call sobek.FunctionCall, method string) {
	if len(call.Arguments) != 0 {
		panic(d.runtime.NewTypeError("spectre.%s.%s takes no arguments", ruleObject, method))
	}
}

// defineMethod binds one object method, panicking if sobek rejects it.
func (d *definition) defineMethod(object *sobek.Object, qualified, method string, fn func(sobek.FunctionCall) sobek.Value) {
	if err := object.Set(method, fn); err != nil {
		panic(d.runtime.NewTypeError("define spectre.%s: %v", qualified, err))
	}
}
