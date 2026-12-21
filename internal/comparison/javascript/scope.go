package javascript

import (
	. "github.com/alecthomas/types/optional"
	"github.com/grafana/sobek"

	"github.com/block/spectre/internal/schema"
)

// Scope is what a binding builds its members with in one runtime. A binding's script
// functions run on the runtime's goroutine, so they may call a Scope without locking.
type Scope struct {
	runtime  *sobek.Runtime
	schema   *schema.Schema
	registry *callbackRegistry
}

func newScope(runtime *sobek.Runtime, loaded *schema.Schema, registry *callbackRegistry) *Scope {
	return &Scope{runtime: runtime, schema: loaded, registry: registry}
}

// Runtime returns the runtime that the binding defines its members in.
func (s *Scope) Runtime() *sobek.Runtime {
	return s.runtime
}

// Schema returns the payload types that the scripts were checked against.
func (s *Scope) Schema() *schema.Schema {
	return s.schema
}

// DeclareEndpoint records an endpoint that the engine pairs by. Called from a script
// function, it throws a TypeError for an endpoint the scripts already declared.
func (s *Scope) DeclareEndpoint(endpoint Endpoint) {
	s.registry.declareEndpoint(endpoint)
}

// DeclareReplacement records a replacement that the engine pairs by, with the script
// functions that map its requests and build its responses.
func (s *Scope) DeclareReplacement(replacement Replacement, request, response sobek.Callable) {
	s.registry.declareReplacement(replacement, replacementCallbacks{request: request, response: response})
}

// Call runs a script callback under the evaluator's timeout, converting values as JSON.
// An undefined result is None. It is available once the scripts have been evaluated.
func (s *Scope) Call(callback sobek.Callable, arguments ...schema.Value) (Option[schema.Value], error) {
	defer s.registry.count()()
	return s.registry.call(callback, arguments)
}

// Value copies a value into the runtime, so a script function can take it. It is available once
// the scripts have been evaluated.
func (s *Scope) Value(value schema.Value) (sobek.Value, error) {
	return s.registry.value(value)
}

// Read detaches a value that a script function returned, as JSON of type unknown. It is available
// once the scripts have been evaluated.
func (s *Scope) Read(value sobek.Value) (schema.Value, error) {
	return s.registry.read(value)
}

// Invoke calls a script callback with runtime values and reads its result, which can run getters, under
// the evaluator's timeout. An exception becomes an error with message, but an interruption is kept.
func (s *Scope) Invoke[T any](callback sobek.Callable, message string, read func(result sobek.Value) (T, error), arguments ...sobek.Value) (T, error) {
	defer s.registry.count()()
	var value T
	var readErr error
	// Reading from Go outside a call panics on a getter's exception or interruption, so read inside one.
	invoke, _ := sobek.AssertFunction(s.runtime.ToValue(func(sobek.FunctionCall) sobek.Value {
		result, err := callback(sobek.Undefined(), arguments...)
		if err != nil {
			panic(err)
		}
		value, readErr = read(result)
		return sobek.Undefined()
	}))
	if _, err := invoke(sobek.Undefined()); err != nil {
		var none T
		return none, scriptError(err, message)
	}
	return value, readErr
}

// Wait runs a function that a script callback waits on, such as for a reply from a database,
// without counting the time against the evaluator's timeout.
func (s *Scope) Wait(wait func() error) error {
	defer s.registry.exclude()()
	return wait()
}

// StringArgument reads a call's non-empty string argument, throwing a TypeError named
// spectre.<name> <argument> otherwise.
func (s *Scope) StringArgument(call sobek.FunctionCall, index int, name, argument string) string {
	return stringArgument(s.runtime, call, index, name, argument)
}

// TypeNameArgument reads a call's type name argument, as StringArgument reads a string.
func (s *Scope) TypeNameArgument(call sobek.FunctionCall, index int, name, argument string) schema.TypeRef {
	return schema.TypeRef(stringArgument(s.runtime, call, index, name, argument))
}
