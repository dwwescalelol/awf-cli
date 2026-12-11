package run

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
)

// agent is a stub agent that reports scripted results, in order, and records
// every request it receives.
type agent struct {
	results  []any
	requests []AgentRequest
}

func (a *agent) Resolve(model, _ string) (Agent, error) {
	if model != "stub/m" {
		return nil, ErrNoProvider
	}
	return a, nil
}

func (a *agent) Attempt(_ context.Context, req AgentRequest) (AgentResult, error) {
	a.requests = append(a.requests, req)
	n := len(a.requests)
	res := AgentResult{Session: fmt.Sprintf("s%d", n), Result: a.results[0]}
	a.results = a.results[1:]
	return res, nil
}

func TestAgentRunsTheTasks(t *testing.T) {
	a := &agent{results: []any{
		map[string]any{"outcome": "fail", "data": map[string]any{"pr": "#1"}},
		map[string]any{"data": map[string]any{"pr": "#1"}},
		map[string]any{"outcome": "pass", "data": map[string]any{"summary": "fine"}},
		map[string]any{"data": nil},
	}}
	r := &Runner{Models: &script{}, Agents: a, Tools: &tools{}}
	res, err := start(r, compile(t, review), map[string]any{"pr": "#1"})
	if err != nil {
		t.Fatal(err)
	}
	if res.State != Completed || res.Task != "done" {
		t.Fatalf("result = %+v", res)
	}
	// The edge fix -> check resumes check's first session.
	var sessions []string
	for _, req := range a.requests {
		sessions = append(sessions, req.Session)
	}
	if want := []string{"", "", "s1", ""}; !slices.Equal(sessions, want) {
		t.Fatalf("sessions = %q, want %q", sessions, want)
	}
}

func TestAgentUndeclaredOutcomeFailsTheAttempt(t *testing.T) {
	a := &agent{results: []any{
		map[string]any{"outcome": "maybe", "data": map[string]any{}},
	}}
	r := &Runner{Models: &script{}, Agents: a, Tools: &tools{}}
	_, err := start(r, compile(t, review), map[string]any{"pr": "#1"})
	if !errors.Is(err, ErrOutcome) {
		t.Fatalf("err = %v, want %v", err, ErrOutcome)
	}
}

func TestSummary(t *testing.T) {
	a := &agent{results: []any{
		map[string]any{"outcome": "fail", "data": map[string]any{"pr": "#1"}},
		map[string]any{"data": "wrong"},
		map[string]any{"data": map[string]any{"pr": "#1"}},
		map[string]any{"outcome": "pass", "data": map[string]any{"summary": "fine"}},
		map[string]any{"data": nil},
	}}
	r := &Runner{Models: &script{}, Agents: a, Tools: &tools{}}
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
	if c := s.Tasks["check"]; c.Visits != 2 || c.Attempts != 2 || c.Model != "stub/m" {
		t.Fatalf("check = %+v", c)
	}
	if f := s.Tasks["fix"]; f.Visits != 1 || f.Attempts != 2 {
		t.Fatalf("fix = %+v", f)
	}
}
