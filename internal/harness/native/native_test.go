package native

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dwwescalelol/awf-cli/internal/harness"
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
}

func (s *script) Resolve(model, _ string) (Model, error) {
	if !strings.HasPrefix(model, "stub/") {
		return nil, harness.ErrNoProvider
	}
	return s, nil
}

func (s *script) Generate(_ context.Context, req *ai.ModelRequest) (*ai.ModelResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, req)
	if len(s.steps) == 0 {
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

// server is a stub MCP server that offers fixed tools and records calls.
type server struct {
	offered []string
	calls   []string
	// connects and closed count the harness's connects and closes.
	connects int
	closed   int
	// slow makes every call wait for its context to end.
	slow bool
}

func (s *server) List(context.Context) ([]*mcp.Tool, error) {
	var out []*mcp.Tool
	for _, name := range s.offered {
		out = append(out, &mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}})
	}
	return out, nil
}

func (s *server) Call(ctx context.Context, tool string, _ any) (*mcp.CallToolResult, error) {
	s.calls = append(s.calls, tool)
	if s.slow {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
}

func (s *server) Close() error { s.closed++; return nil }

// harnessOn returns a Native on the script whose servers are the stubs.
func harnessOn(s *script, servers map[string]*server) *Native {
	return &Native{Models: s, Connect: func(_ context.Context, hs *harness.Server) (Session, error) {
		servers[hs.Name].connects++
		return servers[hs.Name], nil
	}}
}

func attempt(t *testing.T, n *Native, req harness.Request) (harness.Result, error) {
	t.Helper()
	a, err := n.Resolve("stub/m", "")
	if err != nil {
		t.Fatal(err)
	}
	return a.Attempt(context.Background(), req)
}

var outcomes = []harness.Outcome{
	{Name: "pass", Schema: map[string]any{"type": "object"}},
	{Name: "fail", Schema: map[string]any{"type": "object"}},
}

func TestResultToolReportsTheOutcome(t *testing.T) {
	s := &script{steps: []step{outcome("fail", map[string]any{"pr": "#1"})}}
	res, err := attempt(t, harnessOn(s, nil), harness.Request{System: "Be brief.", Prompt: "Review.", Outcomes: outcomes})
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != "fail" || res.Data.(map[string]any)["pr"] != "#1" || res.Session == "" || res.Usage.Turns != 1 {
		t.Fatalf("result = %+v", res)
	}
	system := s.requests[0].Messages[0].Text()
	if !strings.HasPrefix(system, "Be brief.") || !strings.Contains(system, resultPrefix) {
		t.Fatalf("system = %q", system)
	}
}

func TestToolsAreThoseGranted(t *testing.T) {
	s := &script{steps: []step{
		{tool: "git__diff", args: map[string]any{}},
		{tool: "git__push", args: map[string]any{}},
		{tool: "git__log", args: map[string]any{}},
		outcome("", nil),
	}}
	git := &server{offered: []string{"diff", "log", "push"}}
	var calls []harness.ToolCall
	req := harness.Request{
		Prompt:  "Work.",
		Servers: []*harness.Server{{Name: "git", Grant: harness.Grant{All: true, Deny: []string{"push", "log"}}}},
		Report:  func(c harness.ToolCall) { calls = append(calls, c) },
	}
	if _, err := attempt(t, harnessOn(s, map[string]*server{"git": git}), req); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(git.calls, []string{"diff"}) {
		t.Fatalf("calls = %v", git.calls)
	}
	var names []string
	for _, d := range s.requests[0].Tools {
		names = append(names, d.Name)
	}
	if !slices.Equal(names, []string{resultPrefix, "git__diff"}) {
		t.Fatalf("tools = %v", names)
	}
	refused := s.requests[2].Messages[len(s.requests[2].Messages)-1].Content[0].ToolResponse.Output
	if refused != "error: "+harness.ErrNotGranted.Error() {
		t.Fatalf("refused call returned %v", refused)
	}
	want := []harness.ToolCall{
		{Tool: "git/diff", Args: map[string]any{}, Status: harness.Returned, Content: "ok"},
		{Tool: "git__push", Args: map[string]any{}, Status: harness.Refused, Content: harness.ErrNotGranted.Error()},
		{Tool: "git__log", Args: map[string]any{}, Status: harness.Refused, Content: harness.ErrNotGranted.Error()},
	}
	if len(calls) != len(want) {
		t.Fatalf("reports = %+v", calls)
	}
	for i := range want {
		if calls[i].Tool != want[i].Tool || calls[i].Status != want[i].Status || calls[i].Content != want[i].Content {
			t.Fatalf("report %d = %+v, want %+v", i, calls[i], want[i])
		}
	}
}

func TestServerTimeoutFailsTheCallOnly(t *testing.T) {
	s := &script{steps: []step{{tool: "git__diff", args: map[string]any{}}, outcome("", nil)}}
	git := &server{offered: []string{"diff"}, slow: true}
	var calls []harness.ToolCall
	req := harness.Request{
		Prompt:  "Work.",
		Servers: []*harness.Server{{Name: "git", Timeout: time.Millisecond, Grant: harness.Grant{Names: []string{"diff"}}}},
		Report:  func(c harness.ToolCall) { calls = append(calls, c) },
	}
	if _, err := attempt(t, harnessOn(s, map[string]*server{"git": git}), req); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || calls[0].Status != harness.Failed || calls[0].Content != errToolTimeout.Error() {
		t.Fatalf("reports = %+v", calls)
	}
}

func TestMaxTurns(t *testing.T) {
	s := &script{steps: []step{{text: "I am done."}}}
	_, err := attempt(t, harnessOn(s, nil), harness.Request{Prompt: "Done.", MaxTurns: 1})
	if !errors.Is(err, harness.ErrMaxTurns) {
		t.Fatalf("err = %v, want %v", err, harness.ErrMaxTurns)
	}
}

func TestNoResultAfterNudges(t *testing.T) {
	s := &script{steps: []step{{text: "a"}, {text: "b"}, {text: "c"}}}
	_, err := attempt(t, harnessOn(s, nil), harness.Request{Prompt: "Done."})
	if !errors.Is(err, harness.ErrNoResult) {
		t.Fatalf("err = %v, want %v", err, harness.ErrNoResult)
	}
}

func TestResumeContinuesTheSession(t *testing.T) {
	s := &script{steps: []step{outcome("fail", nil), outcome("pass", nil)}}
	n := harnessOn(s, nil)
	first, err := attempt(t, n, harness.Request{Prompt: "Review #1.", Outcomes: outcomes})
	if err != nil {
		t.Fatal(err)
	}
	second, err := attempt(t, n, harness.Request{Prompt: "Review #2.", Outcomes: outcomes, Session: first.Session})
	if err != nil {
		t.Fatal(err)
	}
	if second.Session != first.Session {
		t.Fatalf("sessions = %q, %q", first.Session, second.Session)
	}
	// system, the first prompt, its result call, the tool response, then the
	// new prompt.
	msgs := s.requests[1].Messages
	if len(msgs) != 5 || msgs[1].Text() != "Review #1." || msgs[4].Text() != "Review #2." {
		t.Fatalf("resumed request has %d messages", len(msgs))
	}
}

func TestCheckRefusesOAuth(t *testing.T) {
	a, err := harnessOn(&script{}, nil).Resolve("stub/m", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Check(&harness.Server{Name: "linear", OAuth: &harness.OAuth{}}); !errors.Is(err, harness.ErrOAuth) {
		t.Fatalf("err = %v", err)
	}
	if err := a.Check(&harness.Server{Name: "git"}); err != nil {
		t.Fatalf("err = %v", err)
	}
}

func TestConnectionsLastUntilClose(t *testing.T) {
	s := &script{steps: []step{
		{tool: "git__diff", args: map[string]any{}}, outcome("", nil),
		{tool: "git__diff", args: map[string]any{}}, outcome("", nil),
	}}
	git := &server{offered: []string{"diff"}}
	n := harnessOn(s, map[string]*server{"git": git})
	req := harness.Request{Prompt: "Work.", Servers: []*harness.Server{{Name: "git", Grant: harness.Grant{All: true}}}}
	for range 2 {
		if _, err := attempt(t, n, req); err != nil {
			t.Fatal(err)
		}
	}
	if git.connects != 1 || git.closed != 0 || len(git.calls) != 2 {
		t.Fatalf("connects = %d, closed = %d, calls = %v", git.connects, git.closed, git.calls)
	}
	if err := n.Close(); err != nil || git.closed != 1 {
		t.Fatalf("close: err = %v, closed = %d", err, git.closed)
	}
}
