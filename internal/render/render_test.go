package render

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dwwescalelol/awf-cli/internal/awf"
	"github.com/dwwescalelol/awf-cli/internal/load"
	"github.com/dwwescalelol/awf-cli/internal/manifest"
)

// examples holds the spec's example workflows, synced by scripts/sync-spec.sh.
var examples = filepath.Join("..", "schema", "0.1.0", "examples", "workflows")

func TestSpecFields(t *testing.T) {
	path := filepath.Join(examples, "feat-dev-small.yaml")
	f, err := load.ReadWorkflow(path, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := Workflow(&out, path, f.Source, f.Doc, f.Compiled, Scope{}, ""); err != nil {
		t.Fatal(err)
	}
	page := out.String()
	for _, want := range []string{
		`<dt>License</dt><dd>Apache-2.0</dd>`,
		`<dt>External version</dt><dd>7c1e4b2a-9d3f-4e6a-b8c0-2f5d1a9e3b47</dd>`,
		`<dt>Authors</dt><dd>OpenAWF</dd>`,
		`<span class="tag">development</span><span class="tag">review</span>`,
		`<dt>Model chain</dt><dd><ol class="chain"><li>anthropic/claude-opus-5-5</li><li>anthropic/claude-sonnet-5</li></ol></dd>`,
		`<h4 class="part">System</h4>`,
		`<code class="rtitle">fail</code><span class="arrow">→</span><a href="#task-create-diff">create-diff</a>`,
		`<code class="fname">errors</code><code class="ftype">string[]</code></span>`,
		`<a href="#task-create-diff">create-diff</a><span class="policy">2 retries, resumes the session</span>`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page has no %q", want)
		}
	}
}

func TestTaskPage(t *testing.T) {
	var out bytes.Buffer
	doc := &manifest.Task{
		Summary:         "Say hello.",
		License:         "MIT",
		ExternalVersion: "ext-1",
		Metadata:        manifest.Metadata{{Key: "icon", Value: "hello.svg"}, {Key: "authors", Value: []any{"Ada", "Lin"}}},
		Model:           manifest.Models{"anthropic/claude-sonnet-5"},
		Effort:          manifest.Low,
		MaxTurns:        3,
		Timeout:         1500,
		Output:          manifest.Output{Schema: map[string]any{"type": "string"}},
		Body:            "Say hello.",
	}
	if err := Task(&out, "hello.md", "hello", nil, doc); err != nil {
		t.Fatal(err)
	}
	page := out.String()
	for _, want := range []string{
		`<img class="icon" src="hello.svg" alt="">`,
		`<dt>Model</dt><dd><code>anthropic/claude-sonnet-5</code></dd>`,
		`<dt>Effort</dt><dd>low</dd>`,
		`<dt>Max turns</dt><dd>3</dd>`,
		`<dt>Timeout</dt><dd>1500 ms per attempt</dd>`,
		`<dt>Authors</dt><dd>Ada, Lin</dd>`,
		`<dt>External version</dt><dd><code>ext-1</code></dd>`,
		`<h3 class="section-label">Output</h3>`,
		`<span class="rsub" title="string"><span class="ftype">string</span></span>`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page has no %q", want)
		}
	}
}

func TestMillis(t *testing.T) {
	for ms, want := range map[int]string{0: "", 1500: "1500 ms", 2000: "2 s", 300000: "5 min", 7200000: "2 h"} {
		if got := millis(ms); got != want {
			t.Errorf("millis(%d) = %q, want %q", ms, got, want)
		}
	}
}

