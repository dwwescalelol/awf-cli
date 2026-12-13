package run

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/dwwescalelol/awf-cli/internal/awf"
	"github.com/dwwescalelol/awf-cli/internal/harness"
	"github.com/dwwescalelol/awf-cli/internal/load"
	"github.com/dwwescalelol/awf-cli/internal/manifest"
	"github.com/dwwescalelol/awf-cli/internal/store"
)

// step is one scripted attempt: the result it reports, the tool calls it
// reports first, or the error it fails with.
type step struct {
	outcome string
	data    any
	calls   []harness.ToolCall
	err     error
}

func ok(outcome string, data any) step { return step{outcome: outcome, data: data} }

// stub is a harness that serves the stub provider. Its agents run scripted
// attempts, in order, and it records every request it receives.
type stub struct {
	mu       sync.Mutex
	steps    []step
	requests []harness.Request
	// check, when set, is what Check returns for every server.
	check error
	// next, when set, builds each attempt's step instead of steps.
	next func(harness.Request) step
	// block makes each attempt wait for its context to end.
	block bool
	// all makes the stub serve every provider.
	all bool
}

func (s *stub) Resolve(model, _ string) (harness.Agent, error) {
	if !s.all && !strings.HasPrefix(model, "stub/") {
		return nil, fmt.Errorf("%s: %w", model, harness.ErrNoProvider)
	}
	return s, nil
}

func (s *stub) Check(*harness.Server) error { return s.check }

func (s *stub) Attempt(ctx context.Context, req harness.Request) (harness.Result, error) {
	s.mu.Lock()
	s.requests = append(s.requests, req)
	n := len(s.requests)
	var st step
	switch {
	case s.next != nil:
		st = s.next(req)
	case len(s.steps) == 0:
		st = step{err: errors.New("script ran out")}
	default:
		st = s.steps[0]
		s.steps = s.steps[1:]
	}
	s.mu.Unlock()
	if s.block {
		<-ctx.Done()
		return harness.Result{}, ctx.Err()
	}
	for _, c := range st.calls {
		req.Report(c)
	}
	res := harness.Result{Session: fmt.Sprintf("s%d", n), Outcome: st.outcome, Data: st.data, Usage: harness.Usage{Turns: 1}}
	return res, st.err
}

func start(r *Runner, w Workflow, input any) (Result, error) {
	return r.Run(context.Background(), w, input)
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
		if e.Call != nil {
			s += " " + e.Call.Tool + " " + e.Call.Status
		}
		out = append(out, s)
	}
	return out
}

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
	h := &stub{steps: []step{
		ok("fail", map[string]any{"pr": "#1"}),
		ok("", map[string]any{"pr": "#1"}),
		ok("pass", map[string]any{"summary": "fine"}),
		ok("", nil),
	}}
	rec := &recorder{}
	r := &Runner{Harnesses: []harness.Harness{h}, Events: rec}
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
	if got := h.requests[0].Prompt; !strings.HasPrefix(got, "Review #1.") {
		t.Fatalf("prompt = %q", got)
	}
	if o := h.requests[0].Outcomes; len(o) != 2 || o[0].Name != "pass" || o[1].Name != "fail" {
		t.Fatalf("outcomes = %+v", o)
	}
}

func TestResumeGivesTheTasksLastSession(t *testing.T) {
	h := &stub{steps: []step{
		ok("fail", map[string]any{"pr": "#1"}),
		ok("", map[string]any{"pr": "#1"}),
		ok("pass", map[string]any{"summary": "fine"}),
		ok("", nil),
	}}
	r := &Runner{Harnesses: []harness.Harness{h}}
	if _, err := start(r, compile(t, review), map[string]any{"pr": "#1"}); err != nil {
		t.Fatal(err)
	}
	// The edge fix -> check resumes check's first session.
	var sessions []string
	for _, req := range h.requests {
		sessions = append(sessions, req.Session)
	}
	if want := []string{"", "", "s1", ""}; !slices.Equal(sessions, want) {
		t.Fatalf("sessions = %q, want %q", sessions, want)
	}
}

func TestMismatchFailsTheAttemptAndCountsRetries(t *testing.T) {
	h := &stub{steps: []step{
		ok("fail", map[string]any{"pr": "#1"}),
		ok("", map[string]any{"wrong": true}),
		ok("", map[string]any{"wrong": true}),
	}}
	doc := strings.Replace(review, "      task: fix\n", "      task: fix\n      retries: 1\n", 1)
	rec := &recorder{}
	r := &Runner{Harnesses: []harness.Harness{h}, Events: rec}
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
	h := &stub{steps: []step{{err: harness.ErrMaxTurns}}}
	r := &Runner{Harnesses: []harness.Harness{h}}
	res, err := start(r, compile(t, review), map[string]any{"pr": "#1"})
	if !errors.Is(err, harness.ErrMaxTurns) || res.State != Failed || res.Task != "check" || len(h.requests) != 1 {
		t.Fatalf("result = %+v, err = %v", res, err)
	}
}

