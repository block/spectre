package authz

import (
	"context"
	_ "embed"
	"encoding/json"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alecthomas/errors"
	"github.com/grafana/sobek"
	ts "github.com/microsoft/TypeScript/tsc/shim/typescript"
)

//go:embed authz.d.ts
var declarations string

const (
	declarationFile = "/spectre.authz.d.ts"
	policyRoot      = "/policy/"
	// checkFile type-checks the policy's default export against the signature the server calls.
	checkFile = "/authorize-signature.ts"
)

// policy is a checked and linked policy module. Sobek runtimes are single-threaded,
// so each call takes a runtime from the pool, which evaluates the module once.
type policy struct {
	module   *sobek.SourceTextModuleRecord
	timeout  time.Duration
	runtimes sync.Pool
}

// compile type-checks and links the policy that config names, then evaluates it once
// so that a module that throws or has no default export fails at startup.
func compile(ctx context.Context, config Config) (*policy, error) {
	if err := config.Validate(); err != nil {
		return nil, err
	}
	source, err := os.ReadFile(config.Policy)
	if err != nil {
		return nil, errors.Wrap(err, "read authorization policy")
	}
	name := policyRoot + path.Base(filepath.ToSlash(config.Policy))
	// JSON strings are valid TypeScript string literals.
	specifier, _ := json.Marshal("." + name) //nolint:errcheck // Strings always encode.
	files := map[string]string{
		declarationFile: declarations,
		name:            string(source),
		checkFile: "import authorize from " + string(specifier) + ";\n" +
			"import type { Request } from \"spectre.authz\";\n" +
			"export const checked: (request: Request) => boolean = authorize;\n",
	}
	if _, err := ts.NewProgram(ctx, files); err != nil {
		return nil, errors.Wrap(err, "check authorization policy")
	}
	code, diagnostics := ts.Transpile(ctx, name, string(source))
	if len(diagnostics) != 0 {
		return nil, errors.Errorf("transpile authorization policy: %s", strings.Join(diagnostics, "; "))
	}
	module, err := sobek.ParseModule(name, code, resolveNone)
	if err != nil {
		return nil, errors.Wrap(err, "parse authorization policy")
	}
	if err := module.Link(); err != nil {
		return nil, errors.Wrap(err, "link authorization policy")
	}
	compiled := &policy{module: module, timeout: config.Timeout}
	err = compiled.withRuntime(ctx, func(runtime *sobek.Runtime) error {
		_, err := compiled.authorizer(runtime)
		return err
	})
	if err != nil {
		return nil, err
	}
	return compiled, nil
}

// resolveNone rejects every import that survives transpilation. The policy may
// import types from "spectre.authz", which transpilation erases.
func resolveNone(_ any, specifier string) (sobek.ModuleRecord, error) {
	return nil, errors.Errorf("authorization policy cannot import %q", specifier)
}

// allow reports whether the policy's default export returns true for request.
func (p *policy) allow(ctx context.Context, request *http.Request) (allowed bool, err error) {
	err = p.withRuntime(ctx, func(runtime *sobek.Runtime) error {
		authorize, err := p.authorizer(runtime)
		if err != nil {
			return err
		}
		result, err := authorize(sobek.Undefined(), input(runtime, request))
		if err != nil {
			return errors.Wrap(err, "run authorization policy")
		}
		allowed = result.StrictEquals(runtime.ToValue(true))
		return nil
	})
	return allowed, err
}

// withRuntime runs function on a pooled runtime within the policy's timeout. An
// interrupted runtime stays interrupted, so it is not returned to the pool.
func (p *policy) withRuntime(ctx context.Context, function func(runtime *sobek.Runtime) error) error {
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	runtime, ok := p.runtimes.Get().(*sobek.Runtime)
	if !ok {
		runtime = sobek.New()
		runtime.SetMaxCallStackSize(1024)
	}
	stop := watchRuntime(ctx, runtime)
	err := function(runtime)
	stop()
	if ctx.Err() != nil {
		return errors.Join(err, errors.Wrap(ctx.Err(), "run authorization policy"))
	}
	p.runtimes.Put(runtime)
	return err
}

// authorizer evaluates the module in runtime on first use and returns its default export.
func (p *policy) authorizer(runtime *sobek.Runtime) (sobek.Callable, error) {
	if runtime.GetModuleInstance(p.module) == nil {
		promise := p.module.Evaluate(runtime)
		switch promise.State() {
		case sobek.PromiseStateFulfilled:
		case sobek.PromiseStateRejected:
			return nil, errors.Errorf("evaluate authorization policy: %v", promise.Result())
		case sobek.PromiseStatePending:
			return nil, errors.New("evaluate authorization policy: evaluation did not finish synchronously")
		}
	}
	authorize, ok := sobek.AssertFunction(runtime.NamespaceObjectFor(p.module).Get("default"))
	if !ok {
		return nil, errors.New("authorization policy's default export is not a function")
	}
	return authorize, nil
}

// input builds the policy's Request, declared in authz.d.ts. Go keeps the Host
// header in the request's Host field, so it is not among the headers.
func input(runtime *sobek.Runtime, request *http.Request) *sobek.Object {
	headers := runtime.NewObject()
	for name, values := range request.Header {
		list := runtime.NewArray()
		for index, value := range values {
			_ = list.Set(strconv.Itoa(index), value) //nolint:errcheck // Arrays accept any index.
		}
		_ = headers.Set(strings.ToLower(name), list) //nolint:errcheck // New objects accept any property.
	}
	object := runtime.NewObject()
	_ = object.Set("method", request.Method) //nolint:errcheck // New objects accept any property.
	_ = object.Set("path", request.URL.Path) //nolint:errcheck // New objects accept any property.
	_ = object.Set("headers", headers)       //nolint:errcheck // New objects accept any property.
	return object
}

// watchRuntime interrupts runtime when ctx ends. The returned stop waits for an
// interrupt in progress, so the runtime is not interrupted after stop returns.
func watchRuntime(ctx context.Context, runtime *sobek.Runtime) (stop func()) {
	interrupted := make(chan struct{})
	cancel := context.AfterFunc(ctx, func() {
		runtime.Interrupt(ctx.Err())
		close(interrupted)
	})
	return func() {
		if !cancel() {
			<-interrupted
		}
	}
}
