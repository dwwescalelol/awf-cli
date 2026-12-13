// Package native is the awf harness. It runs each attempt in its own agent
// loop: it calls a provider's API through Genkit, exposes the tools it is
// given, calls their MCP servers, and takes the result through one tool per
// outcome.
package native

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/dwwescalelol/awf-cli/internal/harness"
	"github.com/firebase/genkit/go/ai"
)

// nudges is how many times a model that answers without calling a result tool
// is asked again before the attempt fails.
const nudges = 2

const resultPrefix = "awf_result"

var unsafe = regexp.MustCompile(`[^A-Za-z0-9_-]`)

// Native is the awf harness. It keeps each session's messages in memory, so
// an attempt can resume a session of an earlier attempt on the same Native.
// It keeps each server's connection open across attempts until Close.
type Native struct {
	Models Models
	// Connect opens a session with a server. When nil, the harness connects
	// over the MCP Go SDK.
	Connect func(ctx context.Context, s *harness.Server) (Session, error)

	mu       sync.Mutex
	sessions map[string][]*ai.Message
	open     map[string]Session
}

// session returns the open connection to a server, connecting on first use.
func (n *Native) session(ctx context.Context, s *harness.Server) (Session, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if sess, ok := n.open[s.Name]; ok {
		return sess, nil
	}
	connect := n.Connect
	if connect == nil {
		connect = Connect
	}
	sess, err := connect(ctx, s)
	if err != nil {
		return nil, err
	}
	if n.open == nil {
		n.open = map[string]Session{}
	}
	n.open[s.Name] = sess
	return sess, nil
}

// Close closes every server connection the harness opened.
func (n *Native) Close() error {
	n.mu.Lock()
	defer n.mu.Unlock()
	var errs []error
	for _, sess := range n.open {
		errs = append(errs, sess.Close())
	}
	n.open = nil
	return errors.Join(errs...)
}

// New returns the awf harness on the providers whose credentials are set.
func New(ctx context.Context) *Native {
	return &Native{Models: NewGenkit(ctx)}
}

func (n *Native) Resolve(model, effort string) (harness.Agent, error) {
	m, err := n.Models.Resolve(model, effort)
	if err != nil {
		return nil, err
	}
	return agent{n: n, model: m}, nil
}

func (n *Native) history(session string) []*ai.Message {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.sessions[session])
}

func (n *Native) save(session string, history []*ai.Message) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.sessions == nil {
		n.sessions = map[string][]*ai.Message{}
	}
	n.sessions[session] = history
}

type agent struct {
	n     *Native
	model Model
}

// Check refuses an oauth server. The awf harness does not perform OAuth
// authorization.
func (agent) Check(s *harness.Server) error {
	if s.OAuth != nil {
		return harness.ErrOAuth
	}
	return nil
}

// grant is a tool the agent may call, under the name its model sees.
type grant struct {
	server *harness.Server
	sess   Session
	tool   string
	def    *ai.ToolDefinition
}

func (a agent) Attempt(ctx context.Context, req harness.Request) (harness.Result, error) {
	res := harness.Result{Session: req.Session}
	if res.Session == "" {
		res.Session = newID()
	}
	history := a.n.history(req.Session)
	defer func() { a.n.save(res.Session, history) }()

	grants, err := a.connect(ctx, req.Servers)
	if err != nil {
		return res, err
	}
	results, outcomes := resultTools(req)
	defs := slices.Clone(results)
	for _, g := range grants {
		defs = append(defs, g.def)
	}
	slices.SortStableFunc(defs[len(results):], func(p, q *ai.ToolDefinition) int { return strings.Compare(p.Name, q.Name) })

	system := ai.NewSystemTextMessage(systemPrompt(req.System))
	history = append(history, ai.NewUserTextMessage(req.Prompt))
	nudged := 0
	for {
		if req.MaxTurns > 0 && res.Usage.Turns == req.MaxTurns {
			return res, harness.ErrMaxTurns
		}
		mreq := &ai.ModelRequest{Messages: append([]*ai.Message{system}, history...), Tools: defs}
		resp, err := a.model.Generate(ctx, mreq)
		if err != nil {
			return res, err
		}
		res.Usage.Turns++
		if resp.Usage != nil {
			res.Usage.InputTokens += resp.Usage.InputTokens
			res.Usage.OutputTokens += resp.Usage.OutputTokens
		}
		if resp.Message == nil {
			return res, harness.ErrNoResult
		}
		history = append(history, resp.Message)
		requests := toolRequests(resp.Message)
		if len(requests) == 0 {
			if nudged == nudges {
				return res, harness.ErrNoResult
			}
			nudged++
			history = append(history, ai.NewUserTextMessage("End the task by calling exactly one tool whose name starts with `"+resultPrefix+"`."))
			continue
		}
		// A response that reports a result ends the attempt. Its other tool
		// requests are answered without running them, so a resumed session
		// stays well formed.
		reported := slices.IndexFunc(requests, func(r *ai.ToolRequest) bool { _, ok := outcomes[r.Name]; return ok })
		var parts []*ai.Part
		for i, r := range requests {
			switch {
			case i == reported:
				parts = append(parts, respond(r, "recorded"))
			case reported >= 0:
				parts = append(parts, respond(r, "skipped: the task has ended"))
			default:
				parts = append(parts, respond(r, a.call(ctx, grants, r, req.Report)))
			}
		}
		history = append(history, ai.NewMessage(ai.RoleTool, nil, parts...))
		if reported >= 0 {
			r := requests[reported]
			res.Outcome, res.Data = outcomes[r.Name], r.Input
			return res, nil
		}
	}
}

