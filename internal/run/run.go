// Package run executes a sealed OpenAWF workflow, per the OpenAWF Runner
// 0.1.0 document. The runner owns each task's agent loop: it calls the model,
// runs the tools the task is granted, enforces limits, and checks results.
package run

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/dwwescalelol/awf-cli/internal/awf"
	"github.com/firebase/genkit/go/ai"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

var (
	ErrMaxTurns  = errors.New("reached max-turns")
	ErrTimeout   = errors.New("reached timeout")
	ErrNoResult  = errors.New("ended without reporting a result")
	ErrMismatch  = errors.New("result does not match its schema")
	ErrInput     = errors.New("input does not match the start task's input")
	ErrNoEdge    = errors.New("no transition for the outcome")
	ErrOutcome   = errors.New("undeclared outcome")
	ErrPreflight = errors.New("preflight failed")
)

// nudges is how many times a model that answers without calling a result tool
// is asked again before the attempt fails.
const nudges = 2

// Runner executes workflows.
type Runner struct {
	Models Models
	// Recorder is the command that serves the record tool on stdio. An
	// agent's task with artifacts gets the tool, and records each artifact
	// before creating it. When nil, agents record nothing.
	Recorder []string
	// Agents runs whole attempts for the models it serves. A model it serves
	// runs through it instead of Models. When nil, every model runs through
	// Models.
	Agents Agents
	// DefaultModel runs a task that has no model chain, per runner section
	// 3.1. When empty, such a task fails preflight.
	DefaultModel string
	// Tools calls MCP tools. When nil, the runner connects to the workflow's
	// servers itself.
	Tools  Tools
	Events Sink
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
	x := &execution{Runner: r, w: w, id: id, histories: map[string][]*ai.Message{}, sessionIDs: map[string]string{}, summary: NewSummary(w, id)}
	if err := x.preflight(input); err != nil {
		err = fmt.Errorf("%w:\n%w", ErrPreflight, err)
		x.summary.State, x.summary.Cause = Failed, err.Error()
		return Result{Run: id, State: Failed, Summary: x.summary}, err
	}
	if x.tools == nil {
		s := newSessions(x.connectors)
		defer s.Close()
		x.tools = s
	}
	if r.Recorder != nil {
		dir, err := os.MkdirTemp("", "awf-run-")
		if err != nil {
			return Result{Run: id, State: Failed, Summary: x.summary}, err
		}
		defer os.RemoveAll(dir)
		x.records = dir
	}
	x.emit(Event{Kind: KindRun, State: Running})
	res, err := x.walk(ctx, input)
	x.emit(Event{Kind: KindRun, State: res.State, Task: res.Task, Cause: errText(err)})
	res.Summary = x.summary
	return res, err
}

type execution struct {
	*Runner
	w      Workflow
	id     string
	models map[string]Model
	agents map[string]Agent
	// modelNames holds the model each task runs on.
	modelNames map[string]string
	connectors map[string]*connector
	tools      Tools
	granted    map[string]map[string]grant
	histories  map[string][]*ai.Message
	// sessionIDs holds each task's last agent session.
	sessionIDs map[string]string
	summary    *Summary
	// records is the directory of the run's record files, or empty when
	// agents record nothing.
	records string
	// attempts counts the run's attempts, to name their record files.
	attempts int
}

