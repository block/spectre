package script

import (
	"cmp"
	"net/http"
	"slices"
	"strings"

	. "github.com/alecthomas/types/optional"
	"github.com/grafana/sobek"
	"golang.org/x/net/http/httpguts"

	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/comparison/rules"
)

// The names of the script API's methods that the HTTP binding defines.
const (
	statusMethod = "status"
	// requestHeaderMethod and responseHeaderMethod select by a header's value.
	requestHeaderMethod  = "requestHeader"
	responseHeaderMethod = "responseHeader"
)

// The kinds of functions that ingress selectors declare.
const (
	requestKind        rules.Kind = "request"
	statusKind         rules.Kind = "status"
	requestHeaderKind  rules.Kind = "requestHeader"
	responseHeaderKind rules.Kind = "responseHeader"
)

// The interfaces of the rule methods, which type names are checked under.
const (
	ingressOwner = "IngressHTTPRule"
	egressOwner  = "EgressHTTPRule"
	combineOwner = "EgressHTTPCombination"
	splitOwner   = "EgressHTTPSplit"
)

// definition defines the HTTP binding's members in one runtime.
type definition struct {
	scope   *javascript.Scope
	runtime *sobek.Runtime
	ingress *rules.Builder[IngressSelector, struct{}]
	egress  *rules.Builder[EgressSelector, struct{}]
}

func define(scope *javascript.Scope) (javascript.Members[Declarations, Callbacks], error) {
	return newDefinition(scope).members(), nil
}

func newDefinition(scope *javascript.Scope) *definition {
	d := &definition{scope: scope, runtime: scope.Runtime()}
	d.ingress = rules.NewBuilder(scope, rules.Options[IngressSelector, struct{}]{
		Prefix: "IngressHTTP",
		Types: map[string]int{
			ingressOwner + "." + rules.MapMethod:     2,
			ingressOwner + "." + rules.MatchMethod:   1,
			ingressOwner + "." + rules.CompareMethod: 1,
		},
		Modifiers: Some(d.narrow),
	})
	d.egress = rules.NewBuilder(scope, rules.Options[EgressSelector, struct{}]{
		Prefix:       "EgressHTTP",
		Optional:     true,
		Replacements: true,
		Selector:     newEgressSelector,
		Types: map[string]int{
			egressOwner + "." + rules.MapMethod:        2,
			egressOwner + "." + rules.MatchMethod:      1,
			egressOwner + "." + rules.CompareMethod:    1,
			egressOwner + "." + rules.ReplacesMethod:   2,
			egressOwner + "." + rules.ReplacedByMethod: 2,
			combineOwner + "." + rules.UsingMethod:     2,
			splitOwner + "." + rules.UsingMethod:       2,
		},
		Modifiers: Some(d.checkEgressTypes),
	})
	return d
}

// members are the script API of the binding, bound to this definition's runtime.
func (d *definition) members() javascript.Members[Declarations, Callbacks] {
	return javascript.Members[Declarations, Callbacks]{
		Ingress: Some(d.runtime.ToValue(d.httpRule)),
		Egress:  Some(d.runtime.ToValue(d.egressRule)),
		Declared: func() Declarations {
			return Declarations{Ingress: d.ingress.Declared(), Egress: d.egress.Declared()}
		},
		Instance: Callbacks{Ingress: d.ingress.Callbacks(), Egress: d.egress.Callbacks()},
	}
}

// egressRule starts an egress rule from a dependency's request pattern.
func (d *definition) egressRule(call sobek.FunctionCall) sobek.Value {
	const qualified = "egress.http"
	if len(call.Arguments) != 1 {
		panic(d.runtime.NewTypeError("spectre.%s requires a pattern", qualified))
	}
	pattern := d.scope.StringArgument(call, 0, qualified, "pattern")
	selector, err := newEgressSelector(pattern)
	if err != nil {
		panic(d.runtime.NewTypeError("spectre.%s %v", qualified, err))
	}
	return d.egress.Rule(selector)
}