// connect connects to each server and lists the tools its grant permits.
func (a agent) connect(ctx context.Context, servers []*harness.Server) (map[string]grant, error) {
	out := map[string]grant{}
	for _, s := range servers {
		sess, err := a.n.session(ctx, s)
		if err != nil {
			return nil, err
		}
		tools, err := sess.List(ctx)
		if err != nil {
			return nil, err
		}
		for _, tool := range tools {
			if !s.Grant.Permits(tool.Name) {
				continue
			}
			name := toolName(s.Name, tool.Name)
			out[name] = grant{server: s, sess: sess, tool: tool.Name, def: &ai.ToolDefinition{
				Name:        name,
				Description: tool.Description,
				InputSchema: schemaMap(tool.InputSchema),
			}}
		}
	}
	return out, nil
}

// call runs one tool call, reports it, and returns what the model receives.
// A call to a tool the agent is not granted is refused, per runner section 7.
func (a agent) call(ctx context.Context, grants map[string]grant, r *ai.ToolRequest, report func(harness.ToolCall)) string {
	if report == nil {
		report = func(harness.ToolCall) {}
	}
	g, ok := grants[r.Name]
	if !ok {
		report(harness.ToolCall{Tool: r.Name, Args: r.Input, Status: harness.Refused, Content: harness.ErrNotGranted.Error()})
		return "error: " + harness.ErrNotGranted.Error()
	}
	c := harness.ToolCall{Tool: harness.Qualified(g.server.Name, g.tool), Args: r.Input}
	res, err := call(ctx, g.sess, g.server, g.tool, r.Input)
	switch {
	case err != nil:
		c.Status, c.Content = harness.Failed, err.Error()
	case res.IsError:
		c.Status, c.Content = harness.Failed, toolText(res)
	default:
		c.Status, c.Content = harness.Returned, toolText(res)
	}
	report(c)
	if c.Status == harness.Failed {
		return "error: " + c.Content
	}
	return c.Content
}

// systemPrompt is the runner's system prompt with the harness's instructions
// for results.
func systemPrompt(system string) string {
	result := "## Result\n\nEnd the task by calling exactly one tool whose name starts with `" + resultPrefix + "`. Its arguments are the task's result.\n"
	if system == "" {
		return result
	}
	return system + "\n\n" + result
}

// resultTools are the tools the agent calls to report its result: one per
// outcome, or one for a task without outcomes. It maps each tool name to its
// outcome, empty for a task without outcomes.
func resultTools(req harness.Request) ([]*ai.ToolDefinition, map[string]string) {
	names := map[string]string{}
	var defs []*ai.ToolDefinition
	add := func(name, outcome, desc string, schema map[string]any) {
		defs = append(defs, &ai.ToolDefinition{Name: name, Description: desc, InputSchema: objectSchema(schema)})
		names[name] = outcome
	}
	if len(req.Outcomes) == 0 {
		add(resultPrefix, "", "Report the task's result and end the task.", req.Output)
		return defs, names
	}
	for i, o := range req.Outcomes {
		name := fmt.Sprintf("%s_%d_%s", resultPrefix, i, unsafe.ReplaceAllString(o.Name, "_"))
		add(name, o.Name, fmt.Sprintf("Report the outcome %q with its data and end the task.", o.Name), o.Schema)
	}
	return defs, names
}

// objectSchema returns schema as a tool's input schema, which providers
// require to be an object.
func objectSchema(schema map[string]any) map[string]any {
	out := maps.Clone(schema)
	if out == nil {
		out = map[string]any{}
	}
	if _, ok := out["type"]; !ok {
		out["type"] = "object"
	}
	return out
}

// toolName is the name a model sees for a server's tool.
func toolName(server, tool string) string {
	return unsafe.ReplaceAllString(server+"__"+tool, "_")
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

func respond(r *ai.ToolRequest, output any) *ai.Part {
	return ai.NewToolResponsePart(&ai.ToolResponse{Name: r.Name, Ref: r.Ref, Output: output})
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

func newID() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}
