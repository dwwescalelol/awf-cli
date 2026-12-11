// Package render draws an OpenAWF workflow as a self-contained HTML page.
package render

import (
	"bytes"
	"embed"
	"encoding/json"
	"html/template"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/dwwescalelol/awf-cli/internal/awf"
	"github.com/dwwescalelol/awf-cli/internal/build"
	"github.com/dwwescalelol/awf-cli/internal/manifest"
	"github.com/dwwescalelol/awf-cli/internal/version"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
)

//go:embed *.html.tmpl
var templates embed.FS

var pages = template.Must(template.New("").Funcs(template.FuncMap{
	"f":    func(v float64) string { return strconv.FormatFloat(v, 'f', 1, 64) },
	"f0":   func(v float64) string { return strconv.FormatFloat(v, 'f', 0, 64) },
	"vars": vars,
}).ParseFS(templates, "*.html.tmpl"))

// Markdown renders without raw HTML, so a task body cannot inject script.
var markdown = goldmark.New(goldmark.WithExtensions(extension.GFM))

type Page struct {
	Name    string
	Version string
	Summary string
	// Models is the default model, or its fallback chain in order.
	Models    []string
	Effort    string
	About     About
	SHA       string
	Start     string
	Path      string
	Graph     template.HTML
	Full      template.HTML
	Legend    Legend
	Tasks     []TaskView
	Servers   []Server
	Values    []Value
	Artifacts []ArtifactRow
	Warnings  []string
	Source    string
	CLI       string
	Scope     Scope
	// Live is the URL of an event stream that fires when the file changes.
	// Empty on a static page.
	Live string
	// Error is why the document does not validate. The page then shows what
	// parsed, under an overlay that reports it.
	Error string
}

type Legend struct {
	Uses, Artifacts, Resume bool
}

// Header is what a document that does not validate still says about itself.
type Header struct {
	Name    string
	Version string
	Summary string
	SHA     string
}

// Scope lists the workflows in the store and the versions of the one on the
// page, so the page can switch to any of them.
type Scope struct {
	Dir       string
	Workflows []Link
	Versions  []Link
}

// Link is one entry of a Scope list.
type Link struct {
	Label   string
	URL     string
	Current bool
	Count   int
	Latest  bool
	Sealed  bool
	Invalid bool
}

// About is what a workflow or task says about itself in license,
// external-version and metadata.
type About struct {
	License         string
	ExternalVersion string
	Tags            []string
	Authors         []string
	Icon            string
}

type TaskView struct {
	Name     string
	Version  string
	Summary  string
	Models   []string
	Effort   string
	MaxTurns int
	// Timeout is the attempt limit in milliseconds, written in its largest
	// whole unit.
	Timeout string
	SHA     string
	About   About
	// Results lists what the task can report: one entry per outcome, or one
	// for its output. On a workflow page each carries the edge it takes.
	Results     []Result
	HasOutcomes bool
	Uses        []Use
	Artifacts   []ArtifactView
	Input       *Schema
	System      template.HTML
	Body        template.HTML
	Next        []Edge
	Start       bool
	Terminal    bool
	Unreachable bool
}

// Result is one outcome a task may report, or its output when Outcome is
// empty, with the schema of its data and the edge it takes.
type Result struct {
	Outcome string
	Schema  *Schema
	Next    *Edge
	// End is set when the task is terminal, so the result ends the run.
	End bool
}

// Schema is a JSON Schema laid out for reading: its type, what it says
// about itself, and its fields when it describes an object or an array of
// objects.
type Schema struct {
	Type   string
	Desc   string
	Enum   []string
	Notes  []string
	Fields []Field
}

// Field is one property of an object schema.
type Field struct {
	Schema
	Name     string
	Required bool
	Depth    int
	// Anchor is the field's id on the page, or empty when nothing links to it.
	Anchor string
}

// Detail reports whether the schema says more than its one-line Gist.
func (s *Schema) Detail() bool {
	return len(s.Fields) > 0 || s.Desc != "" || len(s.Enum) > 0 || len(s.Notes) > 0
}

// Gist is a one-line preview: each top-level field with its type, an optional
// field's type marked *, or the type.
func (s *Schema) Gist() string {
	if len(s.Fields) == 0 {
		return s.Type
	}
	names := make([]string, len(s.Fields))
	for i, f := range s.Fields {
		typ := f.Type
		if !f.Required {
			typ = "*" + typ
		}
		names[i] = f.Name + " " + typ
	}
	return strings.Join(names, ", ")
}

