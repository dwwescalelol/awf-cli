package load

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/dwwescalelol/awf-cli/internal/awf"
	"github.com/dwwescalelol/awf-cli/internal/manifest"
	"github.com/dwwescalelol/awf-cli/internal/schema"
	"github.com/dwwescalelol/awf-cli/internal/seal"
	"github.com/dwwescalelol/awf-cli/internal/store"
)

type WorkflowFile struct {
	Source   []byte
	Refs     []string
	Sources  map[string]string
	Doc      *manifest.Workflow
	Compiled *awf.Workflow
	Warnings Problems
	src      *source
}

type TaskFile struct {
	Source []byte
	Doc    *manifest.TaskDocument
}

func ReadTask(path string, at *store.Entry, checks ...Check) (*TaskFile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseTask(path, data, at, checks...)
}

// ParseTask validates a task document, then runs checks on it when it is
// valid.
func ParseTask(path string, data []byte, at *store.Entry, checks ...Check) (*TaskFile, error) {
	f := &TaskFile{Source: data}
	front, body, err := manifest.SplitTask(data)
	if err != nil {
		return f, (&source{file: display(path)}).report([]error{err})
	}
	src, err := parse(path, front)
	if err != nil {
		return f, err
	}
	first := 1 + bytes.Count(data[:len(data)-len(body)], []byte("\n"))
	errs := f.read(front, body, first, at)
	if err := src.report(append(named(path, f.Doc != nil && f.Doc.SHA == nil), errs...)); err != nil {
		return f, err
	}
	return f, run(checks, path, f.Doc.SHA)
}

func (f *TaskFile) read(front []byte, body string, first int, at *store.Entry) []error {
	var invalid []error
	doc, err := manifest.TaskJSON(front, body)
	switch {
	case errors.Is(err, manifest.ErrReservedBody):
		invalid = []error{onKey("body", err)}
	case err != nil:
		invalid = []error{err}
	default:
		invalid = schema.ValidateTask(doc)
	}
	if f.Doc, err = manifest.DecodeTask(front, body); err != nil {
		f.Doc = nil
		if len(invalid) == 0 {
			invalid = []error{err}
		}
	}
	if len(invalid) > 0 {
		return invalid
	}
	errs := params("", &f.Doc.Task, inMarkdown(first))
	if err := at.CheckVersion(f.Doc.Version); err != nil {
		return append(errs, onValue("version", err))
	}
	if err := seal.CheckTask(f.Doc); err != nil {
		return append(errs, onValue("sha", err))
	}
	return errs
}

var (
	ErrUnsealedVersion = errors.New("an unsealed document in an awf scope is a draft, name it draft or seal it")
	ErrSealedDraft     = errors.New("a draft in an awf scope is never sealed, set sha to null")
	ErrUnsealed        = errors.New("not sealed")
)

func named(path string, unsealed bool) []error {
	versioned, err := store.CheckFileName(path)
	switch {
	case err != nil:
		return []error{err}
	case versioned && unsealed:
		return []error{onValue("sha", ErrUnsealedVersion)}
	case !unsealed && store.IsDraft(path) && store.InScope(path):
		return []error{onValue("sha", ErrSealedDraft)}
	}
	return nil
}

// Check is a further requirement on a valid document, given its path and sha.
type Check func(path string, sha *string) error

var (
	// RequireSealed requires a sealed document.
	RequireSealed Check = func(path string, sha *string) error {
		if sha == nil {
			return fmt.Errorf("%s: %w", path, ErrUnsealed)
		}
		return nil
	}
	// RequireSealable requires a document that is not sealed yet.
	RequireSealable Check = func(path string, sha *string) error {
		if sha != nil {
			return fmt.Errorf("%s: %w", path, seal.ErrSealed)
		}
		return nil
	}
)

func run(checks []Check, path string, sha *string) error {
	for _, c := range checks {
		if err := c(path, sha); err != nil {
			return err
		}
	}
	return nil
}

func inlineSeals(doc *manifest.Workflow) []error {
	var errs []error
	for _, name := range sorted(doc.Tasks) {
		t := doc.Tasks[name].Task
		if t == nil || t.SHA == nil {
			continue
		}
		if err := seal.CheckInline(doc.OpenAWF, t); err != nil {
			errs = append(errs, onValue("tasks/"+name+"/sha", err))
		}
	}
	return errs
}

func ReadWorkflow(path string, s *store.Store, at *store.Entry, checks ...Check) (*WorkflowFile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseWorkflow(path, data, s, at, nil, checks...)
}

type ReadFunc func(path string) ([]byte, error)

// ParseWorkflow validates a workflow document, then runs checks on it when it
// is valid.
func ParseWorkflow(path string, data []byte, s *store.Store, at *store.Entry, read ReadFunc, checks ...Check) (*WorkflowFile, error) {
	f := &WorkflowFile{Source: data}
	src, err := parse(path, data)
	if err != nil {
		return f, err
	}
	f.src = src
	errs := f.read(path, s, at, read)
	errs = append(named(path, f.Doc != nil && f.Doc.SHA == nil), errs...)
	if f.Compiled != nil {
		f.Warnings = src.warnings(f.Compiled.Warnings())
	}
	if err := src.report(errs); err != nil {
		return f, err
	}
	return f, run(checks, path, f.Doc.SHA)
}

func (f *WorkflowFile) Position(path ...string) (int, int) {
	if f.src == nil {
		return 1, 1
	}
	return f.src.position(path, true)
}

func (f *WorkflowFile) read(path string, s *store.Store, at *store.Entry, read ReadFunc) []error {
	_, invalid := schema.Validate(f.Source)
	var err error
	if f.Doc, err = manifest.Unmarshal(f.Source); err != nil {
		f.Doc = nil
		if len(invalid) == 0 {
			invalid = []error{err}
		}
	}
	if len(invalid) > 0 {
		return invalid
	}
	refs, sources, unresolved := bundle(f.Doc, base(path), s, read)
	f.Refs, f.Sources = refs, sources
	w, errs := compile(f.Doc)
	if errs = append(unresolved, errs...); len(errs) > 0 {
		return errs
	}
	f.Compiled = w
	if err := at.CheckName(f.Doc.Name); err != nil {
		errs = append(errs, onValue("name", err))
	}
	if err := at.CheckVersion(f.Doc.Version); err != nil {
		errs = append(errs, onValue("version", err))
	}
	errs = append(errs, inlineSeals(f.Doc)...)
	if len(errs) > 0 {
		return errs
	}
	if err := seal.CheckWorkflow(f.Doc); err != nil {
		return []error{onValue("sha", err)}
	}
	return nil
}

// base is the directory a relative $ref resolves against: the workflow's own
// directory (spec section 3.4).
func base(path string) string {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	return filepath.Dir(path)
}
