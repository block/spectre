package scripted

import (
	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"github.com/grafana/sobek"

	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols/redis/command"
	"github.com/block/spectre/internal/protocols/redis/resp"
)

// Claim returns the reply of the reference's command with these arguments after the source's name.
type Claim func(arguments []string) (resp.Value, error)

// Replied is a reference command and its reply, which a split splits.
type Replied struct {
	Command command.Command
	Reply   resp.Value
}

// Offer receives a reply that a split offers the candidate's command of the pattern at index, with its arguments.
type Offer func(index int, arguments []string, reply resp.Value) error

// functionKind is the method that a rule's function was declared with.
type functionKind string

// The functions of each method, which the rules index separately.
const (
	normaliseFunction functionKind = "normalise"
	mapFunction       functionKind = "map"
	compareFunction   functionKind = "compare"
	usingFunction     functionKind = "using"
)

// runtimeCallbacks are one runtime's rule functions of each kind, indexed as the rules name them.
type runtimeCallbacks struct {
	scope     *javascript.Scope
	functions map[functionKind][]sobek.Callable
}

func newRuntimeCallbacks(scope *javascript.Scope) *runtimeCallbacks {
	return &runtimeCallbacks{scope: scope, functions: map[functionKind][]sobek.Callable{}}
}

// add appends a function of a kind, and returns its index among them.
func (r *runtimeCallbacks) add(kind functionKind, function sobek.Callable) (index int) {
	r.functions[kind] = append(r.functions[kind], function)
	return len(r.functions[kind]) - 1
}

// function returns the function of a kind at index, and the scope that runs it.
func (r *runtimeCallbacks) function(kind functionKind, index int) (sobek.Callable, *javascript.Scope, error) {
	functions := r.functions[kind]
	if index < 0 || index >= len(functions) {
		return nil, nil, errors.Errorf("Redis %s function %d is unavailable", kind, index)
	}
	return functions[index], r.scope, nil
}

// Callbacks are the rules' functions in one evaluator's runtime, so they are confined to its
// caller. The zero value stands for an evaluator that was not built with the binding.
type Callbacks struct {
	runtime Option[*runtimeCallbacks]
}

func newCallbacks(runtime *runtimeCallbacks) Callbacks {
	return Callbacks{runtime: Some(runtime)}
}

// function returns the function of a kind at index, and the scope that runs it.
func (c Callbacks) function(kind functionKind, index int) (sobek.Callable, *javascript.Scope, error) {
	runtime, ok := c.runtime.Get()
	if !ok {
		return nil, nil, errors.Errorf("Redis %s function %d is unavailable", kind, index)
	}
	return runtime.function(kind, index)
}

// Normalise returns what a match rule's normalise function makes of a command.
func (c Callbacks) Normalise(index int, read command.Command) (command.Command, error) {
	function, scope, err := c.function(normaliseFunction, index)
	if err != nil {
		return nil, err
	}
	return newBound(scope, function, "Redis normalise function").mapCommand(read)
}

// Map returns what a map rule's function makes of a command from side.
func (c Callbacks) Map(index int, side model.Side, read command.Command) (command.Command, error) {
	function, scope, err := c.function(mapFunction, index)
	if err != nil {
		return nil, err
	}
	return newBound(scope, function, "Redis map function").mapCommand(read, scope.Runtime().ToValue(string(side)))
}

// bound is a rule's function, the scope that runs it, and its name in errors.
type bound struct {
	scope    *javascript.Scope
	function sobek.Callable
	name     string
}

func newBound(scope *javascript.Scope, function sobek.Callable, name string) bound {
	return bound{scope: scope, function: function, name: name}
}

// mapCommand calls the function with a command and more arguments, and reads the command it returns.
func (b bound) mapCommand(read command.Command, more ...sobek.Value) (command.Command, error) {
	runtime := b.scope.Runtime()
	argument, err := commandValue(runtime, read)
	if err != nil {
		return nil, err
	}
	readResult := func(result sobek.Value) (command.Command, error) {
		mapped, err := readCommand(runtime, result)
		return mapped, errors.Wrap(err, b.name)
	}
	return errors.WithStack2(b.scope.Invoke(b.function, b.name+" threw an exception", readResult, append([]sobek.Value{argument}, more...)...))
}

