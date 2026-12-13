package native

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strings"

	"github.com/dwwescalelol/awf-cli/internal/build"
	"github.com/dwwescalelol/awf-cli/internal/harness"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var errToolTimeout = errors.New("tool call reached the server's timeout")

// Session is a connection to one MCP server.
type Session interface {
	// List returns the tools the server offers.
	List(ctx context.Context) ([]*mcp.Tool, error)
	// Call calls one of the server's tools.
	Call(ctx context.Context, tool string, args any) (*mcp.CallToolResult, error)
	Close() error
}

// Connect opens a session with a server over the MCP Go SDK.
func Connect(ctx context.Context, s *harness.Server) (Session, error) {
	var t mcp.Transport
	switch s.Transport {
	case harness.Stdio:
		cmd := exec.Command(s.Command[0], s.Command[1:]...)
		cmd.Env = append(os.Environ(), s.Env...)
		t = &mcp.CommandTransport{Command: cmd}
	case harness.HTTP:
		t = &mcp.StreamableClientTransport{Endpoint: s.URL, HTTPClient: withHeaders(s.Headers)}
	case harness.SSE:
		t = &mcp.SSEClientTransport{Endpoint: s.URL, HTTPClient: withHeaders(s.Headers)}
	default:
		return nil, fmt.Errorf("mcp/%s: unknown transport %q", s.Name, s.Transport)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "awf", Version: build.Version}, nil)
	cs, err := client.Connect(ctx, t, nil)
	if err != nil {
		return nil, fmt.Errorf("mcp/%s: %w", s.Name, err)
	}
	return session{cs: cs, name: s.Name}, nil
}

type session struct {
	cs   *mcp.ClientSession
	name string
}

func (s session) List(ctx context.Context) ([]*mcp.Tool, error) {
	var tools []*mcp.Tool
	for tool, err := range s.cs.Tools(ctx, nil) {
		if err != nil {
			return nil, fmt.Errorf("mcp/%s: %w", s.name, err)
		}
		tools = append(tools, tool)
	}
	return tools, nil
}

func (s session) Call(ctx context.Context, tool string, args any) (*mcp.CallToolResult, error) {
	return s.cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
}

func (s session) Close() error { return s.cs.Close() }

// call runs one tool call under the server's timeout.
func call(ctx context.Context, sess Session, s *harness.Server, tool string, args any) (*mcp.CallToolResult, error) {
	if s.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, s.Timeout)
		defer cancel()
	}
	res, err := sess.Call(ctx, tool, args)
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, errToolTimeout
	}
	return res, err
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