func renderBranchy(t *testing.T) string {
	t.Helper()
	path := filepath.Join("testdata", "branchy.yaml")
	f, err := load.ReadWorkflow(path, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := Workflow(&out, path, f.Source, f.Doc, f.Compiled, Scope{}, ""); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestWorkflowPage(t *testing.T) {
	out := renderBranchy(t)
	for _, want := range []string{
		`<h1>triage-loop</h1>`,
		`id="task-intake"`,
		`data-task="orphan"`,
		`class="node terminal"`,
		`class="node unreached"`,
		`unreachable from start`,
		`id="mcp-tracker"`,
		`<th>kind</th>`,
		`<details class="server" id="mcp-tracker">`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("page has no %q", want)
		}
	}
	if strings.Contains(out, "<script>alert") {
		t.Error("task body raw HTML reached the page")
	}
}

func TestFlowOrder(t *testing.T) {
	f, err := load.ReadWorkflow(filepath.Join("testdata", "branchy.yaml"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	w := f.Compiled
	var names []string
	for _, s := range flowOrder(w) {
		names = append(names, s.Task.Name)
	}
	got := strings.Join(names, " ")
	want := "intake reproduce report answer fix orphan"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestLayoutRanks(t *testing.T) {
	f, err := load.ReadWorkflow(filepath.Join("testdata", "branchy.yaml"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	w := f.Compiled
	l := layout(w)
	ranks := make(map[string]int)
	for _, n := range l.nodes {
		ranks[n.state.Task.Name] = n.rank
	}
	// Back edges do not push a state down, so the retry loops keep fix above report.
	want := map[string]int{"intake": 0, "orphan": 0, "reproduce": 1, "answer": 1, "fix": 2, "report": 3}
	for name, rank := range want {
		if ranks[name] != rank {
			t.Errorf("%s: rank %d, want %d", name, ranks[name], rank)
		}
	}
}

func TestServers(t *testing.T) {
	path := filepath.Join(examples, "pr-review.yaml")
	f, err := load.ReadWorkflow(path, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := Workflow(&out, path, f.Source, f.Doc, f.Compiled, Scope{}, ""); err != nil {
		t.Fatal(err)
	}
	page := out.String()
	for _, want := range []string{
		`<code class="brief" title="https://api.githubcopilot.com/mcp/">https://api.githubcopilot.com/mcp/</code>`,
		`<dt>Timeout</dt><dd>1 min per tool call</dd>`,
		`<code class="sname">Authorization</code><a class="param" href="#val-GITHUB_TOKEN">${GITHUB_TOKEN}</a><span class="policy">with fixed text</span>`,
		`<dt>Package</dt><dd><code>@modelcontextprotocol/server-filesystem</code> <span class="muted">npm 2.0.0</span></dd>`,
		`<dt>Args</dt><dd class="argv"><code><a class="param" href="#val-REPO_DIR">${REPO_DIR}</a></code></dd>`,
		`<td><code>create_pull_request_review</code></td>`,
		`<a href="#task-comment">comment</a>, <a href="#task-approve">approve</a></td>`,
		`<a class="art" href="#art-review">review</a>`,
		`<a href="#task-gather">gather</a> takes every allowed tool.`,
		`<code class="ref">${GITHUB_TOKEN}</code></td><td>github header Authorization</td>`,
		`<tr id="val-REPO_DIR"><td><code class="ref">${REPO_DIR}</code></td><td>files args</td>`,
		`<tr id="art-review">`,
		`<a class="chip tool" href="#mcp-github">github/create_pull_request_review</a>`,
		`<dialog class="full" data-full`,
		"<g class=\"res tool\" data-key=\"github/create_pull_request_review\" data-tip=\"github/create_pull_request_review\n\nCalled by: approve, comment\nCreates: review\">",
		"<g class=\"res artifact\" data-key=\"review\" data-tip=\"review\nEnd the review body with the tag.\nCreated by: github/create_pull_request_review\">",
		`class="link creates"`,
		`class="badge server"`,
		`class="badge artifact"`,
		`<a class="chip" href="#mcp-github">github/get_pull_request</a>`,
		`<a class="chip" href="#mcp-files">files</a>`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page has no %q", want)
		}
	}
}

func TestSecrets(t *testing.T) {
	got := secrets([]awf.Var{{Name: "A", Value: "${A}"}, {Name: "B", Value: "Bearer ${T}"}, {Name: "C", Value: "plain"}})
	if len(got[0].Refs) != 1 || got[0].Fixed {
		t.Errorf("A %+v", got[0])
	}
	if got[1].Refs[0] != "${T}" || !got[1].Fixed {
		t.Errorf("B %+v", got[1])
	}
	if len(got[2].Refs) != 0 || !got[2].Fixed {
		t.Errorf("C %+v", got[2])
	}
}

func TestSchemaView(t *testing.T) {
	s := schemaView(map[string]any{
		"type":     "object",
		"required": []any{"items"},
		"properties": map[string]any{
			"items": map[string]any{
				"type":        "array",
				"description": "Things.",
				"items": map[string]any{
					"type":       "object",
					"properties": map[string]any{"kind": map[string]any{"enum": []any{"a", "b"}}},
				},
			},
			"note": map[string]any{"type": []any{"string", "null"}, "format": "uri"},
		},
	})
	if got := s.Gist(); got != "items object[], note *string | null" {
		t.Errorf("gist %q", got)
	}
	items, note := s.Fields[0], s.Fields[1]
	if items.Type != "object[]" || !items.Required || items.Desc != "Things." || items.Fields[0].Name != "kind" {
		t.Errorf("items %+v", items)
	}
	if kind := items.Fields[0]; kind.Type != "enum" || strings.Join(kind.Enum, ",") != "a,b" || kind.Depth != 1 {
		t.Errorf("kind %+v", kind)
	}
	if note.Type != "string | null" || note.Required || note.Notes[0] != "format uri" {
		t.Errorf("note %+v", note)
	}
	if schemaView(nil) != nil {
		t.Error("empty schema has a view")
	}
}

func TestPromptParams(t *testing.T) {
	html, err := prose("Read {{pull-request}}.", "gather")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(html), `<a class="param" href="#in-gather-pull-request">{{pull-request}}</a>`) {
		t.Errorf("got %s", html)
	}
}
