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
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/schema"
)

// The names of the script API's methods that the HTTP binding defines.
const (
	matchMethod = "match"
	// optionalMethod lets the candidate leave out an egress endpoint's reference requests.
	optionalMethod = "optional"
	// replacesMethod and usingMethod declare a replacement; each takes two type arguments.
	replacesMethod = "replaces"
	usingMethod    = "using"
	statusMethod   = "status"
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

// ingressOwner is the interface of the methods that narrow an ingress rule.
const ingressOwner = "IngressHTTPRule"

// definition defines the HTTP binding's members in one runtime.
type definition struct {
	scope   *javascript.Scope
	runtime *sobek.Runtime
	ingress *rules.Builder[IngressSelector, struct{}]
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
	return d
}

// members are the script API of the binding, bound to this definition's runtime.
func (d *definition) members() javascript.Members[Declarations, Callbacks] {
	return javascript.Members[Declarations, Callbacks]{
		Ingress: Some(d.runtime.ToValue(d.httpRule)),
		Egress:  Some(d.runtime.ToValue(d.egressRule)),
		Declared: func() Declarations {
			return Declarations{Ingress: d.ingress.Declared()}
		},
		Instance: Callbacks{Ingress: d.ingress.Callbacks()},
	}
}

// defineMethod binds one object method, panicking if sobek rejects it.
func (d *definition) defineMethod(object *sobek.Object, qualified, method string, fn func(sobek.FunctionCall) sobek.Value) {
	if err := object.Set(method, fn); err != nil {
		panic(d.runtime.NewTypeError("define spectre.%s: %v", qualified, err))
	}
}

// egressRule starts an egress rule from a dependency's request pattern.
func (d *definition) egressRule(call sobek.FunctionCall) sobek.Value {
	const qualified = "egress.http"
	if len(call.Arguments) != 1 {
		panic(d.runtime.NewTypeError("spectre.%s requires a pattern", qualified))
	}
	pattern := d.scope.StringArgument(call, 0, qualified, "pattern")
	if !hasForm(pattern, true) {
		panic(d.runtime.NewTypeError("spectre.%s pattern %q must have the form \"<METHOD> <host>/<path>\"", qualified, pattern))
	}
	return d.egressRuleObject(pattern, false)
}

// egressRuleObject is an egress rule for pattern whose endpoint is not yet declared.
func (d *definition) egressRuleObject(pattern string, optional bool) sobek.Value {
	object := d.runtime.NewObject()
	d.defineMethod(object, "EgressHTTPRule."+optionalMethod, optionalMethod, func(call sobek.FunctionCall) sobek.Value {
		if len(call.Arguments) != 0 {
			panic(d.runtime.NewTypeError("spectre.EgressHTTPRule.%s takes no arguments", optionalMethod))
		}
		return d.egressRuleObject(pattern, true)
	})
	d.defineMethod(object, "EgressHTTPRule."+matchMethod, matchMethod, func(call sobek.FunctionCall) sobek.Value {
		d.matchEndpoint(pattern, optional, call)
		return sobek.Undefined()
	})
	d.defineMethod(object, "EgressHTTPRule."+replacesMethod, replacesMethod, func(call sobek.FunctionCall) sobek.Value {
		return d.replacementObject(pattern, optional, call)
	})
	return object
}

// replacementObject receives the source type names compile inserts before the source pattern.
func (d *definition) replacementObject(pattern string, optional bool, call sobek.FunctionCall) sobek.Value {
	const qualified = "EgressHTTPRule." + replacesMethod
	if len(call.Arguments) != 3 {
		panic(d.runtime.NewTypeError("spectre.%s requires a source pattern", qualified))
	}
	sourceRequest := d.scope.TypeNameArgument(call, 0, qualified, "source request type name")
	sourceResponse := d.scope.TypeNameArgument(call, 1, qualified, "source response type name")
	source := d.scope.StringArgument(call, 2, qualified, "source pattern")
	object := d.runtime.NewObject()
	d.defineMethod(object, "EgressReplacement."+usingMethod, usingMethod, func(call sobek.FunctionCall) sobek.Value {
		d.replaceUsing(pattern, optional, source, sourceRequest, sourceResponse, call)
		return sobek.Undefined()
	})
	return object
}

// replaceUsing receives the request and response type names compile inserts
// before the two functions.
func (d *definition) replaceUsing(pattern string, optional bool, source string, sourceRequest, sourceResponse schema.TypeRef, call sobek.FunctionCall) {
	const qualified = "EgressReplacement." + usingMethod
	if len(call.Arguments) != 4 {
		panic(d.runtime.NewTypeError("spectre.%s requires a request function and a response function", qualified))
	}
	request := d.scope.TypeNameArgument(call, 0, qualified, "request type name")
	response := d.scope.TypeNameArgument(call, 1, qualified, "response type name")
	requestFunction, ok := sobek.AssertFunction(call.Argument(2))
	if !ok {
		panic(d.runtime.NewTypeError("spectre.%s request must be a function", qualified))
	}
	responseFunction, ok := sobek.AssertFunction(call.Argument(3))
	if !ok {
		panic(d.runtime.NewTypeError("spectre.%s response must be a function", qualified))
	}
	d.scope.DeclareEndpoint(javascript.NewEndpoint(model.Egress, Protocol, pattern, request, optional))
	d.scope.DeclareReplacement(javascript.NewReplacement(Protocol, pattern, response, source, sourceRequest, sourceResponse), requestFunction, responseFunction)
}

// matchEndpoint receives the type name compile inserts.
func (d *definition) matchEndpoint(pattern string, optional bool, call sobek.FunctionCall) {
	const qualified = "EgressHTTPRule.match"
	if len(call.Arguments) != 1 {
		panic(d.runtime.NewTypeError("spectre.%s requires a type name", qualified))
	}
	typeName := d.scope.TypeNameArgument(call, 0, qualified, "type name")
	switch typeName {
	case javascript.TextTypeName:
		typeName = TextRequest
	case javascript.BytesTypeName:
		typeName = BytesRequest
	}
	d.scope.DeclareEndpoint(javascript.NewEndpoint(model.Egress, Protocol, pattern, typeName, optional))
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
	for method, count := range map[string]int{rules.MapMethod: 2, rules.MatchMethod: 1, rules.CompareMethod: 1} {
		d.checkTypeNames(builder, object, method, count)
	}
	builder.Method(object, ingressOwner, statusMethod, func(call sobek.FunctionCall) sobek.Value {
		return builder.Narrowed(object, d.withStatus(selector, call))
	})
	for _, method := range []string{requestHeaderMethod, responseHeaderMethod} {
		builder.Method(object, ingressOwner, method, func(call sobek.FunctionCall) sobek.Value {
			return builder.Narrowed(object, d.withHeader(selector, call, method))
		})
	}
}

// checkTypeNames makes a rule method reject type names that are not in the schema, before it
// declares anything. The first count arguments are the names compile inserts.
func (d *definition) checkTypeNames(builder *rules.Builder[IngressSelector, struct{}], object *sobek.Object, method string, count int) {
	declare, ok := sobek.AssertFunction(object.Get(method))
	if !ok {
		return
	}
	builder.Method(object, ingressOwner, method, func(call sobek.FunctionCall) sobek.Value {
		for index := range min(count, len(call.Arguments)) {
			name := d.scope.TypeNameArgument(call, index, ingressOwner+"."+method, "type")
			switch name {
			case javascript.TextTypeName, javascript.BytesTypeName, javascript.UnknownTypeName:
				continue
			}
			if _, err := d.scope.Schema().Named(name); err != nil {
				panic(d.runtime.NewTypeError("spectre.%s.%s: %v", ingressOwner, method, err))
			}
		}
		result, err := declare(call.This, call.Arguments...)
		if err != nil {
			panic(err)
		}
		return result
	})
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
