package script

import (
	"context"
	"slices"
	"strings"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"github.com/grafana/sobek"

	"github.com/block/spectre/internal/comparison"
	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/comparison/rules"
)

// errScriptsNeeded reports that selecting a rule needs a script function, so it needs an evaluator.
var errScriptsNeeded = errors.New("rule selection needs script functions")

// First selects the first rule that reads a response. A map ends this preflight because later
// selectors must run against its result, after the body has been captured and decoded.
func First(ctx context.Context, scripts *comparison.Scripts, handle Handle, plan rules.Plan[IngressSelector], request Request, response Response) (Option[Rule], error) {
	selectFirst := func(callbacks func() (rules.Callbacks, error)) (Option[Rule], error) {
		return plan.First(func(selector IngressSelector) (bool, error) {
			return selects(selector, request, response, callbacks)
		})
	}
	selected, err := selectFirst(func() (callbacks rules.Callbacks, err error) { return callbacks, errScriptsNeeded })
	if !errors.Is(err, errScriptsNeeded) {
		return selected, err
	}
	err = scripts.Evaluate(ctx, func(evaluator *javascript.Evaluator) error {
		var err error
		selected, err = selectFirst(func() (rules.Callbacks, error) { return handle.Instance(evaluator).Ingress, nil })
		return err
	})
	return selected, errors.WithStack(err)
}

// Selects tests a rule against the current response, including any status produced by a map.
func Selects(callbacks rules.Callbacks, selector IngressSelector, request Request, response Response) (bool, error) {
	return selects(selector, request, response, func() (rules.Callbacks, error) { return callbacks, nil })
}

func selects(selector IngressSelector, request Request, response Response, script func() (rules.Callbacks, error)) (bool, error) {
	if scripted, isScript := selector.Request.(RequestScript); isScript {
		callbacks, err := script()
		if err != nil {
			return false, err
		}
		if chosen, err := selectsRequest(callbacks, selector, scripted, request); err != nil || !chosen {
			return false, errors.WithStack(err)
		}
	}
	if chosen, err := selectsHeaders(selector, requestHeaderKind, selector.RequestHeaders, request.HeaderValue, script); err != nil || !chosen {
		return false, err
	}
	if chosen, err := selectsStatus(selector, response.Status, script); err != nil || !chosen {
		return false, err
	}
	return selectsHeaders(selector, responseHeaderKind, selector.ResponseHeaders, response.HeaderValue, script)
}

func selectsStatus(selector IngressSelector, status Option[int], script func() (rules.Callbacks, error)) (bool, error) {
	code, present := status.Get()
	if !present {
		_, unrestricted := selector.Status.(StatusAny)
		return unrestricted, nil
	}
	switch selected := selector.Status.(type) {
	case StatusAny:
		return true, nil
	case StatusCodes:
		return slices.Contains(selected.Codes, code), nil
	case StatusScript:
		callbacks, err := script()
		if err != nil {
			return false, err
		}
		function := newSelectorFunction(selector, statusKind, selected.Callback)
		return function.selects(callbacks, func(runtime *sobek.Runtime) (sobek.Value, error) {
			return runtime.ToValue(code), nil
		})
	}
	return false, errors.Errorf("rule %s has an unknown status selector", selector)
}

// selectsHeaders reports whether a message satisfies every header selector, where lookup reads
// the message's joined header values.
func selectsHeaders(
	selector IngressSelector,
	kind rules.Kind,
	headers []HeaderSelector,
	lookup func(name string) Option[string],
	script func() (rules.Callbacks, error),
) (bool, error) {
	for _, header := range headers {
		switch each := header.(type) {
		case HeaderValue:
			if !each.Selects(lookup(each.Name)) {
				return false, nil
			}
		case HeaderScript:
			function := newSelectorFunction(selector, kind, each.Callback)
			if chosen, err := selectsHeaderScript(function, each.Name, lookup, script); err != nil || !chosen {
				return false, err
			}
		default:
			return false, errors.Errorf("rule %s has an unknown header selector", selector)
		}
	}
	return true, nil
}

// selectsHeaderScript reports whether a header selector's function accepts the header's value.
func selectsHeaderScript(function selectorFunction, name string, lookup func(name string) Option[string], script func() (rules.Callbacks, error)) (bool, error) {
	callbacks, err := script()
	if err != nil {
		return false, err
	}
	return function.selects(callbacks, func(runtime *sobek.Runtime) (sobek.Value, error) {
		if present, found := lookup(name).Get(); found {
			return runtime.ToValue(present), nil
		}
		return sobek.Undefined(), nil
	})
}

// selectsRequest reports whether a rule's request function accepts a request.
func selectsRequest(callbacks rules.Callbacks, selector IngressSelector, scripted RequestScript, request Request) (bool, error) {
	function := newSelectorFunction(selector, requestKind, scripted.Callback)
	return function.selects(callbacks, func(runtime *sobek.Runtime) (sobek.Value, error) {
		headers := runtime.NewObject()
		for name := range request.Header {
			value, _ := request.HeaderValue(name).Get()
			if err := headers.Set(strings.ToLower(name), value); err != nil {
				return nil, errors.Wrap(err, "build request headers argument")
			}
		}
		argument := runtime.NewObject()
		for name, value := range map[string]sobek.Value{"method": runtime.ToValue(request.Method), "path": runtime.ToValue(request.Path), "headers": headers} {
			if err := argument.Set(name, value); err != nil {
				return nil, errors.Wrap(err, "build request argument")
			}
		}
		return argument, nil
	})
}

// selectorFunction is a function of a kind that a rule's selector declares.
type selectorFunction struct {
	selector IngressSelector
	kind     rules.Kind
	index    int
}

func newSelectorFunction(selector IngressSelector, kind rules.Kind, index int) selectorFunction {
	return selectorFunction{selector: selector, kind: kind, index: index}
}

// selects calls the function with the argument that build makes.
func (f selectorFunction) selects(callbacks rules.Callbacks, build func(runtime *sobek.Runtime) (sobek.Value, error)) (bool, error) {
	selector := f.selector
	callback, scope, err := callbacks.Function(f.kind, f.index)
	if err != nil {
		return false, errors.Wrapf(err, "rule %s", selector)
	}
	argument, err := build(scope.Runtime())
	if err != nil {
		return false, err
	}
	read := func(result sobek.Value) (bool, error) {
		chosen, ok := result.Export().(bool)
		if !ok {
			return false, errors.Errorf("JavaScript selector of rule %s returned a value that is not a boolean", selector)
		}
		return chosen, nil
	}
	chosen, err := scope.Invoke(callback, "JavaScript selector of rule "+selector.String()+" threw an exception", read, argument)
	return chosen, errors.WithStack(err)
}
