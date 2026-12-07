package authz

import (
	"strconv"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"github.com/grafana/sobek"
)

// moduleName is the module that policies import their types and helpers from.
const moduleName = "spectre.authz"

// The functions the module exports, declared in authz.d.ts.
const (
	parseXFCCFunction   = "parseXFCC"
	parseSPIFFEFunction = "parseSPIFFE"
	denyFunction        = "deny"
)

// authzModule is the spectre.authz module record. It holds no state, so every runtime
// shares it, and each runtime gets its own authzInstance.
type authzModule struct{}

var _ sobek.ModuleRecord = (*authzModule)(nil)

// resolve lets a policy import only this module. Transpilation erases type-only imports.
func (m *authzModule) resolve(_ any, specifier string) (sobek.ModuleRecord, error) {
	if specifier != moduleName {
		return nil, errors.Errorf("authorization policy can import only %q, not %q", moduleName, specifier)
	}
	return m, nil
}

func (m *authzModule) Link() error {
	return nil
}

func (m *authzModule) GetExportedNames(callback func([]string), _ ...sobek.ModuleRecord) bool {
	callback([]string{parseXFCCFunction, parseSPIFFEFunction, denyFunction})
	return true
}

func (m *authzModule) ResolveExport(name string, _ ...sobek.ResolveSetElement) (*sobek.ResolvedBinding, bool) {
	switch name {
	case parseXFCCFunction, parseSPIFFEFunction, denyFunction:
		return &sobek.ResolvedBinding{Module: m, BindingName: name}, false
	}
	return nil, false
}

func (m *authzModule) Evaluate(runtime *sobek.Runtime) *sobek.Promise {
	promise, resolve, _ := runtime.NewPromise()
	// Sobek evaluates a module at each import, so reuse the runtime's instance.
	instance, ok := runtime.GetModuleInstance(m).(*authzInstance)
	if !ok {
		instance = newAuthzInstance(runtime)
	}
	if err := resolve(instance); err != nil {
		panic(errors.Wrap(err, "resolve spectre.authz module evaluation"))
	}
	return promise
}

// authzInstance is one runtime's copy of the module's exported functions.
type authzInstance struct {
	runtime *sobek.Runtime
	exports map[string]sobek.Value
}

func newAuthzInstance(runtime *sobek.Runtime) *authzInstance {
	instance := &authzInstance{runtime: runtime}
	instance.exports = map[string]sobek.Value{
		parseXFCCFunction:   runtime.ToValue(instance.parseXFCC),
		parseSPIFFEFunction: runtime.ToValue(instance.parseSPIFFE),
		denyFunction:        runtime.ToValue(instance.deny),
	}
	return instance
}

func (i *authzInstance) GetBindingValue(name string) sobek.Value {
	return i.exports[name]
}

// parseXFCC returns a header's certificates, oldest first, and throws if the header is malformed.
func (i *authzInstance) parseXFCC(call sobek.FunctionCall) sobek.Value {
	certificates, err := parseXFCC(i.headerValues(call.Argument(0)))
	if err != nil {
		panic(i.runtime.NewGoError(errors.Wrap(err, parseXFCCFunction)))
	}
	elements := i.runtime.NewArray()
	for index, parsed := range certificates {
		object := i.runtime.NewObject()
		i.setOptional(object, "by", parsed.By)
		i.setOptional(object, "hash", parsed.Hash)
		i.setOptional(object, "subject", parsed.Subject)
		i.setOptional(object, "uri", parsed.URI)
		dns := i.runtime.NewArray()
		for position, name := range parsed.DNS {
			i.set(dns, strconv.Itoa(position), i.runtime.ToValue(name))
		}
		i.set(object, "dns", dns)
		i.set(elements, strconv.Itoa(index), object)
	}
	return elements
}

// parseSPIFFE returns a URI's SPIFFE ID, or undefined if it is not one.
func (i *authzInstance) parseSPIFFE(call sobek.FunctionCall) sobek.Value {
	uri, ok := call.Argument(0).Export().(string)
	if !ok {
		panic(i.runtime.NewTypeError("%s requires a string", parseSPIFFEFunction))
	}
	id, ok := parseSPIFFE(uri)
	if !ok {
		return sobek.Undefined()
	}
	object := i.runtime.NewObject()
	i.set(object, "trustDomain", i.runtime.ToValue(id.TrustDomain))
	i.set(object, "path", i.runtime.ToValue(id.Path))
	i.setOptional(object, "namespace", id.Namespace)
	i.setOptional(object, "serviceAccount", id.ServiceAccount)
	return object
}

// deny returns a denial that the server logs with its reason. Only true allows a request.
func (i *authzInstance) deny(call sobek.FunctionCall) sobek.Value {
	reason, ok := call.Argument(0).Export().(string)
	if !ok {
		panic(i.runtime.NewTypeError("%s requires a string reason", denyFunction))
	}
	return i.runtime.ToValue(denial{reason: reason})
}

// headerValues reads a header's values, as Request.headers holds them, or a single value.
func (i *authzInstance) headerValues(value sobek.Value) []string {
	if sobek.IsUndefined(value) || sobek.IsNull(value) {
		return nil
	}
	if single, ok := value.Export().(string); ok {
		return []string{single}
	}
	array, ok := value.(*sobek.Object)
	if !ok || array.ClassName() != "Array" {
		panic(i.runtime.NewTypeError("%s requires a string, an array of strings, or undefined", parseXFCCFunction))
	}
	length := array.Get("length").ToInteger()
	values := make([]string, 0, length)
	for index := range length {
		item, isString := array.Get(strconv.FormatInt(index, 10)).Export().(string)
		if !isString {
			panic(i.runtime.NewTypeError("%s requires an array of strings", parseXFCCFunction))
		}
		values = append(values, item)
	}
	return values
}

func (i *authzInstance) setOptional(object *sobek.Object, name string, value Option[string]) {
	if present, ok := value.Get(); ok {
		i.set(object, name, i.runtime.ToValue(present))
	}
}

func (i *authzInstance) set(object *sobek.Object, name string, value sobek.Value) {
	_ = object.Set(name, value) //nolint:errcheck // New objects accept any property.
}

// denial is what deny returns. Policies cannot build one any other way.
type denial struct {
	reason string
}