// Compare reports whether a compare rule's function accepts the candidate's command as the reference's.
func (c Callbacks) Compare(index int, reference, candidate command.Command) (equivalent bool, err error) {
	function, scope, err := c.function(compareFunction, index)
	if err != nil {
		return false, err
	}
	runtime := scope.Runtime()
	referenceValue, err := commandValue(runtime, reference)
	if err != nil {
		return false, err
	}
	candidateValue, err := commandValue(runtime, candidate)
	if err != nil {
		return false, err
	}
	read := func(result sobek.Value) (bool, error) {
		accepted, isBoolean := result.Export().(bool)
		if !isBoolean {
			return false, errors.New("Redis compare function returned a value that is not a boolean")
		}
		return accepted, nil
	}
	return errors.WithStack2(scope.Invoke(function, "Redis compare function threw an exception", read, referenceValue, candidateValue))
}

// Combine answers a candidate command with the reply a replacement's using function builds from claims,
// one per source. Time waiting in claims is not counted against the timeout.
func (c Callbacks) Combine(index int, read command.Command, claims []Claim) (resp.Value, error) {
	using, scope, err := c.function(usingFunction, index)
	if err != nil {
		return resp.Value{}, err
	}
	runtime := scope.Runtime()
	failure := None[error]()
	functions := make([]sobek.Value, 0, len(claims))
	for _, claim := range claims {
		functions = append(functions, runtime.ToValue(func(call sobek.FunctionCall) sobek.Value {
			var reply resp.Value
			err := scope.Wait(func() error {
				var claimErr error
				reply, claimErr = claim(texts(call.Arguments))
				return claimErr
			})
			if err != nil {
				failure = Some(err)
				panic(runtime.NewGoError(err))
			}
			return replyValue(runtime, reply)
		}))
	}
	argument, err := commandValue(runtime, read)
	if err != nil {
		return resp.Value{}, err
	}
	reply, err := scope.Invoke(using, "Redis replacement's using function threw an exception", readReply, argument, arrayValue(runtime, functions))
	if failed, claimFailed := failure.Get(); claimFailed {
		return resp.Value{}, errors.WithStack(failed)
	}
	return reply, errors.WithStack(err)
}

// Split passes the replies that a replacement's using function offers for a reference command's reply to offer.
func (c Callbacks) Split(action ActionSplit, replied Replied, offer Offer) error {
	using, scope, err := c.function(usingFunction, action.Replacement)
	if err != nil {
		return err
	}
	runtime := scope.Runtime()
	failure := None[error]()
	functions := make([]sobek.Value, 0, len(action.Commands))
	for pattern := range len(action.Commands) {
		functions = append(functions, runtime.ToValue(func(call sobek.FunctionCall) sobek.Value {
			err := errors.New("an offer requires a reply after its arguments")
			if last := len(call.Arguments) - 1; last >= 0 {
				var offered resp.Value
				if offered, err = readReply(call.Arguments[last]); err == nil {
					err = offer(pattern, texts(call.Arguments[:last]), offered)
				}
			}
			if err != nil {
				failure = Some(err)
				panic(runtime.NewGoError(err))
			}
			return sobek.Undefined()
		}))
	}
	argument, err := commandValue(runtime, replied.Command)
	if err != nil {
		return err
	}
	ignore := func(sobek.Value) (struct{}, error) { return struct{}{}, nil }
	_, err = scope.Invoke(using, "Redis replacement's using function threw an exception", ignore,
		argument, replyValue(runtime, replied.Reply), arrayValue(runtime, functions))
	if failed, offerFailed := failure.Get(); offerFailed {
		return errors.WithStack(failed)
	}
	return errors.WithStack(err)
}

// texts are a call's arguments as strings.
func texts(arguments []sobek.Value) []string {
	read := make([]string, 0, len(arguments))
	for _, argument := range arguments {
		read = append(read, argument.String())
	}
	return read
}
