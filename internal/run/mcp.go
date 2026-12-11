package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/dwwescalelol/awf-cli/internal/awf"
	"github.com/dwwescalelol/awf-cli/internal/build"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var (
	ErrNoVariable  = errors.New("no value for the variable")
	ErrNoRunner    = errors.New("no runner for the package registry")
	ErrOAuth       = errors.New("oauth servers are not supported yet")
	ErrNotGranted  = errors.New("tool not granted to the task")
	errToolTimeout = errors.New("tool call reached the server's timeout")
)

var placeholder = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// expand replaces each ${NAME} in s with the environment variable's value,
// per spec section 5.4. It reports every variable with no value.
func expand(s string, missing map[string]bool) string {
	return placeholder.ReplaceAllStringFunc(s, func(m string) string {
		name := m[2 : len(m)-1]
		v, ok := os.LookupEnv(name)
		if !ok {
			missing[name] = true
		}
		return v
	})
}

// Tools calls the tools of MCP servers.
type Tools interface {
	// List returns the tools a server offers.
	List(ctx context.Context, server string) ([]*mcp.Tool, error)
	// Call calls one tool of a server.
	Call(ctx context.Context, server, tool string, args any) (*mcp.CallToolResult, error)
	Close() error
}

// connector is a server's settings with placeholders expanded.
type connector struct {
	server  *awf.MCPServer
	command []string
	env     []string
	headers http.Header
}

// prepare expands a server's placeholders and works out how to start it,
// without starting it.
func prepare(s *awf.MCPServer) (*connector, error) {
	missing := map[string]bool{}
	c := &connector{server: s, headers: http.Header{}}
	switch {
	case s.OAuth != nil:
		return nil, fmt.Errorf("mcp/%s: %w", s.Name, ErrOAuth)
	case s.Command != "":
		c.command = []string{s.Command}
	case s.Package != nil:
		run, ok := packageRunners[s.Package.RegistryType]
		if !ok {
			return nil, fmt.Errorf("mcp/%s: %w %q", s.Name, ErrNoRunner, s.Package.RegistryType)
		}
		c.command = run(s.Package)
	}
	for _, a := range s.Args {
		c.command = append(c.command, expand(a, missing))
	}
	for _, v := range s.Env {
		c.env = append(c.env, v.Name+"="+expand(v.Value, missing))
	}
	for _, h := range s.Headers {
		c.headers.Set(h.Name, expand(h.Value, missing))
	}
	if len(missing) > 0 {
		var names []string
		for name := range missing {
			names = append(names, name)
		}
		return nil, fmt.Errorf("mcp/%s: %w %s", s.Name, ErrNoVariable, strings.Join(names, ", "))
	}
	return c, nil
}

var packageRunners = map[string]func(p *awf.Package) []string{
	"npm":  func(p *awf.Package) []string { return []string{"npx", "-y", p.Identifier + "@" + p.Version} },
	"pypi": func(p *awf.Package) []string { return []string{"uvx", p.Identifier + "==" + p.Version} },
	"oci": func(p *awf.Package) []string {
		return []string{"docker", "run", "-i", "--rm", p.Identifier + ":" + p.Version}
	},
}

// sessions connects to MCP servers on first use and keeps the connection for
// the run.
type sessions struct {
	client     *mcp.Client
	connectors map[string]*connector
	open       map[string]*mcp.ClientSession
}

func newSessions(connectors map[string]*connector) *sessions {
	return &sessions{
		client:     mcp.NewClient(&mcp.Implementation{Name: "awf", Version: build.Version}, nil),
		connectors: connectors,
		open:       map[string]*mcp.ClientSession{},
	}
}

func (s *sessions) session(ctx context.Context, server string) (*mcp.ClientSession, error) {
	if cs, ok := s.open[server]; ok {
		return cs, nil
	}
	c, ok := s.connectors[server]
	if !ok {
		return nil, fmt.Errorf("mcp/%s: not prepared", server)
	}
	var t mcp.Transport
	switch c.server.Transport {
	case awf.Stdio:
		cmd := exec.Command(c.command[0], c.command[1:]...)
		cmd.Env = append(os.Environ(), c.env...)
		cmd.Stderr = nil
		t = &mcp.CommandTransport{Command: cmd}
	case awf.HTTP:
		t = &mcp.StreamableClientTransport{Endpoint: c.server.URL, HTTPClient: withHeaders(c.headers)}
	case awf.SSE:
		t = &mcp.SSEClientTransport{Endpoint: c.server.URL, HTTPClient: withHeaders(c.headers)}
	}
	cs, err := s.client.Connect(ctx, t, nil)
	if err != nil {
		return nil, fmt.Errorf("mcp/%s: %w", server, err)
	}
	s.open[server] = cs
	return cs, nil
}

func (s *sessions) List(ctx context.Context, server string) ([]*mcp.Tool, error) {
	cs, err := s.session(ctx, server)
	if err != nil {
		return nil, err
	}
	var tools []*mcp.Tool
	for tool, err := range cs.Tools(ctx, nil) {
		if err != nil {
			return nil, fmt.Errorf("mcp/%s: %w", server, err)
		}
		tools = append(tools, tool)
	}
	return tools, nil
}

func (s *sessions) Call(ctx context.Context, server, tool string, args any) (*mcp.CallToolResult, error) {
	cs, err := s.session(ctx, server)
	if err != nil {
		return nil, err
	}
	if ms := s.connectors[server].server.Timeout; ms > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(ms)*time.Millisecond)
		defer cancel()
	}
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, errToolTimeout
	}
	return res, err
}

func (s *sessions) Close() error {
	var errs []error
	for _, cs := range s.open {
		errs = append(errs, cs.Close())
	}
	return errors.Join(errs...)
}

func withHeaders(h http.Header) *http.Client {
	if len(h) == 0 {
		return nil
	}
	return &http.Client{Transport: headerTransport{h: h, next: http.DefaultTransport}}
}

type headerTransport struct {
	h    http.Header
	next http.RoundTripper
}

func (t headerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	for k, v := range t.h {
		r.Header[k] = v
	}
	return t.next.RoundTrip(r)
}

// toolText renders a tool result as the text the model receives.
func toolText(res *mcp.CallToolResult) string {
	var parts []string
	for _, c := range res.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			parts = append(parts, t.Text)
			continue
		}
		data, _ := json.Marshal(c)
		parts = append(parts, string(data))
	}
	if len(parts) == 0 && res.StructuredContent != nil {
		data, _ := json.Marshal(res.StructuredContent)
		parts = append(parts, string(data))
	}
	return strings.Join(parts, "\n")
}