func TestUndeclaredOutcomeFailsTheAttempt(t *testing.T) {
	h := &stub{steps: []step{ok("maybe", map[string]any{})}}
	r := &Runner{Harnesses: []harness.Harness{h}}
	_, err := start(r, compile(t, review), map[string]any{"pr": "#1"})
	if !errors.Is(err, ErrOutcome) {
		t.Fatalf("err = %v, want %v", err, ErrOutcome)
	}
}

func TestRunnerEnforcesTimeout(t *testing.T) {
	doc := strings.Replace(review, "    body: Review {{pr}}.\n", "    timeout: 10\n    body: Review {{pr}}.\n", 1)
	h := &stub{block: true}
	r := &Runner{Harnesses: []harness.Harness{h}}
	_, err := start(r, compile(t, doc), map[string]any{"pr": "#1"})
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("err = %v, want %v", err, ErrTimeout)
	}
}

func TestSummary(t *testing.T) {
	h := &stub{steps: []step{
		ok("fail", map[string]any{"pr": "#1"}),
		ok("", "wrong"),
		ok("", map[string]any{"pr": "#1"}),
		ok("pass", map[string]any{"summary": "fine"}),
		ok("", nil),
	}}
	r := &Runner{Harnesses: []harness.Harness{h}}
	res, err := start(r, compile(t, review), map[string]any{"pr": "#1"})
	if err != nil {
		t.Fatal(err)
	}
	s := res.Summary
	if s.Workflow != "review" || s.Version != "1.0.0" || s.SHA != "sha256-test" || s.Run != res.Run || s.State != Completed {
		t.Fatalf("identity = %+v", s)
	}
	var path []string
	for _, v := range s.Path {
		path = append(path, fmt.Sprintf("%s/%d/%s", v.Task, v.Attempts, v.Outcome))
	}
	if want := []string{"check/1/fail", "fix/2/", "check/1/pass", "done/1/"}; !slices.Equal(path, want) {
		t.Fatalf("path = %q, want %q", path, want)
	}
	if c := s.Tasks["check"]; c.Visits != 2 || c.Attempts != 2 || c.Model != "stub/m" || c.Turns != 2 {
		t.Fatalf("check = %+v", c)
	}
	if f := s.Tasks["fix"]; f.Visits != 1 || f.Attempts != 2 {
		t.Fatalf("fix = %+v", f)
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

func TestHarnessGetsTheGrantedTools(t *testing.T) {
	doc := strings.Replace(withTools, "uses: [git/diff]", "uses: [git/diff, docs]", 1)
	doc += `  docs:
    type: http
    url: https://docs.example/mcp
    headers:
      Authorization: Bearer ${AWF_TEST_DOCS_TOKEN}
    deny: [delete]
`
	t.Setenv("AWF_TEST_DOCS_TOKEN", "secret")
	h := &stub{steps: []step{ok("", nil)}}
	r := &Runner{Harnesses: []harness.Harness{h}}
	if _, err := start(r, compile(t, doc), nil); err != nil {
		t.Fatal(err)
	}
	servers := h.requests[0].Servers
	if len(servers) != 2 {
		t.Fatalf("servers = %+v", servers)
	}
	git, docs := servers[0], servers[1]
	if git.Name != "git" || !slices.Equal(git.Command, []string{"git-mcp"}) || git.Grant.All || !slices.Equal(git.Grant.Names, []string{"diff"}) {
		t.Fatalf("git = %+v", git)
	}
	if docs.Name != "docs" || docs.Headers.Get("Authorization") != "Bearer secret" || !docs.Grant.All || !docs.Grant.Permits("search") || docs.Grant.Permits("delete") {
		t.Fatalf("docs = %+v", docs)
	}
	system := h.requests[0].System
	for _, want := range []string{"Awf-Workflow: tooled@1.0.0", "Awf-Task: work", "### commit"} {
		if !strings.Contains(system, want) {
			t.Fatalf("system prompt lacks %q:\n%s", want, system)
		}
	}
}

func TestToolCallsBecomeEvents(t *testing.T) {
	h := &stub{steps: []step{{calls: []harness.ToolCall{
		{Tool: "git/diff", Status: harness.Returned, Content: "+1"},
		{Tool: "git__push", Status: harness.Refused},
	}}}}
	rec := &recorder{}
	r := &Runner{Harnesses: []harness.Harness{h}, Events: rec}
	if _, err := start(r, compile(t, withTools), nil); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"run running",
		"attempt.start work",
		"tool.call work git/diff returned",
		"tool.call work git__push refused",
		"attempt.success work",
		"run work completed",
	}
	if got := rec.kinds(); !slices.Equal(got, want) {
		t.Fatalf("events:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if e := rec.events[2]; e.Attempt != 1 || e.Call.Content != "+1" {
		t.Fatalf("tool event = %+v", e)
	}
}

func TestRecorderIsOneMoreServer(t *testing.T) {
	h := &stub{steps: []step{ok("", nil)}}
	r := &Runner{Harnesses: []harness.Harness{h}, Recorder: []string{"awf", "record-server"}}
	if _, err := start(r, compile(t, withTools), nil); err != nil {
		t.Fatal(err)
	}
	servers := h.requests[0].Servers
	rs := servers[len(servers)-1]
	if rs.Name != recordServer || rs.Command[0] != "awf" || !rs.Grant.Permits(recordTool) || !rs.Grant.Permits(confirmTool) {
		t.Fatalf("record server = %+v", rs)
	}
	if !slices.Contains(rs.Command, "--artifact") || !strings.Contains(h.requests[0].System, recordTool) {
		t.Fatalf("record server = %+v", rs)
	}
}

func TestPreflight(t *testing.T) {
	doc := strings.Replace(withTools, "model: stub/m", "model: [nowhere/m]", 1)
	doc = strings.Replace(doc, "command: git-mcp", "command: git-mcp\n    args: [\"${AWF_TEST_UNSET_TOKEN}\"]", 1)
	r := &Runner{Harnesses: []harness.Harness{&stub{}}}
	_, err := start(r, compile(t, doc), nil)
	if !errors.Is(err, ErrPreflight) || !errors.Is(err, harness.ErrNoProvider) || !errors.Is(err, ErrNoVariable) {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), "AWF_TEST_UNSET_TOKEN") {
		t.Fatalf("err does not name the variable: %v", err)
	}
}

func TestPreflightAsksTheHarnessAboutServers(t *testing.T) {
	h := &stub{check: harness.ErrOAuth}
	r := &Runner{Harnesses: []harness.Harness{h}}
	_, err := start(r, compile(t, withTools), nil)
	if !errors.Is(err, ErrPreflight) || !errors.Is(err, harness.ErrOAuth) || !strings.Contains(err.Error(), "tasks/work: mcp/git") {
		t.Fatalf("err = %v", err)
	}
	if len(h.requests) != 0 {
		t.Fatalf("ran %d attempts", len(h.requests))
	}
}

func TestPreflightChecksInput(t *testing.T) {
	r := &Runner{Harnesses: []harness.Harness{&stub{}}}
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
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range placeholder.FindAllStringSubmatch(string(data), -1) {
				t.Setenv(m[1], "x")
			}
			f, err := load.ReadWorkflow(path, s, nil)
			if err != nil {
				t.Fatal(err)
			}
			w := f.Compiled
			p := &shortest{w: w, dist: distances(w)}
			h := &stub{next: p.step, all: true}
			// The stub never fails on purpose, so the first failed attempt
			// ends the run.
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			rec := &recorder{onTask: p.enter, onFailure: cancel}
			r := &Runner{Harnesses: []harness.Harness{h}, DefaultModel: "stub/m", Events: rec}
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

// shortest reports the outcome of the current task that leads closest to a
// terminal task.
type shortest struct {
	w    *awf.Workflow
	dist map[*awf.State]int
	task string
}

func (p *shortest) enter(task string) { p.task = task }

func (p *shortest) step(harness.Request) step {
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
	return ok(outcome, sample(schema))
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

func TestGrantsJoinUses(t *testing.T) {
	doc := strings.Replace(withTools, "uses: [git/diff]", "uses: [git/diff, git]", 1)
	h := &stub{steps: []step{ok("", nil)}}
	r := &Runner{Harnesses: []harness.Harness{h}}
	if _, err := start(r, compile(t, doc), nil); err != nil {
		t.Fatal(err)
	}
	g := h.requests[0].Servers[0].Grant
	if len(h.requests[0].Servers) != 1 || !g.Permits("diff") || !g.Permits("log") || g.Permits("push") {
		t.Fatalf("grant = %+v", g)
	}
}

// failing is a harness that serves the stub provider but cannot run it.
type failing struct{}

func (failing) Resolve(model, _ string) (harness.Agent, error) {
	return nil, fmt.Errorf("%s: no credentials", model)
}

func TestResolveTriesEveryHarness(t *testing.T) {
	h := &stub{steps: []step{ok("", nil)}}
	r := &Runner{Harnesses: []harness.Harness{failing{}, h}}
	if _, err := start(r, compile(t, withTools), nil); err != nil {
		t.Fatal(err)
	}
}
