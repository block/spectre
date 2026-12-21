package rules

import (
	"context"
	"strconv"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"github.com/grafana/sobek"

	"github.com/block/spectre/internal/comparison"
	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/schema"
)

// Kind is the method that declared a rule's function. Each kind indexes its functions separately.
type Kind string

// The kinds of the rule methods' functions.
const (
	MapFunction       Kind = "map"
	NormaliseFunction Kind = "normalise"
	CompareFunction   Kind = "compare"
	UsingFunction     Kind = "using"
)

// Codec converts a protocol's payloads, or replies, to and from the values that scripts see.
type Codec[P any] struct {
	Value func(scope *javascript.Scope, payload P) (sobek.Value, error)
	Read  func(scope *javascript.Scope, value sobek.Value) (P, error)
}

// Check reads a payload as the type a rule declares, or fails.
type Check func(payload schema.Value) (schema.Value, error)

// Unchecked accepts any payload.
func Unchecked(payload schema.Value) (schema.Value, error) {
	return payload, nil
}

// SchemaCodec converts payloads held as schema values, which scripts return as JSON.
func SchemaCodec() Codec[schema.Value] {
	return CheckedCodec(Unchecked, Unchecked)
}

// CheckedCodec converts payloads held as schema values like SchemaCodec, and checks the ones that
// functions take with take, and the ones they return with give.
func CheckedCodec(take, give Check) Codec[schema.Value] {
	return Codec[schema.Value]{
		Value: func(scope *javascript.Scope, payload schema.Value) (sobek.Value, error) {
			checked, err := take(payload)
			if err != nil {
				return nil, err
			}
			return errors.WithStack2(scope.Value(checked))
		},
		Read: func(scope *javascript.Scope, value sobek.Value) (schema.Value, error) {
			read, err := scope.Read(value)
			if err != nil {
				return nil, errors.WithStack(err)
			}
			return give(read)
		},
	}
}

// Claim returns the reply of the reference's source traffic that a combine function's arguments
// identify, waiting for it. A claimed reply answers nothing else.
type Claim func(scope *javascript.Scope, arguments []sobek.Value) (sobek.Value, error)

// Offer receives the reply that a split function offers the candidate's target traffic that its
// arguments identify.
type Offer func(scope *javascript.Scope, arguments []sobek.Value) error

// functions are one runtime's rule functions of each kind.
type functions struct {
	scope  *javascript.Scope
	byKind map[Kind][]sobek.Callable
}

func newFunctions(scope *javascript.Scope) *functions {
	return &functions{scope: scope, byKind: map[Kind][]sobek.Callable{}}
}

// add appends a function of a kind, and returns its index among them.
func (f *functions) add(kind Kind, function sobek.Callable) (index int) {
	f.byKind[kind] = append(f.byKind[kind], function)
	return len(f.byKind[kind]) - 1
}

// function returns the function of a kind at index, and the scope that runs it.
func (f *functions) function(kind Kind, index int) (sobek.Callable, *javascript.Scope, error) {
	if index < 0 || index >= len(f.byKind[kind]) {
		return nil, nil, errors.Errorf("%s function %d is unavailable", kind, index)
	}
	return f.byKind[kind][index], f.scope, nil
}

// Callbacks are the rules' functions in one evaluator's runtime, so they are confined to its
// caller. The zero value stands for an evaluator that was not built with the protocol's binding.
type Callbacks struct {
	functions Option[*functions]
}

func newCallbacks(functions *functions) Callbacks {
	return Callbacks{functions: Some(functions)}
}

// Function returns the function of a kind at index, and the scope that runs it.
func (c Callbacks) Function(kind Kind, index int) (sobek.Callable, *javascript.Scope, error) {
	runtime, ok := c.functions.Get()
	if !ok {
		return nil, nil, errors.Errorf("%s function %d is unavailable", kind, index)
	}
	return runtime.function(kind, index)
}

// Map returns what a map rule's function makes of a payload from side.
func (c Callbacks) Map[P any](index int, codec Codec[P], side model.Side, payload P) (P, error) {
	function, scope, err := c.Function(MapFunction, index)
	if err != nil {
		var none P
		return none, err
	}
	return newInvocation(scope, function, codec, "map function").call(payload, scope.Runtime().ToValue(string(side)))
}

// Normalise returns what a match rule's normalise function makes of a payload.
func (c Callbacks) Normalise[P any](index int, codec Codec[P], payload P) (P, error) {
	function, scope, err := c.Function(NormaliseFunction, index)
	if err != nil {
		var none P
		return none, err
	}
	return newInvocation(scope, function, codec, "normalise function").call(payload)
}

// Compare reports whether a compare rule's function accepts the candidate's payload as the reference's.
func (c Callbacks) Compare[P any](index int, codec Codec[P], reference, candidate P) (equivalent bool, err error) {
	function, scope, err := c.Function(CompareFunction, index)
	if err != nil {
		return false, err
	}
	accepts := Codec[bool]{Read: func(_ *javascript.Scope, result sobek.Value) (bool, error) {
		accepted, isBoolean := result.Export().(bool)
		if !isBoolean {
			return false, errors.New("compare function returned a value that is not a boolean")
		}
		return accepted, nil
	}}
	arguments, err := values(scope, codec, reference, candidate)
	if err != nil {
		return false, err
	}
	return errors.WithStack2(scope.Invoke(function, "compare function threw an exception", reader(scope, accepts), arguments...))
}

