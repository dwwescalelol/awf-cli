// Package claude is the Claude Code harness. It runs each attempt in
// headless Claude Code, claude -p, on the user's Claude Code login, and
// serves the anthropic provider.
package claude

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/dwwescalelol/awf-cli/internal/harness"
)

var ErrNoClaude = errors.New("claude not found on PATH, install Claude Code or run with --api")

// Claude resolves anthropic models to agents that run in Claude Code.
type Claude struct {
	// Path is the claude binary. When empty, claude is looked up on PATH.
	Path string
}

func (c Claude) Resolve(model, effort string) (harness.Agent, error) {
	provider, name, ok := strings.Cut(model, "/")
	if !ok || provider != "anthropic" {
		return nil, fmt.Errorf("%s: %w %q", model, harness.ErrNoProvider, provider)
	}
	path := c.Path
	if path == "" {
		var err error
		if path, err = exec.LookPath("claude"); err != nil {
			return nil, fmt.Errorf("%s: %w", model, ErrNoClaude)
		}
	}
	return agent{path: path, model: name, effort: effort}, nil
}

type agent struct {
	path   string
	model  string
	effort string
}

// Check accepts every server. Claude Code performs OAuth authorization
// itself.
func (agent) Check(*harness.Server) error { return nil }

// line is one line that claude -p --output-format stream-json prints: a
// message of the session, or the result that ends it.
type line struct {
	Type    string `json:"type"`
	Message struct {
		Content []block `json:"content"`
	} `json:"message"`
	Subtype          string  `json:"subtype"`
	IsError          bool    `json:"is_error"`
	Result           string  `json:"result"`
	SessionID        string  `json:"session_id"`
	NumTurns         int     `json:"num_turns"`
	StructuredOutput any     `json:"structured_output"`
	TotalCostUSD     float64 `json:"total_cost_usd"`
	Usage            struct {
		InputTokens   int `json:"input_tokens"`
		CacheCreation int `json:"cache_creation_input_tokens"`
		CacheRead     int `json:"cache_read_input_tokens"`
		OutputTokens  int `json:"output_tokens"`
	} `json:"usage"`
}

