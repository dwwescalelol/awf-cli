// Package schema validates OpenAWF documents against the published JSON Schema.
package schema

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/dwwescalelol/awf-cli/internal/version"
	"github.com/goccy/go-yaml"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
)

var (
	ErrNotADocument = errors.New("not a document")
	ErrNoVersion    = errors.New("missing version")
	ErrNotSupported = errors.New("unsupported version")

	ErrOutcomeProperty = errors.New(`an outcome's schema declares a property named "outcome"`)
)

// named maps the location of a schema whose "not" encodes an error of spec
// section 7.1 to that error.
var named = map[string]error{
	"task.json#/$defs/task/properties/output/oneOf/0/properties/outcomes/additionalProperties": ErrOutcomeProperty,
}

type Violation struct {
	Path []string
	Err  error
}

func (v *Violation) Error() string { return v.Err.Error() }

func (v *Violation) Unwrap() error { return v.Err }

const Spec = "0.1.0"

var SpecVersion = version.MustParse(Spec)

// schemas holds <version>/schemas/workflow.json and task.json for each spec
// version.
//
//go:embed */schemas
var schemas embed.FS

// Validate checks a workflow document against workflow.json.
func Validate(data []byte) (any, []error) {
	doc, err := decode(data)
	if err != nil {
		return nil, []error{err}
	}
	return doc, check(doc, "workflow.json")
}

// ValidateTask checks a task document against task.json.
func ValidateTask(data []byte) []error {
	doc, err := decode(data)
	if err != nil {
		return []error{err}
	}
	if _, ok := doc.(map[string]any); !ok {
		return []error{fmt.Errorf("task %T: %w", doc, ErrNotADocument)}
	}
	return check(doc, "task.json")
}

// check validates doc against the named schema of the spec version doc
// declares.
func check(doc any, name string) []error {
	version, err := versionOf(doc)
	if err != nil {
		return []error{err}
	}
	sch, err := load(version, name)
	if err != nil {
		return []error{err}
	}
	err = sch.Validate(doc)
	var invalid *jsonschema.ValidationError
	if errors.As(err, &invalid) {
		return violations(invalid, doc)
	}
	if err != nil {
		return []error{err}
	}
	return nil
}

func violations(e *jsonschema.ValidationError, doc any) []error {
	if errs, ok := explain(e, doc); ok {
		return errs
	}
	causes := e.Causes
	switch e.ErrorKind.(type) {
	case *kind.OneOf, *kind.AnyOf:
		if len(causes) > 0 {
			causes = []*jsonschema.ValidationError{closest(causes)}
		}
	}
	causes = evaluated(causes)
	if len(causes) == 0 {
		return leaf(e)
	}
	var out []error
	for _, cause := range causes {
		out = append(out, violations(cause, doc)...)
	}
	return out
}

// evaluated drops the unevaluatedProperties errors from causes when another
// cause failed. A failed subschema evaluates no properties, so every property
// would otherwise also be reported as unknown.
func evaluated(causes []*jsonschema.ValidationError) []*jsonschema.ValidationError {
	unevaluated := func(e *jsonschema.ValidationError) bool {
		return strings.HasSuffix(e.SchemaURL, "/unevaluatedProperties")
	}
	if !slices.ContainsFunc(causes, func(e *jsonschema.ValidationError) bool { return !unevaluated(e) }) {
		return causes
	}
	return slices.DeleteFunc(slices.Clone(causes), unevaluated)
}

func leaf(e *jsonschema.ValidationError) []error {
	if _, ok := e.ErrorKind.(*kind.Not); ok {
		at := e.SchemaURL[strings.LastIndex(e.SchemaURL, "/schemas/")+len("/schemas/"):]
		_, at, _ = strings.Cut(at, "/")
		if err, ok := named[at]; ok {
			return []error{located(e.InstanceLocation, err)}
		}
	}
	// unevaluatedProperties rejects one unknown key at the key's own location.
	if _, ok := e.ErrorKind.(*kind.FalseSchema); ok && strings.HasSuffix(e.SchemaURL, "/unevaluatedProperties") && len(e.InstanceLocation) > 0 {
		name := e.InstanceLocation[len(e.InstanceLocation)-1]
		return []error{violation(e.InstanceLocation, &kind.AdditionalProperties{Properties: []string{name}})}
	}
	extra, ok := e.ErrorKind.(*kind.AdditionalProperties)
	if !ok {
		return []error{violation(e.InstanceLocation, e.ErrorKind)}
	}
	out := make([]error, 0, len(extra.Properties))
	for _, name := range extra.Properties {
		path := append(slices.Clone(e.InstanceLocation), name)
		out = append(out, violation(path, &kind.AdditionalProperties{Properties: []string{name}}))
	}
	return out
}

func violation(path []string, k jsonschema.ErrorKind) *Violation {
	msg := (&jsonschema.ValidationError{ErrorKind: k}).BasicOutput().Error.String()
	return located(path, errors.New(msg))
}

func located(path []string, err error) *Violation {
	if len(path) > 0 {
		err = fmt.Errorf("%s: %w", strings.Join(path, "/"), err)
	}
	return &Violation{Path: path, Err: err}
}

func closest(branches []*jsonschema.ValidationError) *jsonschema.ValidationError {
	best, depth, count := branches[0], -1, 0
	for _, b := range branches {
		d, n := extent(b)
		if d > depth || d == depth && n < count {
			best, depth, count = b, d, n
		}
	}
	return best
}

func extent(e *jsonschema.ValidationError) (int, int) {
	if len(e.Causes) == 0 {
		return len(e.InstanceLocation), 1
	}
	depth, count := 0, 0
	for _, cause := range e.Causes {
		d, n := extent(cause)
		depth, count = max(depth, d), count+n
	}
	return depth, count
}

func decode(data []byte) (any, error) {
	raw, err := yaml.YAMLToJSON(data)
	if err != nil {
		return nil, err
	}
	return jsonschema.UnmarshalJSON(bytes.NewReader(raw))
}

func versionOf(doc any) (string, error) {
	fields, ok := doc.(map[string]any)
	if !ok {
		return "", fmt.Errorf("document %T: %w", doc, ErrNotADocument)
	}
	version, ok := fields["openawf"].(string)
	if !ok {
		return "", &Violation{Path: []string{"openawf"}, Err: fmt.Errorf("openawf: %w", ErrNoVersion)}
	}
	return version, nil
}

// load compiles the named schema of a spec version. The version's other
// schemas are added so their cross references resolve.
func load(version, name string) (*jsonschema.Schema, error) {
	dir := version + "/schemas"
	entries, err := schemas.ReadDir(dir)
	if err != nil {
		return nil, &Violation{Path: []string{"openawf"}, Err: fmt.Errorf("openawf %s: %w", version, ErrNotSupported)}
	}
	base := "https://openawf.org/schemas/" + version + "/"
	c := jsonschema.NewCompiler()
	for _, e := range entries {
		data, err := schemas.ReadFile(dir + "/" + e.Name())
		if err != nil {
			return nil, err
		}
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		if err := c.AddResource(base+e.Name(), doc); err != nil {
			return nil, err
		}
	}
	return c.Compile(base + name)
}

// examples holds <version>/examples/workflows for each spec version.
//
//go:embed */examples/workflows
var examples embed.FS

// Example returns the example workflow named name for the current spec
// version.
func Example(name string) ([]byte, error) {
	return examples.ReadFile(Spec + "/examples/workflows/" + name + ".yaml")
}