// ArtifactView is one artifact a task creates and where its tag goes.
type ArtifactView struct {
	Name      string
	Placement string
	Tool      string
}

type Edge struct {
	On      string
	To      string
	Retries *int
	Resume  bool
}

// Use is one entry of a task's uses: the server, or the qualified tool name,
// that grants the task its tools.
type Use struct {
	Label  string
	Server string
}

type Server struct {
	Name string
	Type string
	// Endpoint is the url of an http or sse server, or what starts a stdio
	// server: its command or package, then its args.
	Endpoint string
	URL      string
	Command  string
	Package  *Package
	Args     []string
	AllTools bool
	Allow    []string
	Deny     []string
	Tools    string
	Timeout  string
	OAuth    *awf.OAuth
	Env      []Secret
	Headers  []Secret
	UsedBy   []ServerUse
	ToolRows []ToolRow
	Others   bool
	Whole    []string
}

type Package struct {
	Registry, Identifier, Version, SHA string
}

type Secret struct {
	Name  string
	Refs  []string
	Fixed bool
}

type ToolRow struct {
	Name    string
	Denied  bool
	Tasks   []string
	Creates []string
}

type Value struct {
	Name    string
	Where   []string
	Servers []string
}

type ArtifactRow struct {
	Name      string
	Placement string
	Declared  bool
	Makers    []Maker
	Unused    bool
}

type Maker struct {
	Label, Href string
	Tool        bool
}

type ServerUse struct {
	Task  string
	Tools []string
}

// Workflow writes the page for a compiled workflow. doc supplies the fields
// compiling drops, such as each sha, and source is the file as written.
func Workflow(out io.Writer, path string, source []byte, doc *manifest.Workflow, w *awf.Workflow, scope Scope, live string) error {
	graph, err := SVG(w)
	if err != nil {
		return err
	}
	full, err := FullSVG(w)
	if err != nil {
		return err
	}
	p := Page{
		Name:    w.Name,
		Version: versionString(w.Version),
		Summary: w.Summary,
		Models:  w.Model,
		Effort:  w.Effort,
		About:   about(doc.License, doc.ExternalVersion, doc.Metadata),
		SHA:     sha(doc.SHA),
		Path:    path,
		Graph:   graph,
		Full:    full,
		Source:  string(source),
		CLI:     build.Version,
		Scope:   scope,
		Live:    live,
	}
	if w.Start != nil {
		p.Start = w.Start.Task.Name
	}
	for _, warning := range w.Warnings() {
		p.Warnings = append(p.Warnings, warning.Error())
	}

	unreachable := make(map[*awf.State]bool)
	for _, s := range w.Unreachable() {
		unreachable[s] = true
	}
	for _, s := range flowOrder(w) {
		t, err := task(s.Task, doc.Tasks[s.Task.Name].Task)
		if err != nil {
			return err
		}
		t.Start = s == w.Start
		t.Terminal = s.IsTerminal()
		t.Unreachable = unreachable[s]
		for _, e := range s.Out {
			var on string
			if e.On != nil {
				on = e.On.Name
			}
			t.Next = append(t.Next, Edge{On: on, To: e.To.Task.Name, Retries: e.Retries, Resume: e.Session == awf.Resume})
		}
		link(&t)
		p.Legend.Uses = p.Legend.Uses || len(t.Uses) > 0
		p.Legend.Artifacts = p.Legend.Artifacts || len(t.Artifacts) > 0
		for _, e := range t.Next {
			p.Legend.Resume = p.Legend.Resume || e.Resume
		}
		p.Tasks = append(p.Tasks, t)
	}

	for _, srv := range w.Servers {
		s := server(srv)
		for _, st := range flowOrder(w) {
			if use, ok := serverUse(st.Task, srv); ok {
				s.UsedBy = append(s.UsedBy, use)
			}
		}
		s.ToolRows, s.Others, s.Whole = toolRows(srv, flowOrder(w))
		p.Servers = append(p.Servers, s)
	}
	p.Values = values(w.Servers)
	p.Artifacts = artifactRows(w)
	return execute(out, p)
}