// block is one content block of a message: a tool call the agent makes, or
// the result of one.
type block struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     any             `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	IsError   bool            `json:"is_error"`
	Content   json.RawMessage `json:"content"`
}

func (a agent) Attempt(ctx context.Context, req harness.Request) (harness.Result, error) {
	schema, err := json.Marshal(resultSchema(req))
	if err != nil {
		return harness.Result{}, err
	}
	// Built-in tools are off. The agent gets only the MCP tools it is given.
	args := []string{
		"-p",
		"--output-format", "stream-json",
		"--verbose",
		"--model", a.model,
		"--system-prompt", req.System,
		"--json-schema", string(schema),
		"--strict-mcp-config",
		"--tools", "",
	}
	if a.effort != "" {
		args = append(args, "--effort", a.effort)
	}
	if req.MaxTurns > 0 {
		args = append(args, "--max-turns", strconv.Itoa(req.MaxTurns))
	}
	if req.Session != "" {
		args = append(args, "--resume", req.Session)
	}
	if len(req.Servers) > 0 {
		config, err := mcpConfig(req.Servers)
		if err != nil {
			return harness.Result{}, err
		}
		defer os.Remove(config)
		args = append(args, "--mcp-config", config)
		allowed, denied := tools(req.Servers)
		if len(allowed) > 0 {
			args = append(args, "--allowedTools", strings.Join(allowed, ","))
		}
		if len(denied) > 0 {
			args = append(args, "--disallowedTools", strings.Join(denied, ","))
		}
	}

	cmd := exec.CommandContext(ctx, a.path, args...)
	cmd.Stdin = strings.NewReader(req.Prompt)
	cmd.WaitDelay = 5 * time.Second
	var stderr strings.Builder
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return harness.Result{}, err
	}
	if err := cmd.Start(); err != nil {
		return harness.Result{}, err
	}
	out, readErr := read(stdout, req)
	runErr := cmd.Wait()
	if ctx.Err() != nil {
		return harness.Result{}, ctx.Err()
	}
	if out == nil {
		if runErr != nil {
			return harness.Result{}, fmt.Errorf("claude: %w: %s", runErr, strings.TrimSpace(stderr.String()))
		}
		return harness.Result{}, fmt.Errorf("claude: no result: %w", readErr)
	}
	res := harness.Result{
		Session: out.SessionID,
		Usage: harness.Usage{
			InputTokens:  out.Usage.InputTokens + out.Usage.CacheCreation + out.Usage.CacheRead,
			OutputTokens: out.Usage.OutputTokens,
			Turns:        out.NumTurns,
			Cost:         out.TotalCostUSD,
		},
	}
	switch {
	case out.Subtype == "error_max_turns":
		return res, harness.ErrMaxTurns
	case out.IsError || out.Subtype != "success":
		return res, fmt.Errorf("claude: %s: %s", out.Subtype, out.Result)
	case out.StructuredOutput == nil:
		return res, harness.ErrNoResult
	}
	envelope, _ := out.StructuredOutput.(map[string]any)
	res.Outcome, _ = envelope["outcome"].(string)
	res.Data = envelope["data"]
	return res, nil
}

// read reads the session claude prints, reports each MCP tool call as its
// result arrives, and returns the line that ends the session.
func read(r io.Reader, req harness.Request) (*line, error) {
	calls := map[string]block{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 64*1024*1024)
	var out *line
	for sc.Scan() {
		var l line
		if json.Unmarshal(sc.Bytes(), &l) != nil {
			continue
		}
		switch l.Type {
		case "assistant":
			for _, b := range l.Message.Content {
				if b.Type == "tool_use" {
					calls[b.ID] = b
				}
			}
		case "user":
			for _, b := range l.Message.Content {
				if b.Type != "tool_result" {
					continue
				}
				call, ok := calls[b.ToolUseID]
				if !ok {
					continue
				}
				delete(calls, b.ToolUseID)
				if c, ok := report(call, b, req.Servers); ok && req.Report != nil {
					req.Report(c)
				}
			}
		case "result":
			out = &l
		}
	}
	return out, sc.Err()
}

// report turns a tool call and its result into a report. Only calls to MCP
// tools are reported. Claude Code's own tools, such as the one that carries
// the structured output, are not.
func report(call, result block, servers []*harness.Server) (harness.ToolCall, bool) {
	rest, ok := strings.CutPrefix(call.Name, "mcp__")
	if !ok {
		return harness.ToolCall{}, false
	}
	c := harness.ToolCall{Tool: call.Name, Args: call.Input, Status: harness.Returned, Content: text(result.Content)}
	for _, s := range servers {
		if tool, ok := strings.CutPrefix(rest, s.Name+"__"); ok {
			c.Tool = harness.Qualified(s.Name, tool)
			break
		}
	}
	if result.IsError {
		c.Status = harness.Failed
	}
	return c, true
}

// text renders a tool result's content, a string or a list of blocks, as
// text.
func text(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return string(raw)
	}
	var parts []string
	for _, b := range blocks {
		if b.Type == "text" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// resultSchema is the JSON Schema of the structured output: the outcome and
// its data, or only the data for a task without outcomes. Tool input schemas
// reject anyOf at the top level, so the schema pairs no outcome with its data.
// The runner checks the data against the reported outcome's schema.
func resultSchema(req harness.Request) map[string]any {
	orEmpty := func(s map[string]any) map[string]any {
		if s == nil {
			return map[string]any{}
		}
		return s
	}
	if len(req.Outcomes) == 0 {
		return map[string]any{
			"type":       "object",
			"required":   []any{"data"},
			"properties": map[string]any{"data": orEmpty(req.Output)},
		}
	}
	var names, data []any
	for _, o := range req.Outcomes {
		names = append(names, o.Name)
		data = append(data, orEmpty(o.Schema))
	}
	return map[string]any{
		"type":     "object",
		"required": []any{"outcome", "data"},
		"properties": map[string]any{
			"outcome": map[string]any{"enum": names},
			"data":    map[string]any{"anyOf": data},
		},
	}
}

// mcpConfig writes the servers as a Claude Code MCP config file and returns
// its path.
func mcpConfig(servers []*harness.Server) (string, error) {
	entries := map[string]any{}
	for _, s := range servers {
		switch s.Transport {
		case harness.Stdio:
			env := map[string]string{}
			for _, v := range s.Env {
				name, value, _ := strings.Cut(v, "=")
				env[name] = value
			}
			entries[s.Name] = map[string]any{"type": "stdio", "command": s.Command[0], "args": s.Command[1:], "env": env}
		case harness.HTTP, harness.SSE:
			headers := map[string]string{}
			for k := range s.Headers {
				headers[k] = s.Headers.Get(k)
			}
			entry := map[string]any{"type": string(s.Transport), "url": s.URL, "headers": headers}
			if o := s.OAuth; o != nil {
				oauth := map[string]any{}
				if o.ClientID != "" {
					oauth["clientId"] = o.ClientID
				}
				if o.CallbackPort != 0 {
					oauth["callbackPort"] = o.CallbackPort
				}
				entry["oauth"] = oauth
			}
			entries[s.Name] = entry
		}
	}
	data, err := json.Marshal(map[string]any{"mcpServers": entries})
	if err != nil {
		return "", err
	}
	f, err := os.CreateTemp("", "awf-mcp-*.json")
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, err := f.Write(data); err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// tools lists the Claude Code names of the tools the servers grant, and of
// the tools they deny.
func tools(servers []*harness.Server) (allowed, denied []string) {
	for _, s := range servers {
		if s.Grant.All {
			allowed = append(allowed, "mcp__"+s.Name)
			for _, d := range s.Grant.Deny {
				denied = append(denied, tool(s.Name, d))
			}
		}
		for _, name := range s.Grant.Names {
			allowed = append(allowed, tool(s.Name, name))
		}
	}
	return allowed, denied
}

func tool(server, name string) string {
	return "mcp__" + server + "__" + name
}
