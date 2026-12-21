package rules

import (
	"slices"
	"strings"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"github.com/grafana/sobek"

	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/schema"
)

// The rule methods, as scripts name them.
const (
	OptionalMethod   = "optional"
	MapMethod        = "map"
	MatchMethod      = "match"
	CompareMethod    = "compare"
	IgnoreMethod     = "ignore"
	ReplacesMethod   = "replaces"
	ReplacedByMethod = "replacedBy"
	UsingMethod      = "using"
)

// Options say which rule methods a protocol offers, and how it reads their arguments.
type Options[S, T any] struct {
	// Prefix names the rule's interfaces in the script API: <Prefix>Rule, <Prefix>Combination and <Prefix>Split.
	Prefix string
	// Optional offers optional(), which egress rules have.
	Optional bool
	// Replaces offers replaces, which reads its source patterns with Selector.
	Replaces bool
	// ReplacedBy offers replacedBy, which reads its target patterns with Selector.
	ReplacedBy bool
	// Selector reads a replacement's source or target pattern, as the rule's own selector.
	Selector func(pattern string) (S, error)
	// Tolerance reads compare's argument when it is not a function. Without it, compare takes only a function.
	Tolerance Option[func(value sobek.Value) (T, error)]
	// Types is how many type names compile inserts before each method's own arguments.
	Types map[string]int
	// Modifiers add the protocol's own methods, such as ones that narrow the selector, to a rule object.
	Modifiers Option[func(builder *Builder[S, T], object *sobek.Object, selector S)]
}

// ruleMethod is a method of an interface in the script API.
type ruleMethod struct {
	owner string
	name  string
}

func newRuleMethod(owner, name string) ruleMethod {
	return ruleMethod{owner: owner, name: name}
}

func (m ruleMethod) String() string {
	return m.owner + "." + m.name
}

// Builder defines the rule objects that scripts call in one runtime, and records what they declare.
type Builder[S, T any] struct {
	scope     *javascript.Scope
	runtime   *sobek.Runtime
	options   Options[S, T]
	declared  Declared[S, T]
	implied   []Rule[S]
	functions *functions
	optionals map[*sobek.Object]bool
}

// NewBuilder returns a builder of a protocol's rules in a scope's runtime.
func NewBuilder[S, T any](scope *javascript.Scope, options Options[S, T]) *Builder[S, T] {
	return &Builder[S, T]{scope: scope, runtime: scope.Runtime(), options: options, functions: newFunctions(scope), optionals: map[*sobek.Object]bool{}}
}

// Scope returns the scope that the builder defines its objects in.
func (b *Builder[S, T]) Scope() *javascript.Scope {
	return b.scope
}

// Declared returns the rules that scripts declared, with the replacements' sources and targets
// after them as match rules.
func (b *Builder[S, T]) Declared() Declared[S, T] {
	return Declared[S, T]{Rules: slices.Concat(b.declared.Rules, b.implied), Tolerances: slices.Clone(b.declared.Tolerances)}
}

// Callbacks returns the rules' functions in the builder's runtime.
func (b *Builder[S, T]) Callbacks() Callbacks {
	return newCallbacks(b.functions)
}

// Function records a function of a kind that a protocol's own method declares, and returns its index.
func (b *Builder[S, T]) Function(kind Kind, function sobek.Callable) (index int) {
	return b.functions.add(kind, function)
}

// Start returns the script function that starts a rule from its one string argument, such as
// egress.mysql(pattern). The argument is named by what, and read as a selector with read.
func (b *Builder[S, T]) Start(qualified, what string, read func(argument string) (S, error)) sobek.Value {
	return b.runtime.ToValue(func(call sobek.FunctionCall) sobek.Value {
		if len(call.Arguments) != 1 {
			panic(b.runtime.NewTypeError("spectre.%s requires %s", qualified, article(what)))
		}
		selector, err := read(b.scope.StringArgument(call, 0, qualified, what))
		if err != nil {
			panic(b.runtime.NewTypeError("spectre.%s: %v", qualified, err))
		}
		return b.Rule(selector)
	})
}