// Task writes the page for a stored task. name is its id.
func Task(out io.Writer, path, name string, source []byte, doc *manifest.Task) error {
	outcomes := make([]awf.Outcome, 0, len(doc.Output.Outcomes))
	for _, o := range doc.Output.Outcomes {
		outcomes = append(outcomes, awf.Outcome{Name: o.Name, Schema: o.Schema})
	}
	t, err := task(&awf.Task{
		Name:     name,
		Version:  doc.Version,
		Summary:  doc.Summary,
		Model:    doc.Model,
		Effort:   string(doc.Effort),
		MaxTurns: doc.MaxTurns,
		Timeout:  doc.Timeout,
		System:   string(doc.System),
		Input:    doc.Input,
		Output:   doc.Output.Schema,
		Outcomes: outcomes,
		Body:     string(doc.Body),
	}, doc)
	if err != nil {
		return err
	}
	for _, a := range doc.Artifacts {
		placement := a.Placement
		if a.Workflow {
			placement = "The workflow's placement."
		}
		t.Artifacts = append(t.Artifacts, ArtifactView{Name: a.Name, Placement: placement})
	}
	for _, entry := range doc.Uses {
		server, _, _ := strings.Cut(entry, "/")
		t.Uses = append(t.Uses, Use{Label: entry, Server: server})
	}
	return execute(out, Page{
		Name:    name,
		Version: t.Version,
		Summary: doc.Summary,
		About:   t.About,
		SHA:     sha(doc.SHA),
		Path:    path,
		Tasks:   []TaskView{t},
		Source:  string(source),
		CLI:     build.Version,
	})
}

// Invalid writes the page for a document that does not validate: its header
// as far as it parses, its source, and err over the top.
func Invalid(out io.Writer, path string, h Header, source []byte, err error, scope Scope, live string) error {
	return execute(out, Page{
		Name:    h.Name,
		Version: h.Version,
		Summary: h.Summary,
		SHA:     h.SHA,
		Path:    path,
		Source:  string(source),
		CLI:     build.Version,
		Scope:   scope,
		Live:    live,
		Error:   err.Error(),
	})
}

func Message(out io.Writer, title, hint, detail, live string) error {
	return run(out, "message.html.tmpl", struct{ Title, Hint, Detail, Live string }{title, hint, detail, live})
}

func WorkflowHeader(name string, doc *manifest.Workflow) Header {
	h := Header{Name: name}
	if doc == nil {
		return h
	}
	if doc.Name != "" {
		h.Name = doc.Name
	}
	h.Version, h.Summary, h.SHA = versionString(doc.Version), doc.Summary, sha(doc.SHA)
	return h
}

func TaskHeader(name string, doc *manifest.Task) Header {
	h := Header{Name: name}
	if doc != nil {
		h.Version, h.Summary, h.SHA = versionString(doc.Version), doc.Summary, sha(doc.SHA)
	}
	return h
}

func execute(out io.Writer, p Page) error { return run(out, "page.html.tmpl", p) }

func run(out io.Writer, name string, data any) error {
	var buf bytes.Buffer
	if err := pages.ExecuteTemplate(&buf, name, data); err != nil {
		return err
	}
	_, err := buf.WriteTo(out)
	return err
}

func task(t *awf.Task, doc *manifest.Task) (TaskView, error) {
	body, err := prose(t.Body, t.Name)
	if err != nil {
		return TaskView{}, err
	}
	system, err := prose(t.System, t.Name)
	if err != nil {
		return TaskView{}, err
	}
	out := TaskView{
		Name:     t.Name,
		Version:  versionString(t.Version),
		Summary:  t.Summary,
		Models:   t.Model,
		Effort:   t.Effort,
		MaxTurns: t.MaxTurns,
		Timeout:  millis(t.Timeout),
		Input:    inputView(t.Input, t.Name),
		System:   system,
		Body:     body,
	}
	if doc != nil {
		out.SHA = sha(doc.SHA)
		out.About = about(doc.License, doc.ExternalVersion, doc.Metadata)
	}
	for _, o := range t.Outcomes {
		out.Results = append(out.Results, Result{Outcome: o.Name, Schema: schemaView(o.Schema)})
	}
	out.HasOutcomes = len(t.Outcomes) > 0
	if !out.HasOutcomes && len(t.Output) > 0 {
		out.Results = append(out.Results, Result{Schema: schemaView(t.Output)})
	}
	for _, u := range t.Uses {
		out.Uses = append(out.Uses, Use{Label: u.String(), Server: u.Server.Name})
	}
	for _, m := range t.Made() {
		v := ArtifactView{Name: m.Artifact.Name, Placement: m.Artifact.Placement}
		if m.Tool != nil {
			v.Tool = m.Tool.String()
		}
		out.Artifacts = append(out.Artifacts, v)
	}
	return out, nil
}

