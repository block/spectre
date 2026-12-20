// Package scripted is the Redis binding of the spectre script module. Scripts declare rules
// that name the routes of commands by pattern, and let the candidate leave some out.
package scripted

import (
	_ "embed"
	"regexp"
	"slices"
	"strings"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"github.com/grafana/sobek"

	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols/redis/command"
)

// Protocol is "redis".
const Protocol model.Protocol = "redis"

// TransactionRoute is the route of the MULTI blocks that pair as one.
const TransactionRoute model.Route = "MULTI"

//go:embed members.d.ts
var membersDeclaration string

//go:embed payloads.d.ts
var payloadsDeclaration string

// The rule object and its methods, as scripts name them.
const (
	ruleObject     = "EgressRedisRule"
	optionalMethod = "optional"
	matchMethod    = "match"
)

// Handle reads the rules that scripts declared through the Redis binding. Only the Redis server holds it.
type Handle = javascript.Handle[Declarations, struct{}]

// Declarations are the Redis rules that scripts declare, in declaration order.
type Declarations struct {
	Rules []Rule
}

// Rule names the route of the commands its pattern matches.
type Rule struct {
	Pattern string
	// Optional lets the candidate leave out the reference's commands that the rule matches.
	Optional bool
}

// NewBinding returns the Redis binding, which the script loader adds to its bindings, and the
// handle through which only the Redis server reads it.
func NewBinding() (javascript.Binding, Handle) {
	return javascript.NewBinding(Protocol, membersDeclaration, payloadsDeclaration, nil, define)
}

func define(scope *javascript.Scope) (javascript.Members[Declarations, struct{}], error) {
	runtime := scope.Runtime()
	declared := &Declarations{}
	var rule func(selected Rule) sobek.Value
	rule = func(selected Rule) sobek.Value {
		object := runtime.NewObject()
		defineMethod(runtime, object, optionalMethod, func(call sobek.FunctionCall) sobek.Value {
			noArguments(runtime, call, optionalMethod)
			return rule(Rule{Pattern: selected.Pattern, Optional: true})
		})
		defineMethod(runtime, object, matchMethod, func(call sobek.FunctionCall) sobek.Value {
			noArguments(runtime, call, matchMethod)
			declared.Rules = append(declared.Rules, selected)
			return sobek.Undefined()
		})
		return object
	}
	redis := runtime.ToValue(func(call sobek.FunctionCall) sobek.Value {
		const qualified = "egress.redis"
		if len(call.Arguments) != 1 {
			panic(runtime.NewTypeError("spectre.%s requires a pattern", qualified))
		}
		pattern := scope.StringArgument(call, 0, qualified, "pattern")
		if _, err := compile(Rule{Pattern: pattern}); err != nil {
			panic(runtime.NewTypeError("spectre.%s: %v", qualified, err))
		}
		return rule(Rule{Pattern: pattern})
	})
	return javascript.Members[Declarations, struct{}]{
		Egress:   Some(redis),
		Declared: func() Declarations { return Declarations{Rules: slices.Clone(declared.Rules)} },
	}, nil
}

func noArguments(runtime *sobek.Runtime, call sobek.FunctionCall, method string) {
	if len(call.Arguments) != 0 {
		panic(runtime.NewTypeError("spectre.%s.%s takes no arguments", ruleObject, method))
	}
}

// defineMethod binds one object method, panicking if sobek rejects it.
func defineMethod(runtime *sobek.Runtime, object *sobek.Object, method string, fn func(sobek.FunctionCall) sobek.Value) {
	if err := object.Set(method, fn); err != nil {
		panic(runtime.NewTypeError("define spectre.%s.%s: %v", ruleObject, method, err))
	}
}

// Routes names the routes of commands by the rules that scripts declared.
type Routes struct {
	rules []compiled
}

// compiled is a rule with its pattern read.
type compiled struct {
	rule    Rule
	command string
	key     Option[*regexp.Regexp]
}

// NewRoutes reads the patterns of rules.
func NewRoutes(rules []Rule) (*Routes, error) {
	routes := &Routes{}
	for _, rule := range rules {
		read, err := compile(rule)
		if err != nil {
			return nil, err
		}
		routes.rules = append(routes.rules, read)
	}
	return routes, nil
}

// Route returns the route of a command: the pattern of the first rule that matches it, else
// its name, so keys never reach logs. It also reports whether the candidate may leave it out.
func (r *Routes) Route(read command.Command) (route model.Route, optional bool) {
	name, key := read.CommandName(), read.FirstKey()
	for _, rule := range r.rules {
		if rule.matches(name, key) {
			return rule.route()
		}
	}
	return model.Route(name), false //nolint:typeboundary // A command no rule names is routed by its name.
}

// route is the rule's pattern, and whether the candidate may leave out the commands it matches.
func (c compiled) route() (route model.Route, optional bool) {
	return model.Route(c.rule.Pattern), c.rule.Optional
}

// matches reports whether the rule selects a command by its name and first key.
func (c compiled) matches(name string, key Option[string]) bool {
	if c.command != name {
		return false
	}
	expression, constrained := c.key.Get()
	if !constrained {
		return true
	}
	first, ok := key.Get()
	return ok && expression.MatchString(first)
}

// segmentPattern matches a pattern's wildcards: "**", "*" and "{name}".
var segmentPattern = regexp.MustCompile(`\*\*|\*|\{[A-Za-z_][A-Za-z0-9_]*\}`)

// compile reads "<COMMAND> [<key pattern>]".
func compile(rule Rule) (compiled, error) {
	pattern := rule.Pattern
	name, key, constrained := strings.Cut(strings.TrimSpace(pattern), " ")
	if name == "" || strings.ContainsAny(name, "*{}") {
		return compiled{}, errors.Errorf("Redis pattern %q must start with a command name", pattern)
	}
	read := compiled{rule: rule, command: strings.ToUpper(name)}
	if !constrained {
		return read, nil
	}
	key = strings.TrimSpace(key)
	if key == "" || strings.ContainsAny(key, " \t") {
		return compiled{}, errors.Errorf("Redis pattern %q must have one key pattern after the command", pattern)
	}
	compiledKey, err := keyExpression(key)
	if err != nil {
		return compiled{}, errors.Wrapf(err, "Redis pattern %q", pattern)
	}
	read.key = Some(compiledKey)
	return read, nil
}

// keyExpression matches the keys a key pattern selects.
func keyExpression(key string) (*regexp.Regexp, error) {
	var expression strings.Builder
	expression.WriteString("^")
	last := 0
	for _, match := range segmentPattern.FindAllStringIndex(key, -1) {
		expression.WriteString(regexp.QuoteMeta(key[last:match[0]]))
		if key[match[0]:match[1]] == "**" {
			expression.WriteString(".*")
		} else {
			expression.WriteString("[^:]*")
		}
		last = match[1]
	}
	expression.WriteString(regexp.QuoteMeta(key[last:]))
	expression.WriteString("$")
	compiledKey, err := regexp.Compile(expression.String())
	return compiledKey, errors.WithStack(err)
}