// article is the noun phrase for a noun, with a or an before it.
func article(noun string) string {
	if strings.ContainsRune("aeiou", rune(noun[0])) {
		return "an " + noun
	}
	return "a " + noun
}

// Rule returns the object that declares what happens to the traffic a selector selects.
func (b *Builder[S, T]) Rule(selector S) *sobek.Object {
	return b.rule(selector, false)
}

// Narrowed returns the rule object for selector that is optional when rule is, so a modifier that
// narrows the selector keeps what came before it.
func (b *Builder[S, T]) Narrowed(rule *sobek.Object, selector S) *sobek.Object {
	return b.rule(selector, b.optionals[rule])
}

func (b *Builder[S, T]) rule(selector S, optional bool) *sobek.Object {
	object := b.runtime.NewObject()
	b.optionals[object] = optional
	declare := func(action Action) sobek.Value {
		b.declared.Rules = append(b.declared.Rules, Rule[S]{Selector: selector, Optional: optional, Action: action})
		return sobek.Undefined()
	}
	if b.options.Optional {
		b.Method(object, b.owner(), OptionalMethod, func(call sobek.FunctionCall) sobek.Value {
			b.noArguments(call, b.method(OptionalMethod))
			return b.rule(selector, true)
		})
	}
	b.Method(object, b.owner(), MapMethod, func(call sobek.FunctionCall) sobek.Value {
		method := b.method(MapMethod)
		types, rest := b.types(call, method)
		return declare(ActionMap{Types: types, Callback: b.Function(MapFunction, b.function(rest, method))})
	})
	b.Method(object, b.owner(), MatchMethod, func(call sobek.FunctionCall) sobek.Value {
		method := b.method(MatchMethod)
		types, rest := b.types(call, method)
		match := ActionMatch{Types: types}
		if len(rest) > 0 && !sobek.IsUndefined(rest[0]) {
			match.Normalise = Some(b.Function(NormaliseFunction, b.function(rest, method)))
		}
		return declare(match)
	})
	b.Method(object, b.owner(), CompareMethod, func(call sobek.FunctionCall) sobek.Value {
		types, rest := b.types(call, b.method(CompareMethod))
		return declare(b.comparison(types, rest))
	})
	b.Method(object, b.owner(), IgnoreMethod, func(call sobek.FunctionCall) sobek.Value {
		b.noArguments(call, b.method(IgnoreMethod))
		return declare(ActionIgnore{})
	})
	if b.options.Replaces {
		b.replaces(object, declare)
	}
	if b.options.ReplacedBy {
		b.replacedBy(object, declare)
	}
	if modifiers, ok := b.options.Modifiers.Get(); ok {
		modifiers(b, object, selector)
	}
	return object
}

// replaces defines replaces, whose using method declares the rule's action.
func (b *Builder[S, T]) replaces(object *sobek.Object, declare func(Action) sobek.Value) {
	b.Method(object, b.owner(), ReplacesMethod, func(call sobek.FunctionCall) sobek.Value {
		method := b.method(ReplacesMethod)
		types, rest := b.types(call, method)
		sources := b.patterns(types, rest, method)
		return b.using(b.options.Prefix+"Combination", func(callback int, using []schema.TypeRef) Action {
			return ActionCombine{Types: types, UsingTypes: using, Callback: callback, Sources: sources}
		}, declare)
	})
}

// replacedBy defines replacedBy, whose using method declares the rule's action.
func (b *Builder[S, T]) replacedBy(object *sobek.Object, declare func(Action) sobek.Value) {
	b.Method(object, b.owner(), ReplacedByMethod, func(call sobek.FunctionCall) sobek.Value {
		method := b.method(ReplacedByMethod)
		types, rest := b.types(call, method)
		targets := b.patterns(types, rest, method)
		return b.using(b.options.Prefix+"Split", func(callback int, _ []schema.TypeRef) Action {
			return ActionSplit{Callback: callback, Targets: targets}
		}, declare)
	})
}