// grant is a tool a task may call, under the name its model sees.
type grant struct {
	server string
	tool   string
	def    *ai.ToolDefinition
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
	x.models = map[string]Model{}
	x.agents = map[string]Agent{}
	x.modelNames = map[string]string{}
	x.connectors = map[string]*connector{}
	x.tools = x.Tools
	for _, st := range reachable(x.w.Start) {
		t := st.Task
		chain := t.Model
		if len(chain) == 0 {
			chain = x.w.Model
		}
		if len(chain) == 0 && x.DefaultModel != "" {
			chain = []string{x.DefaultModel}
		}
		name, m, a, err := x.resolveChain(chain, t.Effort)
		if err != nil {
			errs = append(errs, fmt.Errorf("tasks/%s: %w", t.Name, err))
		}
		x.models[t.Name], x.agents[t.Name], x.modelNames[t.Name] = m, a, name
		for _, u := range t.Uses {
			name := u.Server.Name
			if u.Server.OAuth != nil && a == nil && x.Tools == nil {
				errs = append(errs, fmt.Errorf("tasks/%s: mcp/%s: %w", t.Name, name, ErrOAuth))
				continue
			}
			if _, done := x.connectors[name]; done || x.Tools != nil {
				continue
			}
			c, err := prepare(u.Server)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			x.connectors[name] = c
		}
	}
	if err := validate(x.w.Start.Task.Input, input); err != nil {
		errs = append(errs, fmt.Errorf("%w: %w", ErrInput, err))
	}
	return errors.Join(errs...)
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
		x.emit(Event{Kind: KindAttemptStart, Task: t.Name, Attempt: n, Model: x.modelNames[t.Name]})
		begin := time.Now()
		var a attempt
		var err error
		if ag := x.agents[t.Name]; ag != nil {
			session := ""
			if resume {
				session = x.sessionIDs[t.Name]
			}
			a, err = x.agentAttempt(ctx, ag, t, input, session)
			x.sessionIDs[t.Name] = a.session
		} else {
			var history []*ai.Message
			if resume {
				history = x.histories[t.Name]
			}
			a, err = x.attempt(ctx, t, input, history)
			x.histories[t.Name] = a.history
		}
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
	history   []*ai.Message
	session   string
	usage     Usage
	artifacts []ArtifactRecord
}

// agentAttempt runs one attempt at a task through an agent, and checks its
// result.
func (x *execution) agentAttempt(ctx context.Context, ag Agent, t *awf.Task, input any, session string) (attempt, error) {
	if t.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(t.Timeout)*time.Millisecond)
		defer cancel()
	}
	tag := Tag{Workflow: x.w.Name, Version: x.w.Version.String(), SHA: x.w.SHA, Task: t.Name, Run: x.id}
	req := AgentRequest{
		Task:    t,
		Prompt:  userPrompt(t, input),
		Schema:  resultSchema(t),
		Session: session,
		servers: x.connectors,
	}
	if x.records != "" && len(t.Made()) > 0 {
		x.attempts++
		req.records = filepath.Join(x.records, fmt.Sprintf("%d.jsonl", x.attempts))
		req.recorder = x.Recorder
	}
	req.System = agentSystemPrompt(t, input, tag, req.records != "")
	res, err := ag.Attempt(ctx, req)
	a := attempt{session: res.Session, usage: res.Usage}
	if req.records != "" {
		a.artifacts = readRecords(req.records)
	}
	if err != nil {
		return a, err
	}
	envelope, _ := res.Result.(map[string]any)
	if len(t.Outcomes) > 0 {
		name, _ := envelope["outcome"].(string)
		if !slices.ContainsFunc(t.Outcomes, func(o awf.Outcome) bool { return o.Name == name }) {
			return a, fmt.Errorf("%w %q", ErrOutcome, name)
		}
		a.outcome = name
	}
	a.data, err = result(t, a.outcome, envelope["data"])
	return a, err
}

