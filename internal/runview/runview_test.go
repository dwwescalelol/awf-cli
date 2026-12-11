package runview

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/dwwescalelol/awf-cli/internal/load"
	"github.com/dwwescalelol/awf-cli/internal/run"
)

const doc = `openawf: 0.1.0
name: roll
version: 1.0.0
model: anthropic/claude-haiku-4-5
start: roll
orchestration:
  roll:
    high: report
    low: report
  report: null
tasks:
  roll:
    body: Roll.
    output:
      outcomes:
        high: { type: object }
        low: { type: object }
  report:
    body: Report.
`

func TestRender(t *testing.T) {
	f, err := load.ParseWorkflow("wf.yaml", []byte(doc), nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	m := New(run.Workflow{Workflow: f.Compiled, SHA: "sha256-test"}, func() {})
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, e := range []run.Event{
		{Kind: run.KindRun, State: run.Running, Run: "0123456789abcdef", Time: at},
		{Kind: run.KindAttemptStart, Task: "roll", Attempt: 1, Model: "anthropic/claude-haiku-4-5", Time: at},
		{Kind: run.KindAttemptFailure, Task: "roll", Attempt: 1, Cause: "reached max-turns", Duration: 2000, Usage: &run.Usage{InputTokens: 900, OutputTokens: 20, Turns: 4, Cost: 0.01}},
		{Kind: run.KindAttemptStart, Task: "roll", Attempt: 2, Model: "anthropic/claude-haiku-4-5", Time: at.Add(2 * time.Second)},
		{Kind: run.KindAttemptSuccess, Task: "roll", Attempt: 2, Outcome: "low", Duration: 5000, Usage: &run.Usage{InputTokens: 11190, OutputTokens: 327, Turns: 3, Cost: 0.026}, Artifacts: []run.ArtifactRecord{{Artifact: "log", State: run.Confirmed, Location: "rolls/1.json"}, {Artifact: "log", State: run.Pending, Intent: "rolls/x"}}},
		{Kind: run.KindAttemptStart, Task: "report", Attempt: 1, Model: "anthropic/claude-haiku-4-5", Time: at.Add(7 * time.Second)},
	} {
		m.event(e)
	}
	got := ansi.Strip(m.render(at.Add(9 * time.Second)))
	t.Log("\n" + got)
	for _, want := range []string{"roll ─low→ report", "roll ◆2", "◆ log       roll  confirmed  rolls/1.json", "◇ log       roll  pending    rolls/x", "roll 1.0.0  run 01234567", "✓ roll", "low", "7 turns", "12.1k in", "$0.036", "7.0s", "running", "total", "9.0s"} {
		if !strings.Contains(got, want) {
			t.Errorf("view lacks %q", want)
		}
	}

	m.tasks[0], m.tasks[1] = m.tasks[1], m.tasks[0]
	if got := ansi.Strip(m.render(at.Add(9 * time.Second))); strings.Index(got, "✓ roll") > strings.Index(got, "report ") {
		t.Errorf("rows are not in run order:\n%s", got)
	}
	m.finish(Done{Err: errors.New("tasks/report: attempt 1: boom")}, at.Add(10*time.Second))
	got = ansi.Strip(m.render(at.Add(10 * time.Second)))
	t.Log("\n" + got)
	if !strings.Contains(got, "✗ report   failed") || !strings.Contains(got, "✗ failed") || !strings.Contains(got, "10.0s") {
		t.Errorf("failed view:\n%s", got)
	}

	m.done = &Done{Result: run.Result{Data: map[string]any{"sentence": "hi"}}}
	if got := ansi.Strip(m.render(at)); !strings.Contains(got, "  result\n    {\n      \"sentence\": \"hi\"\n    }") {
		t.Errorf("result view:\n%s", got)
	}
}
