// Package render draws an OpenAWF workflow as a self-contained HTML page.
package render

import (
	"bytes"
	"embed"
	"html/template"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/dwwescalelol/awf-cli/internal/awf"
	"github.com/dwwescalelol/awf-cli/internal/build"
	"github.com/dwwescalelol/awf-cli/internal/manifest"
	"github.com/dwwescalelol/awf-cli/internal/version"
	"github.com/goccy/go-yaml"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
)

//go:embed *.html.tmpl
var templates embed.FS

var pages = template.Must(template.New("").Funcs(template.FuncMap{
	"f":  func(v float64) string { return strconv.FormatFloat(v, 'f', 1, 64) },
	"f0": func(v float64) string { return strconv.FormatFloat(v, 'f', 0, 64) },
}).ParseFS(templates, "*.html.tmpl"))

// Markdown renders without raw HTML, so a task body cannot inject script.
var markdown = goldmark.New(goldmark.WithExtensions(extension.GFM))

type Page struct {
	Name    string
	Version string
	Summary string
	// Models is the default model, or its fallback chain in order.
	Models   []string
	Effort   string
	About    About
	SHA      string
	Start    string
	Path     string
	Graph    template.HTML
	Tasks    []TaskView
	Servers  []Server
	Warnings []string
	Source   string
	CLI      string
	Scope    Scope
	// Live is the URL of an event stream that fires when the file changes.
	// Empty on a static page.
	Live string
	// Error is why the document does not validate. The page then shows what
	// parsed, under an overlay that reports it.
	Error string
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
	Timeout   string
	SHA       string
	About     About
	Outcomes  []OutcomeView
	Uses      []Use
	Artifacts []ArtifactView
	// Tag is the tag a runner puts on the task's artifacts. A line whose
	// value the runner supplies is Pending.
	Tag         []TagLine
	Input       string
	Output      string
	System      template.HTML
	Body        template.HTML
	Next        []Edge
	Start       bool
	Terminal    bool
	Unreachable bool
}

// OutcomeView is one outcome a task may report and the schema of its result.
type OutcomeView struct {
	Name   string
	Schema string
}

// ArtifactView is one artifact a task creates and where its tag goes. Server
// names the server that declares it, or is empty for the task's own.
type ArtifactView struct {
	Name      string
	Placement string
	Server    string
}

// TagLine is one trailer of a tag.
type TagLine struct {
	Key     string
	Value   string
	Pending bool
}

// tag is the tag of a task in a workflow. An empty version or sha is not known
// until the workflow is sealed.
func tag(workflow, version, sha, task string) []TagLine {
	ref := TagLine{Key: "Awf-Workflow", Value: workflow + "@" + version}
	if version == "" {
		ref = TagLine{Key: "Awf-Workflow", Value: workflow + "@<version when sealed>", Pending: true}
	}
	digest := TagLine{Key: "Awf-Workflow-Sha", Value: sha}
	if sha == "" {
		digest = TagLine{Key: "Awf-Workflow-Sha", Value: "<sha when sealed>", Pending: true}
	}
	return []TagLine{
		ref,
		digest,
		{Key: "Awf-Task", Value: task},
		{Key: "Awf-Run", Value: "<run id from the runner>", Pending: true},
	}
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
	Endpoint  string
	Tools     string
	Artifacts []string
	UsedBy    []string
}

// Workflow writes the page for a compiled workflow. doc supplies the fields
// compiling drops, such as each sha, and source is the file as written.
func Workflow(out io.Writer, path string, source []byte, doc *manifest.Workflow, w *awf.Workflow, scope Scope, live string) error {
	graph, err := SVG(w)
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
		if len(t.Artifacts) > 0 {
			t.Tag = tag(w.Name, p.Version, p.SHA, t.Name)
		}
		t.Terminal = s.IsTerminal()
		t.Unreachable = unreachable[s]
		for _, e := range s.Out {
			var on string
			if e.On != nil {
				on = e.On.Name
			}
			t.Next = append(t.Next, Edge{On: on, To: e.To.Task.Name, Retries: e.Retries, Resume: e.Session == awf.Resume})
		}
		p.Tasks = append(p.Tasks, t)
	}

	for _, srv := range w.Servers {
		s := Server{Name: srv.Name, Type: string(srv.Transport), Endpoint: endpoint(srv), Tools: tools(srv)}
		for _, a := range srv.Artifacts {
			s.Artifacts = append(s.Artifacts, a.Name)
		}
		for _, st := range w.States {
			if slices.ContainsFunc(st.Task.Uses, func(u awf.Use) bool { return u.Server == srv }) {
				s.UsedBy = append(s.UsedBy, st.Task.Name)
			}
		}
		p.Servers = append(p.Servers, s)
	}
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
	for _, kv := range doc.Artifacts {
		t.Artifacts = append(t.Artifacts, ArtifactView{Name: kv.Key, Placement: kv.Value})
	}
	if len(t.Artifacts) > 0 {
		t.Tag = tag("<workflow>", "", "", name)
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
	body, err := prose(t.Body)
	if err != nil {
		return TaskView{}, err
	}
	system, err := prose(t.System)
	if err != nil {
		return TaskView{}, err
	}
	input, err := schemaText(t.Input)
	if err != nil {
		return TaskView{}, err
	}
	output, err := schemaText(t.Output)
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
		Input:    input,
		Output:   output,
		System:   system,
		Body:     body,
	}
	if doc != nil {
		out.SHA = sha(doc.SHA)
		out.About = about(doc.License, doc.ExternalVersion, doc.Metadata)
	}
	for _, o := range t.Outcomes {
		schema, err := schemaText(o.Schema)
		if err != nil {
			return TaskView{}, err
		}
		out.Outcomes = append(out.Outcomes, OutcomeView{Name: o.Name, Schema: schema})
	}
	for _, u := range t.Uses {
		out.Uses = append(out.Uses, Use{Label: u.String(), Server: u.Server.Name})
	}
	for _, a := range t.Artifacts {
		v := ArtifactView{Name: a.Name, Placement: a.Placement}
		if a.Server != nil {
			v.Server = a.Server.Name
		}
		out.Artifacts = append(out.Artifacts, v)
	}
	return out, nil
}

func prose(text string) (template.HTML, error) {
	if text == "" {
		return "", nil
	}
	var out bytes.Buffer
	if err := markdown.Convert([]byte(text), &out); err != nil {
		return "", err
	}
	return template.HTML(out.String()), nil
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

func schemaText(schema map[string]any) (string, error) {
	if len(schema) == 0 {
		return "", nil
	}
	data, err := yaml.MarshalWithOptions(schema, yaml.IndentSequence(true))
	if err != nil {
		return "", err
	}
	return strings.TrimRight(string(data), "\n"), nil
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
