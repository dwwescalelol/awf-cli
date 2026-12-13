// Package run is the runner: it executes a sealed OpenAWF workflow, per the
// OpenAWF Runner 0.1.0 document. It walks the workflow, hands each attempt to
// a harness, checks each result, keeps each task's session, and emits events.
// The harness owns the agent of the attempt.
package run

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/dwwescalelol/awf-cli/internal/awf"
	"github.com/dwwescalelol/awf-cli/internal/harness"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

var (
	ErrTimeout   = errors.New("reached timeout")
	ErrMismatch  = errors.New("result does not match its schema")
	ErrInput     = errors.New("input does not match the start task's input")
	ErrNoEdge    = errors.New("no transition for the outcome")
	ErrOutcome   = errors.New("undeclared outcome")
	ErrPreflight = errors.New("preflight failed")
	ErrNoModel   = errors.New("no model, set model on the workflow or the task")
)

// Runner executes workflows.
type Runner struct {
	// Harnesses run the attempts. A model runs on the first harness that
	// serves its provider. Run closes each harness that is an io.Closer when
	// the run ends.
	Harnesses []harness.Harness
	// Recorder is the command that serves the record tool on stdio. An
	// agent's task with artifacts gets the tool, and records each artifact
	// before creating it. When nil, agents record nothing.
	Recorder []string
	// DefaultModel runs a task that has no model chain, per runner section
	// 3.1. When empty, such a task fails preflight.
	DefaultModel string
	Events       Sink
}

// Workflow is a sealed workflow to run.
type Workflow struct {
	*awf.Workflow
	SHA string
}

// Result is how a run ended.
type Result struct {
	Run   string `json:"run"`
	State State  `json:"state"`
	// Task is the last task the run executed.
	Task    string   `json:"task"`
	Outcome string   `json:"outcome,omitempty"`
	Data    any      `json:"data,omitempty"`
	Summary *Summary `json:"summary,omitempty"`
}

// Run executes w from its start task with input.
func (r *Runner) Run(ctx context.Context, w Workflow, input any) (Result, error) {
	id := newID()
	x := &execution{Runner: r, w: w, id: id, sessions: map[string]string{}, summary: NewSummary(w, id)}
	if err := x.preflight(input); err != nil {
		err = fmt.Errorf("%w:\n%w", ErrPreflight, err)
		x.summary.State, x.summary.Cause = Failed, err.Error()
		return Result{Run: id, State: Failed, Summary: x.summary}, err
	}
	if r.Recorder != nil {
		dir, err := os.MkdirTemp("", "awf-run-")
		if err != nil {
			return Result{Run: id, State: Failed, Summary: x.summary}, err
		}
		defer os.RemoveAll(dir)
		x.records = dir
	}
	defer x.close()
	x.emit(Event{Kind: KindRun, State: Running})
	res, err := x.walk(ctx, input)
	x.emit(Event{Kind: KindRun, State: res.State, Task: res.Task, Cause: errText(err)})
	res.Summary = x.summary
	return res, err
}

type execution struct {
	*Runner
	w  Workflow
	id string
	// agents holds the agent each task runs on, and models the model.
	agents map[string]harness.Agent
	models map[string]string
	// servers holds the servers each task is granted tools of.
	servers map[string][]*harness.Server
	// sessions holds each task's last session.
	sessions map[string]string
	summary  *Summary
	// records is the directory of the run's record files, or empty when
	// agents record nothing.
	records string
	// attempts counts the run's attempts, to name their record files.
	attempts int
}

// close closes each harness that holds resources for the run, such as server
// connections.
func (x *execution) close() {
	for _, h := range x.Harnesses {
		if c, ok := h.(io.Closer); ok {
			c.Close()
		}
	}
}

func (x *execution) emit(e Event) {
	e.Time = time.Now().UTC()
	e.Run = x.id
	x.summary.Record(e)
	if x.Events != nil {
		x.Events.Emit(e)
	}
}

