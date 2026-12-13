package claude

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/dwwescalelol/awf-cli/internal/harness"
)

// session is what claude -p --output-format stream-json --verbose prints for
// an attempt that calls two MCP tools, one of which fails, and reports its
// result through the structured output tool.
const session = `{"type":"system","subtype":"init","session_id":"abc"}
{"type":"assistant","message":{"content":[{"type":"text","text":"Looking."},{"type":"tool_use","id":"t1","name":"mcp__git__diff","input":{"path":"."}}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"text","text":"+1"}]}]}}
{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t2","name":"mcp__git__log","input":{}}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t2","is_error":true,"content":"permission denied"}]}}
{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t3","name":"StructuredOutput","input":{"outcome":"pass","data":{}}}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t3","content":"ok"}]}}
{"type":"result","subtype":"success","is_error":false,"session_id":"abc","num_turns":3,"total_cost_usd":0.02,"usage":{"input_tokens":10,"cache_read_input_tokens":5,"output_tokens":7},"structured_output":{"outcome":"pass","data":{"summary":"fine"}}}
`

// fake writes a claude that saves its arguments and prints out.
func fake(t *testing.T, out string) (path, args string) {
	t.Helper()
	dir := t.TempDir()
	args = filepath.Join(dir, "args")
	stream := filepath.Join(dir, "stream")
	if err := os.WriteFile(stream, []byte(out), 0o644); err != nil {
		t.Fatal(err)
	}
	path = filepath.Join(dir, "claude")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + args + "\ncat > /dev/null\ncat " + stream + "\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path, args
}

func TestAttemptReportsToolCallsAndTheResult(t *testing.T) {
	path, argsFile := fake(t, session)
	a, err := Claude{Path: path}.Resolve("anthropic/claude-haiku-4-5", "low")
	if err != nil {
		t.Fatal(err)
	}
	var calls []harness.ToolCall
	res, err := a.Attempt(context.Background(), harness.Request{
		System:   "Be brief.",
		Prompt:   "Review.",
		Outcomes: []harness.Outcome{{Name: "pass"}, {Name: "fail"}},
		Servers:  []*harness.Server{{Name: "git", Transport: harness.Stdio, Command: []string{"git-mcp"}, Grant: harness.Grant{All: true, Deny: []string{"push"}}}},
		MaxTurns: 4,
		Session:  "prev",
		Report:   func(c harness.ToolCall) { calls = append(calls, c) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != "pass" || res.Data.(map[string]any)["summary"] != "fine" || res.Session != "abc" {
		t.Fatalf("result = %+v", res)
	}
	if u := res.Usage; u.InputTokens != 15 || u.OutputTokens != 7 || u.Turns != 3 || u.Cost != 0.02 {
		t.Fatalf("usage = %+v", u)
	}
	want := []harness.ToolCall{
		{Tool: "git/diff", Status: harness.Returned, Content: "+1"},
		{Tool: "git/log", Status: harness.Failed, Content: "permission denied"},
	}
	if len(calls) != len(want) {
		t.Fatalf("reports = %+v", calls)
	}
	for i := range want {
		if calls[i].Tool != want[i].Tool || calls[i].Status != want[i].Status || calls[i].Content != want[i].Content {
			t.Fatalf("report %d = %+v, want %+v", i, calls[i], want[i])
		}
	}
	data, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Split(strings.TrimSpace(string(data)), "\n")
	for _, pair := range [][2]string{
		{"--model", "claude-haiku-4-5"},
		{"--effort", "low"},
		{"--max-turns", "4"},
		{"--resume", "prev"},
		{"--allowedTools", "mcp__git"},
		{"--disallowedTools", "mcp__git__push"},
		{"--output-format", "stream-json"},
	} {
		i := slices.Index(args, pair[0])
		if i < 0 || i+1 >= len(args) || args[i+1] != pair[1] {
			t.Fatalf("args lack %s %s: %q", pair[0], pair[1], args)
		}
	}
}

func TestAttemptMaxTurns(t *testing.T) {
	path, _ := fake(t, `{"type":"result","subtype":"error_max_turns","is_error":true,"session_id":"abc","num_turns":2}`)
	a, err := Claude{Path: path}.Resolve("anthropic/claude-haiku-4-5", "")
	if err != nil {
		t.Fatal(err)
	}
	res, err := a.Attempt(context.Background(), harness.Request{Prompt: "Go."})
	if !errors.Is(err, harness.ErrMaxTurns) || res.Session != "abc" || res.Usage.Turns != 2 {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
}

func TestResolveServesAnthropicOnly(t *testing.T) {
	if _, err := (Claude{Path: "claude"}).Resolve("openai/gpt-5", ""); !errors.Is(err, harness.ErrNoProvider) {
		t.Fatalf("err = %v", err)
	}
}

func TestTools(t *testing.T) {
	allowed, denied := tools([]*harness.Server{
		{Name: "git", Grant: harness.Grant{All: true, Deny: []string{"push"}}},
		{Name: "docs", Grant: harness.Grant{Names: []string{"search", "read"}}},
	})
	if want := []string{"mcp__git", "mcp__docs__search", "mcp__docs__read"}; !slices.Equal(allowed, want) {
		t.Fatalf("allowed = %v", allowed)
	}
	if want := []string{"mcp__git__push"}; !slices.Equal(denied, want) {
		t.Fatalf("denied = %v", denied)
	}
}
