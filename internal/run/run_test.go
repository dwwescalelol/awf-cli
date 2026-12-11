package run

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/dwwescalelol/awf-cli/internal/awf"
	"github.com/dwwescalelol/awf-cli/internal/load"
	"github.com/dwwescalelol/awf-cli/internal/manifest"
	"github.com/dwwescalelol/awf-cli/internal/store"
	"github.com/firebase/genkit/go/ai"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// step is one scripted model response: a call to a tool, or text when tool is
// empty.
type step struct {
	tool string
	args map[string]any
	text string
}

// outcome is a step that reports an outcome, or the result of a task without
// outcomes when name is empty.
func outcome(name string, data map[string]any) step {
	return step{tool: "=" + name, args: data}
}

// script is a stub model that answers with scripted steps, in order, and
// records every request it receives.
type script struct {
	mu       sync.Mutex
	steps    []step
	requests []*ai.ModelRequest
	// stop ends the run when the script runs out, so a run with unlimited
	// retries cannot loop on a stub with nothing left to say.
	stop context.CancelFunc
}

func (s *script) Resolve(model, _ string) (Model, error) {
	if !strings.HasPrefix(model, "stub/") {
		return nil, ErrNoProvider
	}
	return s, nil
}

func (s *script) Generate(_ context.Context, req *ai.ModelRequest) (*ai.ModelResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, req)
	if len(s.steps) == 0 {
		if s.stop != nil {
			s.stop()
		}
		return nil, errors.New("script ran out")
	}
	st := s.steps[0]
	s.steps = s.steps[1:]
	if st.tool == "" {
		return &ai.ModelResponse{Message: ai.NewModelTextMessage(st.text)}, nil
	}
	name := st.tool
	if want, ok := strings.CutPrefix(st.tool, "="); ok {
		name = resultTool(req.Tools, want)
	}
	part := ai.NewToolRequestPart(&ai.ToolRequest{Name: name, Ref: "1", Input: st.args})
	return &ai.ModelResponse{Message: ai.NewModelMessage(part), Usage: &ai.GenerationUsage{InputTokens: 10, OutputTokens: 2}}, nil
}

// resultTool finds the result tool of an outcome, or the single result tool
// when outcome is empty.
func resultTool(defs []*ai.ToolDefinition, outcome string) string {
	for _, d := range defs {
		if !strings.HasPrefix(d.Name, resultPrefix) {
			continue
		}
		if outcome == "" || strings.HasSuffix(d.Name, "_"+outcome) {
			return d.Name
		}
	}
	return "missing-result-tool-" + outcome
}

// start runs w on r. A scripted model ends the run when it runs out.
func start(r *Runner, w Workflow, input any) (Result, error) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if s, ok := r.Models.(*script); ok {
		s.stop = cancel
	}
	return r.Run(ctx, w, input)
}

type recorder struct {
	mu     sync.Mutex
	events []Event
	onTask func(string)
	// onFailure, when set, is called on every failed attempt.
	onFailure func()
}

func (r *recorder) Emit(e Event) {
	r.mu.Lock()
	r.events = append(r.events, e)
	r.mu.Unlock()
	if e.Kind == KindAttemptStart && r.onTask != nil {
		r.onTask(e.Task)
	}
	if e.Kind == KindAttemptFailure && r.onFailure != nil {
		r.onFailure()
	}
}

func firstFailure(r *recorder) string {
	for _, e := range r.events {
		if e.Kind == KindAttemptFailure {
			return e.Cause
		}
	}
	return ""
}

func (r *recorder) kinds() []string {
	var out []string
	for _, e := range r.events {
		s := e.Kind
		if e.Task != "" {
			s += " " + e.Task
		}
		if e.State != "" {
			s += " " + string(e.State)
		}
		if e.Outcome != "" {
			s += " " + e.Outcome
		}
		out = append(out, s)
	}
	return out
}

// tools is a stub MCP server that offers fixed tools and records calls.
type tools struct {
	offered map[string][]string
	calls   []string
}

func (t *tools) List(_ context.Context, server string) ([]*mcp.Tool, error) {
	var out []*mcp.Tool
	for _, name := range t.offered[server] {
		out = append(out, &mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}})
	}
	return out, nil
}

func (t *tools) Call(_ context.Context, server, tool string, _ any) (*mcp.CallToolResult, error) {
	t.calls = append(t.calls, server+"/"+tool)
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
}

func (t *tools) Close() error { return nil }

