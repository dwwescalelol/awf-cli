//go:build js && wasm

// Command awf-wasm exposes validate, seal, bundle and render to JavaScript as
// the global awf object. Every call takes a document path, its text, and a map
// from path to text that $ref tasks resolve against.
package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall/js"

	"github.com/dwwescalelol/awf-cli/internal/build"
	"github.com/dwwescalelol/awf-cli/internal/load"
	"github.com/dwwescalelol/awf-cli/internal/manifest"
	"github.com/dwwescalelol/awf-cli/internal/page"
	"github.com/dwwescalelol/awf-cli/internal/render"
	"github.com/dwwescalelol/awf-cli/internal/seal"
	"github.com/dwwescalelol/awf-cli/internal/store"
	"github.com/dwwescalelol/awf-cli/internal/version"
)

type request struct {
	path  string
	data  []byte
	files map[string]string
}

func (r request) kind() store.DocumentKind {
	if path.Ext(r.path) == ".md" {
		return store.Task
	}
	return store.Workflow
}

// read looks a path up in files. Without a store a relative $ref resolves
// against the workflow's directory, so read also tries the path relative to
// that directory: files keys a relative path against the project root, the
// directory that holds the scope.
func (r request) read(p string) ([]byte, error) {
	data, ok := r.files[p]
	if rel, err := filepath.Rel(path.Dir(r.path), p); !ok && err == nil {
		data, ok = r.files[rel]
	}
	if !ok {
		return nil, fmt.Errorf("%s: %w", p, fs.ErrNotExist)
	}
	return []byte(data), nil
}

func parse(args []js.Value) request {
	r := request{path: args[0].String(), data: []byte(args[1].String()), files: map[string]string{}}
	if len(args) > 2 && args[2].Type() == js.TypeObject {
		keys := js.Global().Get("Object").Call("keys", args[2])
		for i := range keys.Length() {
			k := keys.Index(i).String()
			r.files[k] = args[2].Get(k).String()
		}
	}
	return r
}

type result map[string]any

func lines(err error) []any {
	if err == nil {
		return []any{}
	}
	var out []any
	for l := range strings.SplitSeq(err.Error(), "\n") {
		out = append(out, l)
	}
	return out
}

func validate(r request) result {
	if r.kind() == store.Task {
		_, err := load.ParseTask(r.path, r.data, nil)
		return result{"errors": lines(err), "warnings": []any{}}
	}
	f, err := load.ParseWorkflow(r.path, r.data, nil, nil, r.read)
	var warnings error
	if len(f.Warnings) > 0 {
		warnings = f.Warnings
	}
	return result{"errors": lines(err), "warnings": lines(warnings)}
}

var errNoVersion = errors.New("no version, a sealed document needs one")

func sealDoc(r request) result {
	data, sha, err := sealed(r)
	if err != nil {
		return result{"errors": lines(err)}
	}
	return result{"text": string(data), "sha": sha, "errors": []any{}}
}

func sealed(r request) ([]byte, string, error) {
	if r.kind() == store.Task {
		f, err := load.ParseTask(r.path, r.data, nil, load.RequireSealable)
		if errors.Is(err, seal.ErrSealed) {
			return nil, "", fmt.Errorf("%w, make a new draft to change it", err)
		}
		if err != nil {
			return nil, "", err
		}
		if f.Doc.Version == (version.Version{}) {
			return nil, "", fmt.Errorf("%s: %w", r.path, errNoVersion)
		}
		sha, err := seal.Task(f.Doc)
		if err != nil {
			return nil, "", err
		}
		f.Doc.SHA = &sha
		data, err := manifest.MarshalTask(f.Doc)
		return data, sha, err
	}
	f, err := load.ParseWorkflow(r.path, r.data, nil, nil, r.read, load.RequireSealable)
	if errors.Is(err, seal.ErrSealed) {
		return nil, "", fmt.Errorf("%w, make a new draft to change it", err)
	}
	if err != nil {
		return nil, "", err
	}
	var names []string
	for name := range f.Sources {
		if f.Doc.Tasks[name].Task.SHA == nil {
			names = append(names, name)
		}
	}
	if len(names) > 0 {
		slices.Sort(names)
		return nil, "", fmt.Errorf("%s: unsealed tasks %s, seal them first", r.path, strings.Join(names, ", "))
	}
	if f.Doc.Version == (version.Version{}) {
		return nil, "", fmt.Errorf("%s: %w", r.path, errNoVersion)
	}
	sha, err := seal.Workflow(f.Doc)
	if err != nil {
		return nil, "", err
	}
	f.Doc.SHA = &sha
	data, err := manifest.Marshal(f.Doc)
	return data, sha, err
}

func bundleDoc(r request) result {
	f, err := load.ParseWorkflow(r.path, r.data, nil, nil, r.read)
	if err != nil {
		return result{"errors": lines(err)}
	}
	data, err := manifest.Marshal(f.Doc)
	if err != nil {
		return result{"errors": lines(err)}
	}
	return result{"text": string(data), "errors": []any{}}
}

func renderDoc(r request) result {
	var out bytes.Buffer
	err := page.Document(&out, r.kind(), r.path, r.data, nil, nil, render.Scope{}, "", r.read)
	if err != nil && !errors.Is(err, page.ErrInvalid) {
		return result{"errors": lines(err)}
	}
	return result{"html": out.String(), "errors": lines(err)}
}

func export(fn func(request) result) js.Func {
	return js.FuncOf(func(_ js.Value, args []js.Value) (out any) {
		defer func() {
			if p := recover(); p != nil {
				out = map[string]any{"errors": []any{fmt.Sprint(p)}}
			}
		}()
		if len(args) < 2 {
			return map[string]any{"errors": []any{"want (path, text, files)"}}
		}
		return map[string]any(fn(parse(args)))
	})
}

func main() {
	js.Global().Set("awf", map[string]any{
		"version":  build.Version,
		"validate": export(validate),
		"seal":     export(sealDoc),
		"bundle":   export(bundleDoc),
		"render":   export(renderDoc),
	})
	select {}
}
