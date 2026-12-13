package run

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dwwescalelol/awf-cli/internal/awf"
)

var ErrNoClaude = errors.New("claude not found on PATH, install Claude Code or run with --api")

// Agent runs a whole attempt at a task. The agent owns the model loop, the
// tool calls and the turn limit.
type Agent interface {
	Attempt(ctx context.Context, req AgentRequest) (AgentResult, error)
}

// Agents resolves an OpenAWF model, written provider/name, and an effort to
// an Agent. It returns ErrNoProvider for a provider it does not serve.
type Agents interface {
	Resolve(model, effort string) (Agent, error)
}

// AgentRequest is one attempt at a task.
type AgentRequest struct {
	Task   *awf.Task
	System string
	Prompt string
	// Schema is the JSON Schema of the attempt's result.
	Schema map[string]any
	// Session is the session to resume, or empty for a new one.
	Session string
	servers map[string]*connector
	// records is the file the record tool appends to, and recorder the
	// command that serves it. Both are empty when the attempt records
	// nothing.
	records  string
	recorder []string
}

// AgentResult is how an attempt ended.
type AgentResult struct {
	// Session is the attempt's session, which a later attempt can resume.
	Session string
	// Result is the value the agent reported, which matches the request's
	// schema.
	Result any
	Usage  Usage
}

// Claude runs attempts in headless Claude Code, claude -p, on the user's
// Claude Code login. It serves the anthropic provider.
type Claude struct {
	// Path is the claude binary. When empty, claude is looked up on PATH.
	Path string
}

func (c Claude) Resolve(model, effort string) (Agent, error) {
	provider, name, ok := strings.Cut(model, "/")
	if !ok || provider != "anthropic" {
		return nil, fmt.Errorf("%s: %w %q", model, ErrNoProvider, provider)
	}
	path := c.Path
	if path == "" {
		var err error
		if path, err = exec.LookPath("claude"); err != nil {
			return nil, fmt.Errorf("%s: %w", model, ErrNoClaude)
		}
	}
	return claudeAgent{path: path, model: name, effort: effort}, nil
}

type claudeAgent struct {
	path   string
	model  string
	effort string
}

// claudeOutput is what claude -p --output-format json prints.
type claudeOutput struct {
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

func (a claudeAgent) Attempt(ctx context.Context, req AgentRequest) (AgentResult, error) {
	schema, err := json.Marshal(req.Schema)
	if err != nil {
		return AgentResult{}, err
	}
	// Built-in tools are off. The task gets only the MCP tools its uses
	// grants.
	args := []string{
		"-p",
		"--output-format", "json",
		"--model", a.model,
		"--system-prompt", req.System,
		"--json-schema", string(schema),
		"--strict-mcp-config",
		"--tools", "",
	}
	if a.effort != "" {
		args = append(args, "--effort", a.effort)
	}
	if req.Task.MaxTurns > 0 {
		args = append(args, "--max-turns", strconv.Itoa(req.Task.MaxTurns))
	}
	if req.Session != "" {
		args = append(args, "--resume", req.Session)
	}
	if len(req.Task.Uses) > 0 || req.records != "" {
		config, err := mcpConfig(req)
		if err != nil {
			return AgentResult{}, err
		}
		defer os.Remove(config)
		args = append(args, "--mcp-config", config)
		allowed, denied := claudeTools(req.Task)
		if req.records != "" {
			allowed = append(allowed, claudeTool(recordServer, recordTool), claudeTool(recordServer, confirmTool))
		}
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
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	runErr := cmd.Run()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return AgentResult{}, ErrTimeout
	}

	var out claudeOutput
	if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
		if runErr != nil {
			return AgentResult{}, fmt.Errorf("claude: %w: %s", runErr, strings.TrimSpace(stderr.String()))
		}
		return AgentResult{}, fmt.Errorf("claude: unreadable output: %w", err)
	}
	res := AgentResult{
		Session: out.SessionID,
		Result:  out.StructuredOutput,
		Usage: Usage{
			InputTokens:  out.Usage.InputTokens + out.Usage.CacheCreation + out.Usage.CacheRead,
			OutputTokens: out.Usage.OutputTokens,
			Turns:        out.NumTurns,
			Cost:         out.TotalCostUSD,
		},
	}
	switch {
	case out.Subtype == "error_max_turns":
		return res, ErrMaxTurns
	case out.IsError || out.Subtype != "success":
		return res, fmt.Errorf("claude: %s: %s", out.Subtype, out.Result)
	case out.StructuredOutput == nil:
		return res, ErrNoResult
	}
	return res, nil
}

// mcpConfig writes the task's servers, and the record server when the
// attempt records, as a Claude Code MCP config file and returns its path.
func mcpConfig(req AgentRequest) (string, error) {
	entries := map[string]any{}
	if req.records != "" {
		args := slices.Clone(req.recorder[1:])
		args = append(args, "--file", req.records)
		for _, m := range req.Task.Made() {
			args = append(args, "--artifact", m.Artifact.Name)
		}
		entries[recordServer] = map[string]any{"type": "stdio", "command": req.recorder[0], "args": args}
	}
	for _, u := range req.Task.Uses {
		c, ok := req.servers[u.Server.Name]
		if !ok {
			return "", fmt.Errorf("mcp/%s: not prepared", u.Server.Name)
		}
		switch c.server.Transport {
		case awf.Stdio:
			env := map[string]string{}
			for _, v := range c.env {
				name, value, _ := strings.Cut(v, "=")
				env[name] = value
			}
			entries[u.Server.Name] = map[string]any{"type": "stdio", "command": c.command[0], "args": c.command[1:], "env": env}
		case awf.HTTP, awf.SSE:
			headers := map[string]string{}
			for k := range c.headers {
				headers[k] = c.headers.Get(k)
			}
			kind := "http"
			if c.server.Transport == awf.SSE {
				kind = "sse"
			}
			entry := map[string]any{"type": kind, "url": c.server.URL, "headers": headers}
			if o := c.server.OAuth; o != nil {
				oauth := map[string]any{}
				if o.ClientID != "" {
					oauth["clientId"] = o.ClientID
				}
				if o.CallbackPort != 0 {
					oauth["callbackPort"] = o.CallbackPort
				}
				entry["oauth"] = oauth
			}
			entries[u.Server.Name] = entry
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

// claudeTools lists the Claude Code names of the MCP tools a task's uses
// grants, and of the tools its servers deny.
func claudeTools(t *awf.Task) (allowed, denied []string) {
	for _, u := range t.Uses {
		s := u.Server
		switch {
		case u.Tool != nil:
			if s.Permits(u.Tool.Name) {
				allowed = append(allowed, claudeTool(s.Name, u.Tool.Name))
			}
		case s.Allow.All:
			allowed = append(allowed, "mcp__"+s.Name)
			for _, d := range s.Deny {
				denied = append(denied, claudeTool(s.Name, d))
			}
		default:
			for _, name := range s.Allow.Names {
				if s.Permits(name) {
					allowed = append(allowed, claudeTool(s.Name, name))
				}
			}
		}
	}
	return allowed, denied
}

func claudeTool(server, tool string) string {
	return "mcp__" + server + "__" + tool
}