// link gives each result of t the edge it takes. A task whose output has no
// schema still gets one result, so the page can say where it goes next.
func link(t *TaskView) {
	if len(t.Results) == 0 {
		t.Results = []Result{{}}
	}
	for i := range t.Results {
		r := &t.Results[i]
		r.End = t.Terminal
		for j := range t.Next {
			if t.Next[j].On == r.Outcome {
				r.Next = &t.Next[j]
			}
		}
	}
}

// param matches a prompt parameter, {{field}}, in rendered Markdown.
var param = regexp.MustCompile(`\{\{\s*([A-Za-z0-9_.-]+)\s*\}\}`)

// inputAnchor is the id of a top-level input field on the page, which the
// task's prompt parameters link to.
func inputAnchor(task, field string) string { return "in-" + task + "-" + field }

// inputView is the view of a task's input, with an anchor on each top-level
// field.
func inputView(schema map[string]any, task string) *Schema {
	s := schemaView(schema)
	if s == nil {
		return nil
	}
	for i := range s.Fields {
		s.Fields[i].Anchor = inputAnchor(task, s.Fields[i].Name)
	}
	return s
}

// prose renders Markdown and links each prompt parameter to its field in the
// input of task.
func prose(text, task string) (template.HTML, error) {
	if text == "" {
		return "", nil
	}
	var out bytes.Buffer
	if err := markdown.Convert([]byte(text), &out); err != nil {
		return "", err
	}
	html := param.ReplaceAllString(out.String(), `<a class="param" href="#`+inputAnchor(task, "${1}")+`">{{$1}}</a>`)
	return template.HTML(html), nil
}

func about(license, external string, m manifest.Metadata) About {
	return About{
		License:         license,
		ExternalVersion: external,
		Tags:            m.Tags(),
		Authors:         m.Authors(),
		Icon:            m.Icon(),
	}
}

// millis writes a duration in milliseconds in its largest whole unit.
func millis(ms int) string {
	switch {
	case ms <= 0:
		return ""
	case ms%3_600_000 == 0:
		return strconv.Itoa(ms/3_600_000) + " h"
	case ms%60_000 == 0:
		return strconv.Itoa(ms/60_000) + " min"
	case ms%1000 == 0:
		return strconv.Itoa(ms/1000) + " s"
	}
	return strconv.Itoa(ms) + " ms"
}

// flowOrder lists states breadth-first from the start, so tasks read in the
// order a run meets them. States the start never reaches follow by name.
func flowOrder(w *awf.Workflow) []*awf.State {
	seen := make(map[*awf.State]bool, len(w.States))
	var out []*awf.State
	if w.Start != nil {
		queue := []*awf.State{w.Start}
		seen[w.Start] = true
		for len(queue) > 0 {
			s := queue[0]
			queue = queue[1:]
			out = append(out, s)
			for _, e := range s.Out {
				if !seen[e.To] {
					seen[e.To] = true
					queue = append(queue, e.To)
				}
			}
		}
	}
	for _, s := range w.States {
		if !seen[s] {
			out = append(out, s)
		}
	}
	return out
}

// schemaView lays a schema out for reading, or returns nil for no schema.
func schemaView(schema map[string]any) *Schema {
	if len(schema) == 0 {
		return nil
	}
	s := shape(schema, 0)
	return &s
}

// maxDepth stops a pathological schema from nesting the page without end.
const maxDepth = 16

func shape(m map[string]any, depth int) Schema {
	s := Schema{Type: typeName(m)}
	s.Desc, _ = m["description"].(string)
	if s.Desc == "" {
		s.Desc, _ = m["title"].(string)
	}
	if enum, ok := m["enum"].([]any); ok {
		for _, v := range enum {
			s.Enum = append(s.Enum, scalar(v))
		}
	}
	for _, key := range []string{"const", "format", "pattern", "default", "minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum", "minLength", "maxLength", "minItems", "maxItems"} {
		if v, ok := m[key]; ok {
			s.Notes = append(s.Notes, key+" "+scalar(v))
		}
	}
	if depth >= maxDepth {
		return s
	}
	// An array of objects shows its item's fields as its own.
	for {
		items, ok := m["items"].(map[string]any)
		if !ok {
			break
		}
		m = items
	}
	props, _ := m["properties"].(map[string]any)
	required := make(map[string]bool)
	if list, ok := m["required"].([]any); ok {
		for _, r := range list {
			if name, ok := r.(string); ok {
				required[name] = true
			}
		}
	}
	names := make([]string, 0, len(props))
	for name := range props {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		sub, _ := props[name].(map[string]any)
		s.Fields = append(s.Fields, Field{Schema: shape(sub, depth+1), Name: name, Required: required[name], Depth: depth})
	}
	return s
}