// httpRule starts an ingress rule from a pattern or a request function.
func (d *definition) httpRule(call sobek.FunctionCall) sobek.Value {
	const qualified = "ingress.http"
	if len(call.Arguments) != 1 {
		panic(d.runtime.NewTypeError("spectre.%s requires a pattern or a function", qualified))
	}
	selector := IngressSelector{Status: StatusAny{}}
	if callback, ok := sobek.AssertFunction(call.Argument(0)); ok {
		selector.Request = RequestScript{Callback: d.ingress.Function(requestKind, callback)}
		return d.ingress.Rule(selector)
	}
	pattern := d.scope.StringArgument(call, 0, qualified, "pattern")
	if !hasForm(pattern, false) {
		panic(d.runtime.NewTypeError("spectre.%s pattern %q must have the form \"[<METHOD> ]/<path>\"", qualified, pattern))
	}
	selector.Request = RequestPattern{Pattern: pattern}
	return d.ingress.Rule(selector)
}

// narrow adds the methods that narrow an ingress rule's selector. Each returns a new
// rule, so a rule can be shared between others.
func (d *definition) narrow(builder *rules.Builder[IngressSelector, struct{}], object *sobek.Object, selector IngressSelector) {
	d.checkIngressTypes(builder, object)
	builder.Method(object, ingressOwner, statusMethod, func(call sobek.FunctionCall) sobek.Value {
		return builder.Narrowed(object, d.withStatus(selector, call))
	})
	for _, method := range []string{requestHeaderMethod, responseHeaderMethod} {
		builder.Method(object, ingressOwner, method, func(call sobek.FunctionCall) sobek.Value {
			return builder.Narrowed(object, d.withHeader(selector, call, method))
		})
	}
}

// checkIngressTypes makes an ingress rule's methods reject type names that are not in the schema.
func (d *definition) checkIngressTypes(builder *rules.Builder[IngressSelector, struct{}], object *sobek.Object) {
	for method, count := range map[string]int{rules.MapMethod: 2, rules.MatchMethod: 1, rules.CompareMethod: 1} {
		checkTypeNames(d, builder, object, typeCheck{owner: ingressOwner, method: method, count: count})
	}
}

// checkEgressTypes makes an egress rule's methods reject type names that are not in the schema,
// and does the same for the using methods of its replacements.
func (d *definition) checkEgressTypes(builder *rules.Builder[EgressSelector, struct{}], object *sobek.Object, _ EgressSelector) {
	for method, count := range map[string]int{rules.MapMethod: 2, rules.MatchMethod: 1, rules.CompareMethod: 1} {
		checkTypeNames(d, builder, object, typeCheck{owner: egressOwner, method: method, count: count, requests: true})
	}
	for method, owner := range map[string]string{rules.ReplacesMethod: combineOwner, rules.ReplacedByMethod: splitOwner} {
		replacement, ok := sobek.AssertFunction(object.Get(method))
		if !ok {
			continue
		}
		builder.Method(object, egressOwner, method, func(call sobek.FunctionCall) sobek.Value {
			d.checkNames(call, typeCheck{owner: egressOwner, method: method, count: 2, requests: true})
			result, err := replacement(call.This, call.Arguments...)
			if err != nil {
				panic(err)
			}
			if using, isObject := result.(*sobek.Object); isObject {
				checkTypeNames(d, builder, using, typeCheck{owner: owner, method: rules.UsingMethod, count: 2, requests: true})
			}
			return result
		})
	}
}

// typeCheck is a method whose first count arguments, which compile inserts, name types. Requests
// says whether it names the types of requests, which may be unknown.
type typeCheck struct {
	owner    string
	method   string
	count    int
	requests bool
}

// checkTypeNames wraps an object's method to reject type names that are not in the schema, before it
// declares anything.
func checkTypeNames[S, T any](d *definition, builder *rules.Builder[S, T], object *sobek.Object, check typeCheck) {
	declare, ok := sobek.AssertFunction(object.Get(check.method))
	if !ok {
		return
	}
	builder.Method(object, check.owner, check.method, func(call sobek.FunctionCall) sobek.Value {
		d.checkNames(call, check)
		result, err := declare(call.This, call.Arguments...)
		if err != nil {
			panic(err)
		}
		return result
	})
}

