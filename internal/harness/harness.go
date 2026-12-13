// Package harness is the port between the runner and the harnesses that run
// its attempts, per the OpenAWF Runner 0.1.0 document, section 14. A harness
// runs the agent of one attempt: it calls the model, exposes and checks the
// tools it is given, calls their MCP servers, enforces max-turns and each
// server's timeout, reports each tool call, and returns the result.
package harness

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"
)

var (
	ErrNoProvider = errors.New("no harness for the provider")
	ErrMaxTurns   = errors.New("reached max-turns")
	ErrNoResult   = errors.New("ended without reporting a result")
	ErrNotGranted = errors.New("tool not granted to the task")
	ErrOAuth      = errors.New("the harness does not perform oauth authorization")
)

// Harness serves the models of one or more providers.
type Harness interface {
	// Resolve returns the agent that runs model, written provider/name, at
	// effort. It returns an error wrapping ErrNoProvider for a provider it
	// does not serve.
	Resolve(model, effort string) (Agent, error)
}

// Agent runs attempts on one model.
type Agent interface {
	// Check reports whether the agent can connect to a server, per runner
	// section 3.2.
	Check(s *Server) error
	// Attempt runs one attempt. It returns when the agent reports a result,
	// fails, or ctx ends.
	Attempt(ctx context.Context, req Request) (Result, error)
}

// Request is what the runner gives a harness for one attempt, per runner
// section 14.1.
type Request struct {
	System string
	Prompt string
	// Outcomes are the task's outcomes. A task without outcomes has Output
	// instead.
	Outcomes []Outcome
	Output   map[string]any
	// Servers are the servers the task is granted tools of, with their
	// placeholders resolved.
	Servers  []*Server
	MaxTurns int
	// Session is the session to resume, or empty for a new one.
	Session string
	// Report receives each tool call as it ends, per runner section 14.3.
	// It may be nil.
	Report func(ToolCall)
}

// Outcome is one outcome a task may report, and the schema of its data.
type Outcome struct {
	Name   string
	Schema map[string]any
}

// Result is how an attempt ended, per runner section 14.4.
type Result struct {
	// Outcome names the reported outcome, or is empty for a task without
	// outcomes.
	Outcome string
	// Data is the result with its outcome removed. The runner checks it.
	Data any
	// Session is the attempt's session, which a later attempt can resume.
	Session string
	Usage   Usage
}

// Usage is the token usage of an attempt, summed over its turns.
type Usage struct {
	InputTokens  int `json:"inputTokens"`
	OutputTokens int `json:"outputTokens"`
	Turns        int `json:"turns"`
	// Cost is the attempt's cost in US dollars, when the provider reports
	// one.
	Cost float64 `json:"costUsd,omitempty"`
}

// Transport is how a harness connects to a server.
type Transport string

const (
	Stdio Transport = "stdio"
	HTTP  Transport = "http"
	SSE   Transport = "sse"
)

// Server is an MCP server with its placeholders resolved, and the tools an
// attempt is granted on it.
type Server struct {
	Name      string
	Transport Transport
	// Command starts a stdio server, and Env holds NAME=value pairs added
	// to its environment.
	Command []string
	Env     []string
	URL     string
	Headers http.Header
	OAuth   *OAuth
	// Timeout caps one tool call, or is zero for none.
	Timeout time.Duration
	Grant   Grant
}

// OAuth configures the OAuth client of an http or sse server.
type OAuth struct {
	ClientID     string
	Scopes       []string
	CallbackPort int
	MetadataURL  string
}

// Grant is the tools of a server an attempt may call: every tool but those
// Deny lists when All is set, and each tool Names lists.
type Grant struct {
	All   bool
	Deny  []string
	Names []string
}

// Permits reports whether the grant lets the agent call a tool.
func (g Grant) Permits(tool string) bool {
	return g.All && !slices.Contains(g.Deny, tool) || slices.Contains(g.Names, tool)
}

// Call states: how a tool call ended.
const (
	Refused  = "refused"
	Failed   = "failed"
	Returned = "returned"
)

// ToolCall is one tool call of an attempt, reported as it ends.
type ToolCall struct {
	// Tool is the qualified tool name, server/tool, or the name the agent
	// called when it names no granted tool.
	Tool   string `json:"tool"`
	Args   any    `json:"args,omitempty"`
	Status string `json:"status"`
	// Content is what the call returned, or why it was refused or failed.
	Content string `json:"content,omitempty"`
}

// Qualified returns the qualified name of a server's tool.
func Qualified(server, tool string) string {
	return server + "/" + tool
}