// typeName writes a schema's type the way a reader expects it: string,
// object, string[] for an array, a | b for a union.
func typeName(m map[string]any) string {
	switch t := m["type"].(type) {
	case string:
		if t == "array" {
			if items, ok := m["items"].(map[string]any); ok {
				return typeName(items) + "[]"
			}
			return "any[]"
		}
		if t == "object" {
			if ap, ok := m["additionalProperties"].(map[string]any); ok && m["properties"] == nil {
				return "map of " + typeName(ap)
			}
		}
		return t
	case []any:
		parts := make([]string, 0, len(t))
		for _, v := range t {
			parts = append(parts, scalar(v))
		}
		return strings.Join(parts, " | ")
	}
	for _, key := range []string{"anyOf", "oneOf"} {
		if list, ok := m[key].([]any); ok {
			parts := make([]string, 0, len(list))
			for _, v := range list {
				sub, _ := v.(map[string]any)
				parts = append(parts, typeName(sub))
			}
			return strings.Join(parts, " | ")
		}
	}
	switch {
	case m["$ref"] != nil:
		ref, _ := m["$ref"].(string)
		return ref[strings.LastIndex(ref, "/")+1:]
	case m["properties"] != nil:
		return "object"
	case m["items"] != nil:
		items, _ := m["items"].(map[string]any)
		return typeName(items) + "[]"
	case m["enum"] != nil:
		return "enum"
	case m["const"] != nil:
		return "const"
	}
	return "any"
}

func scalar(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	data, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(data)
}

// tools says which of its tools a server lets the workflow call.
func tools(s *awf.MCPServer) string {
	switch {
	case len(s.Deny) > 0:
		return "all except " + strings.Join(s.Deny, ", ")
	case s.Allow.All:
		return "all tools"
	case len(s.Allow.Names) == 0:
		return "no tools"
	}
	return "only " + strings.Join(s.Allow.Names, ", ")
}

func toolRows(srv *awf.MCPServer, states []*awf.State) ([]ToolRow, bool, []string) {
	var rows []ToolRow
	index := make(map[string]int)
	row := func(name string) *ToolRow {
		if i, ok := index[name]; ok {
			return &rows[i]
		}
		index[name] = len(rows)
		rows = append(rows, ToolRow{Name: name, Denied: slices.Contains(srv.Deny, name)})
		return &rows[len(rows)-1]
	}
	for _, name := range srv.Allow.Names {
		row(name)
	}
	var whole []string
	for _, st := range states {
		for _, u := range st.Task.Uses {
			switch {
			case u.Server != srv:
			case u.Tool == nil:
				if !slices.Contains(whole, st.Task.Name) {
					whole = append(whole, st.Task.Name)
				}
			default:
				r := row(u.Tool.Name)
				if !slices.Contains(r.Tasks, st.Task.Name) {
					r.Tasks = append(r.Tasks, st.Task.Name)
				}
			}
		}
	}
	for _, t := range srv.Tools {
		for _, a := range t.Artifacts {
			r := row(t.Name)
			r.Creates = append(r.Creates, a.Name)
		}
	}
	for _, name := range srv.Deny {
		row(name)
	}
	return rows, srv.Allow.All, whole
}

func vars(text string) template.HTML {
	escaped := template.HTMLEscapeString(text)
	return template.HTML(placeholder.ReplaceAllStringFunc(escaped, func(ref string) string {
		return `<a class="param" href="#val-` + ref[2:len(ref)-1] + `">` + ref + `</a>`
	}))
}

func values(servers []*awf.MCPServer) []Value {
	var out []Value
	index := make(map[string]int)
	add := func(text, where, server string) {
		names, _ := manifest.Placeholders(text)
		for _, name := range names {
			i, ok := index[name]
			if !ok {
				i = len(out)
				index[name] = i
				out = append(out, Value{Name: name})
			}
			v := &out[i]
			if !slices.Contains(v.Where, where) {
				v.Where = append(v.Where, where)
			}
			if !slices.Contains(v.Servers, server) {
				v.Servers = append(v.Servers, server)
			}
		}
	}
	for _, srv := range servers {
		add(srv.URL, srv.Name+" url", srv.Name)
		for _, arg := range srv.Args {
			add(arg, srv.Name+" args", srv.Name)
		}
		for _, v := range srv.Env {
			add(v.Value, srv.Name+" env "+v.Name, srv.Name)
		}
		for _, v := range srv.Headers {
			add(v.Value, srv.Name+" header "+v.Name, srv.Name)
		}
	}
	return out
}