// attempt runs one attempt at a task: the model loop, its tool calls, and the
// check of its result.
func (x *execution) attempt(ctx context.Context, t *awf.Task, input any, history []*ai.Message) (attempt, error) {
	a := attempt{history: slices.Clone(history)}
	if t.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(t.Timeout)*time.Millisecond)
		defer cancel()
	}
	grants, err := x.grants(ctx, t)
	if err != nil {
		return a, err
	}
	results, outcomes := resultTools(t)
	defs := slices.Clone(results)
	for _, g := range grants {
		defs = append(defs, g.def)
	}
	slices.SortStableFunc(defs[len(results):], func(p, q *ai.ToolDefinition) int { return compare(p.Name, q.Name) })

	tag := Tag{Workflow: x.w.Name, Version: x.w.Version.String(), SHA: x.w.SHA, Task: t.Name, Run: x.id}
	system := ai.NewSystemTextMessage(systemPrompt(t, input, tag))
	a.history = append(a.history, ai.NewUserTextMessage(userPrompt(t, input)))
	model := x.models[t.Name]
	nudged := 0
	for {
		if t.MaxTurns > 0 && a.usage.Turns == t.MaxTurns {
			return a, ErrMaxTurns
		}
		req := &ai.ModelRequest{Messages: append([]*ai.Message{system}, a.history...), Tools: defs}
		resp, err := model.Generate(ctx, req)
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return a, ErrTimeout
		}
		if err != nil {
			return a, err
		}
		a.usage.Turns++
		if resp.Usage != nil {
			a.usage.InputTokens += resp.Usage.InputTokens
			a.usage.OutputTokens += resp.Usage.OutputTokens
		}
		if resp.Message == nil {
			return a, ErrNoResult
		}
		a.history = append(a.history, resp.Message)
		requests := toolRequests(resp.Message)
		if len(requests) == 0 {
			if nudged == nudges {
				return a, ErrNoResult
			}
			nudged++
			a.history = append(a.history, ai.NewUserTextMessage("End the task by calling exactly one tool whose name starts with `"+resultPrefix+"`."))
			continue
		}
		// A response that reports a result ends the attempt. Its other tool
		// requests are answered without running them, so a resumed session
		// stays well formed.
		reported := slices.IndexFunc(requests, func(req *ai.ToolRequest) bool { _, ok := outcomes[req.Name]; return ok })
		var parts []*ai.Part
		for i, req := range requests {
			switch {
			case i == reported:
				parts = append(parts, respond(req, "recorded"))
			case reported >= 0:
				parts = append(parts, respond(req, "skipped: the task has ended"))
			default:
				parts = append(parts, respond(req, x.call(ctx, grants, req)))
			}
		}
		a.history = append(a.history, ai.NewMessage(ai.RoleTool, nil, parts...))
		if reported >= 0 {
			req := requests[reported]
			a.outcome = outcomes[req.Name]
			a.data, err = result(t, a.outcome, req.Input)
			return a, err
		}
	}
}

func compare(p, q string) int {
	switch {
	case p < q:
		return -1
	case p > q:
		return 1
	}
	return 0
}

func toolRequests(m *ai.Message) []*ai.ToolRequest {
	var out []*ai.ToolRequest
	for _, p := range m.Content {
		if p.IsToolRequest() {
			out = append(out, p.ToolRequest)
		}
	}
	return out
}

func respond(req *ai.ToolRequest, output any) *ai.Part {
	return ai.NewToolResponsePart(&ai.ToolResponse{Name: req.Name, Ref: req.Ref, Output: output})
}

// call runs one MCP tool call and returns what the model receives. A call to
// a tool the task is not granted is refused, per runner section 7.
func (x *execution) call(ctx context.Context, grants map[string]grant, req *ai.ToolRequest) string {
	g, ok := grants[req.Name]
	if !ok {
		return "error: " + ErrNotGranted.Error()
	}
	res, err := x.tools.Call(ctx, g.server, g.tool, req.Input)
	if err != nil {
		return "error: " + err.Error()
	}
	text := toolText(res)
	if res.IsError {
		return "error: " + text
	}
	return text
}

// grants lists the MCP tools a task's uses grants and its servers permit.
func (x *execution) grants(ctx context.Context, t *awf.Task) (map[string]grant, error) {
	if x.granted == nil {
		x.granted = map[string]map[string]grant{}
	}
	if g, ok := x.granted[t.Name]; ok {
		return g, nil
	}
	out := map[string]grant{}
	listed := map[string][]*mcp.Tool{}
	for _, u := range t.Uses {
		s := u.Server
		tools, ok := listed[s.Name]
		if !ok {
			var err error
			if tools, err = x.tools.List(ctx, s.Name); err != nil {
				return nil, err
			}
			listed[s.Name] = tools
		}
		for _, tool := range tools {
			if u.Tool != nil && u.Tool.Name != tool.Name || !s.Permits(tool.Name) {
				continue
			}
			name := toolName(s.Name, tool.Name)
			out[name] = grant{server: s.Name, tool: tool.Name, def: &ai.ToolDefinition{
				Name:        name,
				Description: tool.Description,
				InputSchema: schemaMap(tool.InputSchema),
			}}
		}
	}
	x.granted[t.Name] = out
	return out, nil
}

func schemaMap(v any) map[string]any {
	data, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var m map[string]any
	json.Unmarshal(data, &m)
	return m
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