func compile(t *testing.T, doc string) Workflow {
	t.Helper()
	f, err := load.ParseWorkflow("wf.yaml", []byte(doc), nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return Workflow{Workflow: f.Compiled, SHA: "sha256-test"}
}

const review = `openawf: 0.1.0
name: review
version: 1.0.0
model: stub/m
start: check
orchestration:
  check:
    pass: done
    fail:
      task: fix
  fix:
    task: check
    retries: 1
    session: resume
  done: null
tasks:
  check:
    input:
      type: object
      properties:
        pr: { type: string }
    body: Review {{pr}}.
    output:
      outcomes:
        pass:
          type: object
          required: [summary]
          properties:
            summary: { type: string }
        fail:
          type: object
          required: [pr]
          properties:
            pr: { type: string }
  fix:
    input:
      type: object
      properties:
        pr: { type: string }
    body: Fix {{pr}}.
    output:
      type: object
      required: [pr]
      properties:
        pr: { type: string }
  done:
    body: Done.
`

func TestRunFollowsBranches(t *testing.T) {
	s := &script{steps: []step{
		outcome("fail", map[string]any{"pr": "#1"}),
		outcome("", map[string]any{"pr": "#1"}),
		outcome("pass", map[string]any{"summary": "fine"}),
		outcome("", nil),
	}}
	rec := &recorder{}
	r := &Runner{Models: s, Tools: &tools{}, Events: rec}
	res, err := start(r, compile(t, review), map[string]any{"pr": "#1"})
	if err != nil {
		t.Fatal(err)
	}
	if res.State != Completed || res.Task != "done" {
		t.Fatalf("result = %+v", res)
	}
	want := []string{
		"run running",
		"attempt.start check", "attempt.success check fail",
		"attempt.start fix", "attempt.success fix",
		"attempt.start check", "attempt.success check pass",
		"attempt.start done", "attempt.success done",
		"run done completed",
	}
	if got := rec.kinds(); !slices.Equal(got, want) {
		t.Fatalf("events:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if got := s.requests[0].Messages[1].Text(); !strings.HasPrefix(got, "Review #1.") {
		t.Fatalf("prompt = %q", got)
	}
}

func TestResumeContinuesTheTasksSession(t *testing.T) {
	s := &script{steps: []step{
		outcome("fail", map[string]any{"pr": "#1"}),
		outcome("", map[string]any{"pr": "#1"}),
		outcome("pass", map[string]any{"summary": "fine"}),
		outcome("", nil),
	}}
	r := &Runner{Models: s, Tools: &tools{}}
	if _, err := start(r, compile(t, review), map[string]any{"pr": "#1"}); err != nil {
		t.Fatal(err)
	}
	// The edge fix -> check resumes check's first session: system, its first
	// prompt, its result call, the tool response, then the new prompt.
	second := s.requests[2]
	if n := len(second.Messages); n != 5 {
		t.Fatalf("resumed request has %d messages, want 5", n)
	}
	if !strings.HasPrefix(second.Messages[4].Text(), "Review #1.") {
		t.Fatalf("last message = %q", second.Messages[4].Text())
	}
}

func TestMismatchFailsTheAttemptAndCountsRetries(t *testing.T) {
	s := &script{steps: []step{
		outcome("fail", map[string]any{"pr": "#1"}),
		outcome("", map[string]any{"wrong": true}),
		outcome("", map[string]any{"wrong": true}),
	}}
	doc := strings.Replace(review, "      task: fix\n", "      task: fix\n      retries: 1\n", 1)
	rec := &recorder{}
	r := &Runner{Models: s, Tools: &tools{}, Events: rec}
	res, err := start(r, compile(t, doc), map[string]any{"pr": "#1"})
	if !errors.Is(err, ErrMismatch) {
		t.Fatalf("err = %v, want %v", err, ErrMismatch)
	}
	if res.State != Failed || res.Task != "fix" {
		t.Fatalf("result = %+v", res)
	}
	failures := 0
	for _, e := range rec.events {
		if e.Kind == KindAttemptFailure {
			failures++
		}
	}
	// The edge check -> fix allows one retry: two attempts at fix.
	if failures != 2 {
		t.Fatalf("failures = %d, want 2", failures)
	}
}

func TestStartTaskGetsOneAttempt(t *testing.T) {
	s := &script{steps: []step{outcome("nope", nil)}}
	r := &Runner{Models: s, Tools: &tools{}}
	res, err := start(r, compile(t, review), map[string]any{"pr": "#1"})
	if err == nil || res.State != Failed || res.Task != "check" {
		t.Fatalf("result = %+v, err = %v", res, err)
	}
}

func TestMaxTurns(t *testing.T) {
	doc := strings.Replace(review, "  done:\n    body: Done.\n", "  done:\n    max-turns: 1\n    body: Done.\n", 1)
	s := &script{steps: []step{
		outcome("pass", map[string]any{"summary": "fine"}),
		{text: "I am done."},
	}}
	rec := &recorder{}
	r := &Runner{Models: s, Tools: &tools{}, Events: rec}
	start(r, compile(t, doc), map[string]any{"pr": "#1"})
	if got := firstFailure(rec); got != ErrMaxTurns.Error() {
		t.Fatalf("first failure = %q, want %q", got, ErrMaxTurns)
	}
}

func TestNoResultAfterNudges(t *testing.T) {
	s := &script{steps: []step{
		outcome("pass", map[string]any{"summary": "fine"}),
		{text: "a"}, {text: "b"}, {text: "c"},
	}}
	rec := &recorder{}
	r := &Runner{Models: s, Tools: &tools{}, Events: rec}
	start(r, compile(t, review), map[string]any{"pr": "#1"})
	if got := firstFailure(rec); got != ErrNoResult.Error() {
		t.Fatalf("first failure = %q, want %q", got, ErrNoResult)
	}
}

const withTools = `openawf: 0.1.0
name: tooled
version: 1.0.0
model: stub/m
start: work
orchestration:
  work: null
tasks:
  work:
    uses: [git/diff]
    body: Work.
    artifacts:
      commit: Add the tag as trailers of the commit message.
mcp:
  git:
    type: stdio
    command: git-mcp
    deny: [push]
`

func TestToolsAreGrantedByUses(t *testing.T) {
	s := &script{steps: []step{
		{tool: "git__diff", args: map[string]any{}},
		{tool: "git__push", args: map[string]any{}},
		{tool: "git__log", args: map[string]any{}},
		outcome("", nil),
	}}
	tl := &tools{offered: map[string][]string{"git": {"diff", "log", "push"}}}
	r := &Runner{Models: s, Tools: tl}
	if _, err := start(r, compile(t, withTools), nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(tl.calls, []string{"git/diff"}) {
		t.Fatalf("calls = %v", tl.calls)
	}
	var names []string
	for _, d := range s.requests[0].Tools {
		names = append(names, d.Name)
	}
	if !slices.Equal(names, []string{resultPrefix, "git__diff"}) {
		t.Fatalf("tools = %v", names)
	}
	refused := s.requests[2].Messages[len(s.requests[2].Messages)-1].Content[0].ToolResponse.Output
	if refused != "error: "+ErrNotGranted.Error() {
		t.Fatalf("refused call returned %v", refused)
	}
	system := s.requests[0].Messages[0].Text()
	for _, want := range []string{"Awf-Workflow: tooled@1.0.0", "Awf-Task: work", "### commit"} {
		if !strings.Contains(system, want) {
			t.Fatalf("system prompt lacks %q:\n%s", want, system)
		}
	}
}

func TestPreflight(t *testing.T) {
	doc := strings.Replace(withTools, "model: stub/m", "model: [nowhere/m]", 1)
	doc = strings.Replace(doc, "command: git-mcp", "command: git-mcp\n    args: [\"${AWF_TEST_UNSET_TOKEN}\"]", 1)
	r := &Runner{Models: &script{}}
	_, err := start(r, compile(t, doc), nil)
	if !errors.Is(err, ErrPreflight) || !errors.Is(err, ErrNoProvider) || !errors.Is(err, ErrNoVariable) {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), "AWF_TEST_UNSET_TOKEN") {
		t.Fatalf("err does not name the variable: %v", err)
	}
}

func TestPreflightChecksInput(t *testing.T) {
	r := &Runner{Models: &script{}, Tools: &tools{}}
	_, err := start(r, compile(t, review), map[string]any{"pr": 1})
	if !errors.Is(err, ErrInput) {
		t.Fatalf("err = %v, want %v", err, ErrInput)
	}
}

func TestSubstitute(t *testing.T) {
	in := map[string]any{"a": "x", "n": 2, "o": map[string]any{"k": "v"}}
	got := Substitute(`{{a}} {{ n }} {{o}} {{missing}} \{{a}}`, in)
	if want := `x 2 {"k":"v"}  {{a}}`; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// TestExamples runs every example workflow end to end on a stub model that
// reports, for each task, the outcome on the shortest path to a terminal
// task, with data built from the outcome's schema.
func TestExamples(t *testing.T) {
	examples := filepath.Join("..", "schema", "0.1.0", "examples")
	dir := filepath.Join(examples, "workflows")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	s := installTasks(t, filepath.Join(examples, "tasks"))
	for _, e := range entries {
		if e.Name() == "broken.yaml" {
			continue
		}
		t.Run(e.Name(), func(t *testing.T) {
			path := filepath.Join(dir, e.Name())
			f, err := load.ReadWorkflow(path, s, nil)
			if err != nil {
				t.Fatal(err)
			}
			w := f.Compiled
			stub := &pathModel{w: w, dist: distances(w)}
			// The stub never fails on purpose, so the first failed attempt
			// ends the run.
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			rec := &recorder{onTask: stub.enter, onFailure: cancel}
			r := &Runner{Models: anyModel{stub}, DefaultModel: "stub/m", Tools: &tools{}, Events: rec}
			res, err := r.Run(ctx, Workflow{Workflow: w}, sample(w.Start.Task.Input))
			if err != nil {
				t.Fatalf("%v\nevents:\n%s", err, strings.Join(rec.kinds(), "\n"))
			}
			if res.State != Completed {
				t.Fatalf("state = %s", res.State)
			}
		})
	}
}

// installTasks installs every example task document in a new store, at its
// version, so workflows can resolve references to it by id.
func installTasks(t *testing.T, dir string) *store.Store {
	t.Helper()
	s := store.New(t.TempDir())
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		doc, err := manifest.UnmarshalTask(data)
		if err != nil {
			t.Fatal(err)
		}
		id, err := store.NewID(strings.TrimSuffix(e.Name(), ".md"))
		if err != nil {
			t.Fatal(err)
		}
		path := s.Path(store.Task, id, doc.Version)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

type anyModel struct{ m Model }

func (a anyModel) Resolve(string, string) (Model, error) { return a.m, nil }

// pathModel reports the outcome of the current task that leads closest to a
// terminal task.
type pathModel struct {
	w    *awf.Workflow
	dist map[*awf.State]int
	task string
}

func (p *pathModel) enter(task string) { p.task = task }

func (p *pathModel) Generate(_ context.Context, req *ai.ModelRequest) (*ai.ModelResponse, error) {
	var st *awf.State
	for _, s := range p.w.States {
		if s.Task.Name == p.task {
			st = s
		}
	}
	outcome, schema := "", st.Task.Output
	best := -1
	for _, e := range st.Out {
		if e.On != nil && (best < 0 || p.dist[e.To] < best) {
			best, outcome, schema = p.dist[e.To], e.On.Name, e.On.Schema
		}
	}
	part := ai.NewToolRequestPart(&ai.ToolRequest{Name: resultTool(req.Tools, outcome), Ref: "1", Input: sample(schema)})
	return &ai.ModelResponse{Message: ai.NewModelMessage(part)}, nil
}

// distances maps each state to the fewest transitions to a terminal state.
func distances(w *awf.Workflow) map[*awf.State]int {
	dist := map[*awf.State]int{}
	for _, s := range w.States {
		if s.IsTerminal() {
			dist[s] = 0
		}
	}
	for changed := true; changed; {
		changed = false
		for _, s := range w.States {
			for _, e := range s.Out {
				if d, ok := dist[e.To]; ok {
					if cur, seen := dist[s]; !seen || d+1 < cur {
						dist[s], changed = d+1, true
					}
				}
			}
		}
	}
	return dist
}

// sample builds a value that satisfies simple schemas: objects with typed
// required properties, enums and consts.
func sample(schema map[string]any) any {
	if schema == nil {
		return map[string]any{}
	}
	if c, ok := schema["const"]; ok {
		return c
	}
	if e, ok := schema["enum"].([]any); ok && len(e) > 0 {
		return e[0]
	}
	switch schema["type"] {
	case "string":
		return "x"
	case "integer", "number":
		return 1
	case "boolean":
		return true
	case "array":
		return []any{}
	}
	out := map[string]any{}
	props, _ := schema["properties"].(map[string]any)
	required, _ := schema["required"].([]any)
	for _, r := range required {
		name := r.(string)
		p, _ := props[name].(map[string]any)
		out[name] = sample(p)
	}
	return out
}