// checkNames panics unless the first arguments of call name types in the schema. Text and
// Bytes name request types of requests, and any type of bodies; unknown names bodies only.
func (d *definition) checkNames(call sobek.FunctionCall, check typeCheck) {
	for index := range min(check.count, len(call.Arguments)) {
		name := d.scope.TypeNameArgument(call, index, check.owner+"."+check.method, "type")
		switch name {
		case javascript.TextTypeName, javascript.BytesTypeName:
			continue
		case javascript.UnknownTypeName:
			if !check.requests {
				continue
			}
		}
		if _, err := d.scope.Schema().Named(name); err != nil {
			panic(d.runtime.NewTypeError("spectre.%s.%s: %v", check.owner, check.method, err))
		}
	}
}

// withStatus narrows a selector to status codes, or to a status function.
func (d *definition) withStatus(selector IngressSelector, call sobek.FunctionCall) IngressSelector {
	const qualified = ingressOwner + "." + statusMethod
	if _, unset := selector.Status.(StatusAny); !unset {
		panic(d.runtime.NewTypeError("spectre.%s is already set for this rule", qualified))
	}
	if len(call.Arguments) == 0 {
		panic(d.runtime.NewTypeError("spectre.%s requires status codes or a function", qualified))
	}
	if callback, ok := sobek.AssertFunction(call.Argument(0)); ok {
		if len(call.Arguments) != 1 {
			panic(d.runtime.NewTypeError("spectre.%s takes either status codes or one function", qualified))
		}
		selector.Status = StatusScript{Callback: d.ingress.Function(statusKind, callback)}
		return selector
	}
	codes := make([]int, 0, len(call.Arguments))
	for _, argument := range call.Arguments {
		code, ok := argument.Export().(int64)
		if !ok || code < 100 || code > 599 {
			panic(d.runtime.NewTypeError("spectre.%s code %v must be an integer from 100 to 599", qualified, argument))
		}
		if slices.Contains(codes, int(code)) {
			panic(d.runtime.NewTypeError("spectre.%s code %d is repeated", qualified, code))
		}
		codes = append(codes, int(code))
	}
	selector.Status = StatusCodes{Codes: codes}
	return selector
}

// withHeader narrows a selector by a request or response header's value, or by a
// function of it. method names the method that was called.
func (d *definition) withHeader(selector IngressSelector, call sobek.FunctionCall, method string) IngressSelector {
	qualified := ingressOwner + "." + method
	selectors, kind := &selector.ResponseHeaders, responseHeaderKind
	if method == requestHeaderMethod {
		selectors, kind = &selector.RequestHeaders, requestHeaderKind
	}
	if len(call.Arguments) != 2 {
		panic(d.runtime.NewTypeError("spectre.%s requires a header name and a value or a function", qualified))
	}
	name := d.scope.StringArgument(call, 0, qualified, "header name")
	if !httpguts.ValidHeaderFieldName(name) {
		panic(d.runtime.NewTypeError("spectre.%s header name %q is not valid", qualified, name))
	}
	name = http.CanonicalHeaderKey(name)
	if slices.ContainsFunc(*selectors, func(header HeaderSelector) bool { return header.headerName() == name }) {
		panic(d.runtime.NewTypeError("spectre.%s header %q is already set for this rule", qualified, name))
	}
	headers := slices.Clone(*selectors)
	if callback, ok := sobek.AssertFunction(call.Argument(1)); ok {
		headers = append(headers, HeaderScript{Name: name, Callback: d.ingress.Function(kind, callback)})
	} else {
		value, isString := call.Argument(1).Export().(string)
		if !isString {
			panic(d.runtime.NewTypeError("spectre.%s value must be a string or a function", qualified))
		}
		headers = append(headers, HeaderValue{Name: name, Value: value})
	}
	slices.SortFunc(headers, func(left, right HeaderSelector) int {
		return cmp.Compare(left.headerName(), right.headerName())
	})
	*selectors = headers
	return selector
}

// hasForm reports whether a pattern names a host exactly when host is set. Egress
// patterns name a method; ingress receives requests for its own service, so it never routes by host.
func hasForm(pattern string, host bool) bool {
	fields := strings.Fields(pattern)
	if !host && len(fields) == 1 {
		return strings.HasPrefix(fields[0], "/")
	}
	return len(fields) == 2 && strings.HasPrefix(fields[1], "/") != host
}