// preflight checks that the run can execute every reachable task, per runner
// section 3.
func (x *execution) preflight(input any) error {
	var errs []error
	x.agents = map[string]harness.Agent{}
	x.models = map[string]string{}
	x.servers = map[string][]*harness.Server{}
	prepared := map[string]*harness.Server{}
	for _, st := range reachable(x.w.Start) {
		t := st.Task
		chain := t.Model
		if len(chain) == 0 {
			chain = x.w.Model
		}
		if len(chain) == 0 && x.DefaultModel != "" {
			chain = []string{x.DefaultModel}
		}
		name, a, err := x.resolveChain(chain, t.Effort)
		if err != nil {
			errs = append(errs, fmt.Errorf("tasks/%s: %w", t.Name, err))
		}
		x.agents[t.Name], x.models[t.Name] = a, name
		for _, u := range t.Uses {
			s := u.Server
			if _, done := prepared[s.Name]; done {
				continue
			}
			p, err := prepare(s)
			if err != nil {
				errs = append(errs, err)
				prepared[s.Name] = nil
				continue
			}
			prepared[s.Name] = p
		}
		if slices.ContainsFunc(t.Uses, func(u awf.Use) bool { return prepared[u.Server.Name] == nil }) {
			continue
		}
		x.servers[t.Name] = granted(t, prepared)
		if a == nil {
			continue
		}
		for _, s := range x.servers[t.Name] {
			if err := a.Check(s); err != nil {
				errs = append(errs, fmt.Errorf("tasks/%s: mcp/%s: %w", t.Name, s.Name, err))
			}
		}
	}
	if err := validate(x.w.Start.Task.Input, input); err != nil {
		errs = append(errs, fmt.Errorf("%w: %w", ErrInput, err))
	}
	return errors.Join(errs...)
}

// resolveChain returns the first model of chain that a harness serves, and
// its agent, per runner section 3.1.
func (x *execution) resolveChain(chain []string, effort string) (string, harness.Agent, error) {
	if len(chain) == 0 {
		return "", nil, ErrNoModel
	}
	var errs []error
	for _, name := range chain {
		served := false
		for _, h := range x.Harnesses {
			a, err := h.Resolve(name, effort)
			if err == nil {
				return name, a, nil
			}
			if !errors.Is(err, harness.ErrNoProvider) {
				errs = append(errs, err)
				served = true
			}
		}
		if !served {
			errs = append(errs, fmt.Errorf("%s: %w", name, harness.ErrNoProvider))
		}
	}
	return "", nil, errors.Join(errs...)
}

func reachable(start *awf.State) []*awf.State {
	seen := []*awf.State{start}
	for i := 0; i < len(seen); i++ {
		for _, e := range seen[i].Out {
			if !slices.Contains(seen, e.To) {
				seen = append(seen, e.To)
			}
		}
	}
	return seen
}

// walk follows the workflow's transitions from its start task, per runner
// sections 4 and 5.
func (x *execution) walk(ctx context.Context, input any) (Result, error) {
	st := x.w.Start
	var into *awf.Edge
	for {
		t := st.Task
		outcome, data, err := x.task(ctx, st, into, input)
		if err != nil {
			return Result{Run: x.id, State: Failed, Task: t.Name}, err
		}
		if st.IsTerminal() {
			return Result{Run: x.id, State: Completed, Task: t.Name, Outcome: outcome, Data: data}, nil
		}
		next, ok := follow(st, outcome)
		if !ok {
			return Result{Run: x.id, State: Failed, Task: t.Name}, fmt.Errorf("tasks/%s: %w %q", t.Name, ErrNoEdge, outcome)
		}
		st, into, input = next.To, next, data
	}
}

func follow(st *awf.State, outcome string) (*awf.Edge, bool) {
	for i := range st.Out {
		e := &st.Out[i]
		if e.On == nil || e.On.Name == outcome {
			return e, true
		}
	}
	return nil, false
}

// task runs attempts at a task until one succeeds or the retries of the edge
// into it are spent. The start task, with no edge into it, gets one attempt.
func (x *execution) task(ctx context.Context, st *awf.State, into *awf.Edge, input any) (string, any, error) {
	t := st.Task
	attempts := 1
	resume := false
	if into != nil {
		attempts = -1
		if into.Retries != nil {
			attempts = *into.Retries + 1
		}
		resume = into.Session == awf.Resume
	}
	for n := 1; ; n++ {
		x.emit(Event{Kind: KindAttemptStart, Task: t.Name, Attempt: n, Model: x.models[t.Name]})
		begin := time.Now()
		session := ""
		if resume {
			session = x.sessions[t.Name]
		}
		a, err := x.attempt(ctx, t, n, input, session)
		x.sessions[t.Name] = a.session
		e := Event{Task: t.Name, Attempt: n, Duration: time.Since(begin).Milliseconds(), Usage: &a.usage, Artifacts: a.artifacts}
		if err == nil {
			e.Kind, e.Outcome, e.Data = KindAttemptSuccess, a.outcome, a.data
			x.emit(e)
			return a.outcome, a.data, nil
		}
		e.Kind, e.Cause = KindAttemptFailure, err.Error()
		x.emit(e)
		if ctx.Err() != nil || n == attempts {
			return "", nil, fmt.Errorf("tasks/%s: attempt %d: %w", t.Name, n, err)
		}
	}
}