func artifactRows(w *awf.Workflow) []ArtifactRow {
	var rows []ArtifactRow
	index := make(map[*awf.Artifact]int)
	row := func(a *awf.Artifact) *ArtifactRow {
		if i, ok := index[a]; ok {
			return &rows[i]
		}
		index[a] = len(rows)
		rows = append(rows, ArtifactRow{Name: a.Name, Placement: a.Placement})
		return &rows[len(rows)-1]
	}
	maker := func(r *ArtifactRow, m Maker) {
		if !slices.Contains(r.Makers, m) {
			r.Makers = append(r.Makers, m)
		}
	}
	for _, a := range w.Artifacts {
		row(a).Declared = true
	}
	for _, st := range flowOrder(w) {
		for _, a := range st.Task.Artifacts {
			maker(row(a), Maker{Label: st.Task.Name, Href: "#task-" + st.Task.Name})
		}
	}
	for _, srv := range w.Servers {
		for _, t := range srv.Tools {
			for _, a := range t.Artifacts {
				maker(row(a), Maker{Label: t.String(), Href: "#mcp-" + srv.Name, Tool: true})
			}
		}
	}
	for _, a := range w.UnusedArtifacts() {
		rows[index[a]].Unused = true
	}
	return rows
}

func serverUse(t *awf.Task, srv *awf.MCPServer) (ServerUse, bool) {
	use, found, whole := ServerUse{Task: t.Name}, false, false
	for _, u := range t.Uses {
		if u.Server != srv {
			continue
		}
		found = true
		if u.Tool == nil {
			whole = true
		} else {
			use.Tools = append(use.Tools, u.Tool.Name)
		}
	}
	if whole {
		use.Tools = nil
	}
	return use, found
}

func server(srv *awf.MCPServer) Server {
	s := Server{
		Name:     srv.Name,
		Type:     string(srv.Transport),
		Endpoint: endpoint(srv),
		URL:      srv.URL,
		Command:  srv.Command,
		Args:     srv.Args,
		AllTools: srv.Allow.All,
		Allow:    srv.Allow.Names,
		Deny:     srv.Deny,
		Tools:    tools(srv),
		Timeout:  millis(srv.Timeout),
		OAuth:    srv.OAuth,
		Env:      secrets(srv.Env),
		Headers:  secrets(srv.Headers),
	}
	if p := srv.Package; p != nil {
		s.Package = &Package{Registry: p.RegistryType, Identifier: p.Identifier, Version: p.Version, SHA: p.FileSHA256}
	}
	return s
}

var placeholder = regexp.MustCompile(`\$\{[A-Za-z_][A-Za-z0-9_]*\}`)

func secrets(vars []awf.Var) []Secret {
	out := make([]Secret, 0, len(vars))
	for _, v := range vars {
		refs := placeholder.FindAllString(v.Value, -1)
		out = append(out, Secret{Name: v.Name, Refs: refs, Fixed: placeholder.ReplaceAllString(v.Value, "") != ""})
	}
	return out
}

// endpoint is the url of an http or sse server, or the command or package
// that starts a stdio server followed by its args.
func endpoint(s *awf.MCPServer) string {
	if s.URL != "" {
		return s.URL
	}
	start := s.Command
	if p := s.Package; p != nil {
		start = packageText(p)
	}
	return strings.Join(append([]string{start}, s.Args...), " ")
}

// packageText names a package as its registry does: npm name@version, pypi
// name==version, an oci image reference, or an mcpb bundle URL with its
// version.
func packageText(p *awf.Package) string {
	switch p.RegistryType {
	case "npm":
		return "npm " + p.Identifier + "@" + p.Version
	case "pypi":
		return "pypi " + p.Identifier + "==" + p.Version
	case "oci":
		return "oci " + p.Identifier + ":" + p.Version
	}
	return p.RegistryType + " " + p.Identifier + " " + p.Version
}

func versionString(v version.Version) string {
	if v == (version.Version{}) {
		return ""
	}
	return v.String()
}

func sha(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