// using is the object whose using method declares a replacement with its function.
func (b *Builder[S, T]) using(owner string, action func(callback int, types []schema.TypeRef) Action, declare func(Action) sobek.Value) sobek.Value {
	object := b.runtime.NewObject()
	b.Method(object, owner, UsingMethod, func(call sobek.FunctionCall) sobek.Value {
		method := newRuleMethod(owner, UsingMethod)
		types, rest := b.types(call, method)
		return declare(action(b.Function(UsingFunction, b.function(rest, method)), types))
	})
	return object
}

// patterns reads a replacement's patterns, of which there must be at least one, and implies a match
// rule for each, typed by the types that the replacement's method was called with.
func (b *Builder[S, T]) patterns(types []schema.TypeRef, arguments []sobek.Value, method ruleMethod) []string {
	qualified := method.String()
	if len(arguments) == 0 {
		panic(b.runtime.NewTypeError("spectre.%s requires patterns", qualified))
	}
	call := sobek.FunctionCall{Arguments: arguments}
	patterns := make([]string, 0, len(arguments))
	for index := range arguments {
		pattern := b.scope.StringArgument(call, index, qualified, "pattern")
		selector, err := b.options.Selector(pattern)
		if err != nil {
			panic(b.runtime.NewTypeError("spectre.%s: %v", qualified, err))
		}
		patterns = append(patterns, pattern)
		b.implied = append(b.implied, Rule[S]{Selector: selector, Action: ActionMatch{Types: slices.Clone(types)}})
	}
	return patterns
}

// comparison reads compare's argument: a function, or a tolerance the protocol reads.
func (b *Builder[S, T]) comparison(types []schema.TypeRef, arguments []sobek.Value) ActionCompare {
	qualified := b.method(CompareMethod).String()
	if len(arguments) == 1 {
		if compare, isFunction := sobek.AssertFunction(arguments[0]); isFunction {
			return ActionCompare{Types: types, Callback: Some(b.Function(CompareFunction, compare))}
		}
	}
	tolerance, tolerates := b.options.Tolerance.Get()
	if !tolerates || len(arguments) != 1 {
		panic(b.runtime.NewTypeError("spectre.%s requires a function", qualified))
	}
	read, err := tolerance(arguments[0])
	if err != nil {
		panic(b.runtime.NewTypeError("spectre.%s: %v", qualified, err))
	}
	b.declared.Tolerances = append(b.declared.Tolerances, read)
	return ActionCompare{Types: types, Tolerance: Some(len(b.declared.Tolerances) - 1)}
}

// types reads the type names that compile inserted before a rule method's own arguments.
func (b *Builder[S, T]) types(call sobek.FunctionCall, method ruleMethod) ([]schema.TypeRef, []sobek.Value) {
	count := b.options.Types[method.String()]
	if count == 0 {
		return nil, call.Arguments
	}
	types := make([]schema.TypeRef, 0, count)
	for index := range count {
		types = append(types, b.scope.TypeNameArgument(call, index, method.String(), "type"))
	}
	if count > len(call.Arguments) {
		return types, nil
	}
	return types, call.Arguments[count:]
}

// function reads a method's only argument, which must be a function.
func (b *Builder[S, T]) function(arguments []sobek.Value, method ruleMethod) sobek.Callable {
	if len(arguments) == 1 {
		if function, isFunction := sobek.AssertFunction(arguments[0]); isFunction {
			return function
		}
	}
	panic(b.runtime.NewTypeError("spectre.%s requires a function", method))
}

func (b *Builder[S, T]) noArguments(call sobek.FunctionCall, method ruleMethod) {
	if len(call.Arguments) != 0 {
		panic(b.runtime.NewTypeError("spectre.%s takes no arguments", method))
	}
}

// method is a rule method of the rule's interface.
func (b *Builder[S, T]) method(name string) ruleMethod {
	return newRuleMethod(b.owner(), name)
}

// owner is the rule's interface in the script API.
func (b *Builder[S, T]) owner() string {
	return b.options.Prefix + "Rule"
}

// Method binds an object's method, panicking if sobek rejects it.
func (b *Builder[S, T]) Method(object *sobek.Object, owner, method string, fn func(sobek.FunctionCall) sobek.Value) {
	if err := object.Set(method, fn); err != nil {
		panic(b.runtime.NewTypeError("define spectre.%s.%s: %v", owner, method, errors.WithStack(err)))
	}
}
