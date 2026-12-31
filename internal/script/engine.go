package script

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"strings"

	"github.com/MoeForge/moejs"
)

// memoryLimit is approximate.
const memoryLimit = 64 << 20

//go:embed prelude.js
var prelude string

// engine is a loaded script. The JavaScript engine is used here only.
type engine struct {
	rt     *moejs.Runtime
	path   string
	invoke moejs.Value // prelude.js's result
	fn     moejs.Value // the script's handle
}

// load runs the script's top level. The end of ctx stops it, and handle too.
func load(ctx context.Context, path, source string, log func(string), file func(string) (string, error)) (*engine, error) {
	e := &engine{path: path, rt: moejs.NewRuntime(moejs.Options{MemoryLimit: memoryLimit, DisableDynamicCode: true})}
	context.AfterFunc(ctx, func() { e.rt.Interrupt(ctx.Err()) })

	hostLog := e.rt.Function("log", 1, func(_ *moejs.Realm, _ moejs.Value, args []moejs.Value) (moejs.Value, error) {
		log(args[0].String())
		return moejs.Undefined(), nil
	})
	hostFile := e.rt.Function("file", 1, func(_ *moejs.Realm, _ moejs.Value, args []moejs.Value) (moejs.Value, error) {
		text, err := file(args[0].String())
		if err != nil {
			return moejs.Undefined(), err
		}
		return moejs.String(text), nil
	})
	setup, err := e.eval(ctx, "<machbox>", prelude)
	if err != nil {
		return nil, err
	}
	if e.invoke, err = e.rt.CallFunction(setup, moejs.Undefined(), hostLog, hostFile); err != nil {
		return nil, e.explain(err)
	}
	if _, err = e.eval(ctx, path, source); err != nil {
		return nil, err
	}
	// Not a property of the global object if it is a const.
	if e.fn, err = e.eval(ctx, path, `typeof handle === "function" ? handle : undefined`); err != nil {
		return nil, err
	}
	if !e.fn.IsObject() {
		return nil, fmt.Errorf("%s: no function handle(req)", path)
	}
	return e, nil
}

// handle answers a request, both as JSON.
func (e *engine) handle(request string) (string, error) {
	v, err := e.rt.CallFunction(e.invoke, moejs.Undefined(), e.fn, moejs.String(request))
	if err != nil {
		return "", e.explain(err)
	}
	return v.String(), nil
}

func (e *engine) eval(ctx context.Context, name, source string) (moejs.Value, error) {
	s, err := moejs.CompileScriptWith(name, source, moejs.CompileOptions{Context: ctx})
	if err != nil {
		return moejs.Undefined(), e.explain(err)
	}
	v, err := e.rt.RunScript(s)
	if err != nil {
		return moejs.Undefined(), e.explain(err)
	}
	return v, nil
}

// explain says what went wrong in one line, for the plugin's author.
func (e *engine) explain(err error) error {
	var (
		syntax    *moejs.SyntaxError
		exception *moejs.Exception
	)
	switch {
	case errors.As(err, &syntax), errors.Is(err, context.Canceled):
		return err // a SyntaxError says where
	case errors.Is(err, moejs.ErrMemoryLimit):
		return fmt.Errorf("%s: used more than %d MiB of memory", e.path, memoryLimit>>20)
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("%s: took longer than %s", e.path, scriptTimeout)
	case errors.As(err, &exception):
		for line := range strings.Lines(e.rt.StackTrace(exception)) {
			if at := strings.TrimSpace(line); strings.HasPrefix(at, "at ") && strings.Contains(at, e.path+":") {
				return fmt.Errorf("%s: %w (%s)", e.path, err, at)
			}
		}
	}
	return fmt.Errorf("%s: %w", e.path, err)
}