type attempt struct {
	outcome   string
	data      any
	session   string
	usage     Usage
	artifacts []ArtifactRecord
}

// attempt hands one attempt at a task to its harness, enforces the task's
// timeout, and checks the result.
func (x *execution) attempt(ctx context.Context, t *awf.Task, n int, input any, session string) (attempt, error) {
	if t.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(t.Timeout)*time.Millisecond)
		defer cancel()
	}
	tag := Tag{Workflow: x.w.Name, Version: x.w.Version.String(), SHA: x.w.SHA, Task: t.Name, Run: x.id}
	req := harness.Request{
		Prompt:   userPrompt(t, input),
		Output:   t.Output,
		Servers:  x.servers[t.Name],
		MaxTurns: t.MaxTurns,
		Session:  session,
		Report: func(c harness.ToolCall) {
			x.emit(Event{Kind: KindToolCall, Task: t.Name, Attempt: n, Call: &c})
		},
	}
	for _, o := range t.Outcomes {
		req.Outcomes = append(req.Outcomes, harness.Outcome{Name: o.Name, Schema: o.Schema})
	}
	records := ""
	if x.records != "" && len(t.Made()) > 0 {
		x.attempts++
		records = filepath.Join(x.records, fmt.Sprintf("%d.jsonl", x.attempts))
		req.Servers = append(slices.Clone(req.Servers), x.recordServer(t, records))
	}
	req.System = systemPrompt(t, input, tag, records != "")
	res, err := x.agents[t.Name].Attempt(ctx, req)
	a := attempt{session: res.Session, usage: res.Usage}
	if records != "" {
		a.artifacts = readRecords(records)
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return a, ErrTimeout
	}
	if err != nil {
		return a, err
	}
	if len(t.Outcomes) > 0 && !slices.ContainsFunc(t.Outcomes, func(o awf.Outcome) bool { return o.Name == res.Outcome }) {
		return a, fmt.Errorf("%w %q", ErrOutcome, res.Outcome)
	}
	a.outcome = res.Outcome
	a.data, err = result(t, a.outcome, res.Data)
	return a, err
}

// recordServer is the server of the record tools for one attempt, which
// appends to the file at records.
func (x *execution) recordServer(t *awf.Task, records string) *harness.Server {
	args := slices.Clone(x.Recorder[1:])
	args = append(args, "--file", records)
	for _, m := range t.Made() {
		args = append(args, "--artifact", m.Artifact.Name)
	}
	return &harness.Server{
		Name:      recordServer,
		Transport: harness.Stdio,
		Command:   append([]string{x.Recorder[0]}, args...),
		Grant:     harness.Grant{Names: []string{recordTool, confirmTool}},
	}
}

// result checks a reported result against its schema, per spec section 4.5,
// and returns its data.
func result(t *awf.Task, outcome string, input any) (any, error) {
	data, err := normalize(input)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrMismatch, err)
	}
	schema := t.Output
	if outcome != "" {
		i := slices.IndexFunc(t.Outcomes, func(o awf.Outcome) bool { return o.Name == outcome })
		schema = t.Outcomes[i].Schema
	}
	if err := validate(schema, data); err != nil {
		return data, fmt.Errorf("%w: %w", ErrMismatch, err)
	}
	return data, nil
}

// normalize turns a decoded value into the form encoding/json produces.
func normalize(v any) (any, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out any
	return out, json.Unmarshal(data, &out)
}

// validate checks v against a JSON Schema. A nil schema accepts any value.
func validate(schema map[string]any, v any) error {
	if schema == nil {
		return nil
	}
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		return err
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource("schema.json", schema); err != nil {
		return err
	}
	s, err := c.Compile("schema.json")
	if err != nil {
		return err
	}
	return s.Validate(value)
}

func newID() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