// Combine answers the candidate's payload with the reply that a replacement's using function builds
// from claims, one per source. Time waiting in claims is not counted against the timeout.
func (c Callbacks) Combine[P, R any](index int, payload Codec[P], reply Codec[R], read P, claims []Claim) (R, error) {
	var none R
	using, scope, err := c.Function(UsingFunction, index)
	if err != nil {
		return none, err
	}
	failure := None[error]()
	functions := make([]sobek.Value, 0, len(claims))
	for _, claim := range claims {
		functions = append(functions, scriptFunction(scope.Runtime(), &failure, func(arguments []sobek.Value) (sobek.Value, error) {
			var claimed sobek.Value
			err := scope.Wait(func() error {
				var claimErr error
				claimed, claimErr = claim(scope, arguments)
				return claimErr
			})
			return claimed, errors.WithStack(err)
		}))
	}
	argument, err := payload.Value(scope, read)
	if err != nil {
		return none, err
	}
	combined, err := scope.Invoke(using, "replacement's using function threw an exception", reader(scope, reply), argument, Array(scope.Runtime(), functions))
	if failed, claimFailed := failure.Get(); claimFailed {
		return none, errors.WithStack(failed)
	}
	return combined, errors.WithStack(err)
}

// Split passes the replies that a replacement's using function offers for the reference's payload
// and reply to offers, one per target.
func (c Callbacks) Split[P, R any](index int, payload Codec[P], reply Codec[R], read P, replied R, offers []Offer) error {
	using, scope, err := c.Function(UsingFunction, index)
	if err != nil {
		return err
	}
	failure := None[error]()
	functions := make([]sobek.Value, 0, len(offers))
	for _, offer := range offers {
		functions = append(functions, scriptFunction(scope.Runtime(), &failure, func(arguments []sobek.Value) (sobek.Value, error) {
			return sobek.Undefined(), offer(scope, arguments)
		}))
	}
	argument, err := payload.Value(scope, read)
	if err != nil {
		return err
	}
	replyArgument, err := reply.Value(scope, replied)
	if err != nil {
		return err
	}
	ignore := func(sobek.Value) (struct{}, error) { return struct{}{}, nil }
	_, err = scope.Invoke(using, "replacement's using function threw an exception", ignore, argument, replyArgument, Array(scope.Runtime(), functions))
	if failed, offerFailed := failure.Get(); offerFailed {
		return errors.WithStack(failed)
	}
	return errors.WithStack(err)
}

// Run calls run with the rules' functions in a fresh evaluator.
func Run[D any](ctx context.Context, scripts *comparison.Scripts, handle javascript.Handle[D, Callbacks], run func(callbacks Callbacks) error) error {
	return errors.WithStack(scripts.Evaluate(ctx, func(evaluator *javascript.Evaluator) error {
		return run(handle.Instance(evaluator))
	}))
}

// invocation is a call of a function that takes a payload and returns one.
type invocation[P any] struct {
	scope    *javascript.Scope
	function sobek.Callable
	codec    Codec[P]
	name     string
}

func newInvocation[P any](scope *javascript.Scope, function sobek.Callable, codec Codec[P], name string) invocation[P] {
	return invocation[P]{scope: scope, function: function, codec: codec, name: name}
}

// call calls the function with the payload and more arguments, and reads the payload it returns.
func (i invocation[P]) call(payload P, more ...sobek.Value) (P, error) {
	argument, err := i.codec.Value(i.scope, payload)
	if err != nil {
		var none P
		return none, err
	}
	read := func(result sobek.Value) (P, error) {
		read, err := i.codec.Read(i.scope, result)
		return read, errors.Wrap(err, i.name)
	}
	return errors.WithStack2(i.scope.Invoke(i.function, i.name+" threw an exception", read, append([]sobek.Value{argument}, more...)...))
}

func values[P any](scope *javascript.Scope, codec Codec[P], payloads ...P) ([]sobek.Value, error) {
	arguments := make([]sobek.Value, 0, len(payloads))
	for _, payload := range payloads {
		argument, err := codec.Value(scope, payload)
		if err != nil {
			return nil, err
		}
		arguments = append(arguments, argument)
	}
	return arguments, nil
}

func reader[R any](scope *javascript.Scope, codec Codec[R]) func(result sobek.Value) (R, error) {
	return func(result sobek.Value) (R, error) { return codec.Read(scope, result) }
}

// scriptFunction is a script function that calls run, recording its first error in failure and
// throwing it, so the caller reports the error rather than the exception.
func scriptFunction(runtime *sobek.Runtime, failure *Option[error], run func(arguments []sobek.Value) (sobek.Value, error)) sobek.Value {
	return runtime.ToValue(func(call sobek.FunctionCall) sobek.Value {
		result, err := run(call.Arguments)
		if err != nil {
			if !failure.Ok() {
				*failure = Some(err)
			}
			panic(runtime.NewGoError(err))
		}
		return result
	})
}

// Array is a script array of elements, such as a combine function's claims.
func Array(runtime *sobek.Runtime, elements []sobek.Value) sobek.Value {
	array := runtime.NewArray()
	for index, element := range elements {
		_ = array.Set(strconv.Itoa(index), element) //nolint:errcheck // Arrays accept any index.
	}
	return array
}
