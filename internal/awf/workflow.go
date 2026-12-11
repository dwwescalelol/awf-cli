package awf

import (
	"slices"

	"github.com/dwwescalelol/awf-cli/internal/version"
)

type Workflow struct {
	Name      string
	Summary   string
	Model     []string
	Effort    string
	Version   version.Version
	Start     *State
	States    []*State
	Servers   []*MCPServer
	Artifacts []*Artifact
}

type State struct {
	Task *Task
	Out  []Edge
}

func (s *State) IsTerminal() bool {
	return len(s.Out) == 0
}

type Edge struct {
	On      *Outcome
	To      *State
	Retries *int
	Session Session
}

type Task struct {
	Name      string
	Version   version.Version
	Summary   string
	Model     []string
	Effort    string
	MaxTurns  int
	Timeout   int
	Input     map[string]any
	Output    map[string]any
	Outcomes  []Outcome
	Uses      []Use
	Artifacts []*Artifact
	System    string
	Body      string
}

type MCPServer struct {
	Name      string
	Transport Transport
	Command   string
	Package   *Package
	Args      []string
	Env       []Var
	URL       string
	Headers   []Var
	OAuth     *OAuth
	Allow     Tools
	Deny      []string
	Timeout   int
	Tools     []*Tool
}

// Tool is a tool of a server that the document names, in a task's uses or in
// the server's artifacts.
type Tool struct {
	Name      string
	Server    *MCPServer
	Artifacts []*Artifact
}

// String returns the qualified tool name <server>/<tool>.
func (t *Tool) String() string {
	return t.Server.Name + "/" + t.Name
}

// Artifact is one declaration of an artifact. A task or tool that uses the
// workflow's artifact holds the workflow's declaration.
type Artifact struct {
	Name      string
	Placement string
}

// Made is an artifact a task's session creates, and the tool whose calls
// create it, or nil when the session creates it through no tool.
type Made struct {
	Artifact *Artifact
	Tool     *Tool
}

// Made lists the artifacts the task's session creates: its own, then those of
// every tool its uses grants. When two give the same name, the task's own
// applies over a tool's.
func (t *Task) Made() []Made {
	out := make([]Made, 0, len(t.Artifacts))
	given := func(name string) bool {
		return slices.ContainsFunc(out, func(m Made) bool { return m.Artifact.Name == name })
	}
	for _, a := range t.Artifacts {
		out = append(out, Made{Artifact: a})
	}
	for _, u := range t.Uses {
		for _, tool := range u.Tools() {
			for _, a := range tool.Artifacts {
				if !given(a.Name) {
					out = append(out, Made{Artifact: a, Tool: tool})
				}
			}
		}
	}
	return out
}

// Permits reports whether the server lets a task call the tool: allow lists
// it, or allows every tool, and deny does not list it.
func (s *MCPServer) Permits(tool string) bool {
	if slices.Contains(s.Deny, tool) {
		return false
	}
	return s.Allow.All || slices.Contains(s.Allow.Names, tool)
}

// Package is a published package that provides a stdio server.
type Package struct {
	RegistryType string
	Identifier   string
	Version      string
	FileSHA256   string
}

type OAuth struct {
	ClientID     string
	Scopes       []string
	CallbackPort int
	MetadataURL  string
}

// Var is one member of an object of strings, such as env or headers.
type Var struct {
	Name  string
	Value string
}

type Tools struct {
	All   bool
	Names []string
}

// Use is what one entry of a task's uses grants: every tool Server allows
// when Tool is nil, or the one tool Tool.
type Use struct {
	Server *MCPServer
	Tool   *Tool
}

// String returns the entry as written: the server name, or the qualified
// tool name <server>/<tool>.
func (u Use) String() string {
	if u.Tool == nil {
		return u.Server.Name
	}
	return u.Tool.String()
}

// Tools returns the named tools the entry grants: Tool, or every tool of
// Server.
func (u Use) Tools() []*Tool {
	if u.Tool == nil {
		return u.Server.Tools
	}
	return []*Tool{u.Tool}
}

// Outcome is a named result a task may report, with the JSON Schema of the
// data it returns.
type Outcome struct {
	Name   string
	Schema map[string]any
}

type Session string

const (
	// Fresh starts the task in a new agent session.
	Fresh Session = "fresh"
	// Resume continues the target task's own previous session.
	Resume Session = "resume"
)

type Transport string

const (
	Stdio Transport = "stdio"
	HTTP  Transport = "http"
	SSE   Transport = "sse"
)
