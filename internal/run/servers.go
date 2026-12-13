package run

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/dwwescalelol/awf-cli/internal/awf"
	"github.com/dwwescalelol/awf-cli/internal/harness"
)

var (
	ErrNoVariable = errors.New("no value for the variable")
	ErrNoRunner   = errors.New("no runner for the package registry")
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

// prepare resolves a server's placeholders and works out how to start it,
// per runner section 3.2. The server it returns grants no tools.
func prepare(s *awf.MCPServer) (*harness.Server, error) {
	missing := map[string]bool{}
	out := &harness.Server{
		Name:      s.Name,
		Transport: harness.Transport(s.Transport),
		URL:       s.URL,
		Headers:   http.Header{},
		Timeout:   time.Duration(s.Timeout) * time.Millisecond,
	}
	switch {
	case s.Command != "":
		out.Command = []string{s.Command}
	case s.Package != nil:
		run, ok := packageRunners[s.Package.RegistryType]
		if !ok {
			return nil, fmt.Errorf("mcp/%s: %w %q", s.Name, ErrNoRunner, s.Package.RegistryType)
		}
		out.Command = run(s.Package)
	}
	for _, a := range s.Args {
		out.Command = append(out.Command, expand(a, missing))
	}
	for _, v := range s.Env {
		out.Env = append(out.Env, v.Name+"="+expand(v.Value, missing))
	}
	for _, h := range s.Headers {
		out.Headers.Set(h.Name, expand(h.Value, missing))
	}
	if o := s.OAuth; o != nil {
		out.OAuth = &harness.OAuth{ClientID: o.ClientID, Scopes: o.Scopes, CallbackPort: o.CallbackPort, MetadataURL: o.MetadataURL}
	}
	if len(missing) > 0 {
		var names []string
		for name := range missing {
			names = append(names, name)
		}
		slices.Sort(names)
		return nil, fmt.Errorf("mcp/%s: %w %s", s.Name, ErrNoVariable, strings.Join(names, ", "))
	}
	return out, nil
}

var packageRunners = map[string]func(p *awf.Package) []string{
	"npm":  func(p *awf.Package) []string { return []string{"npx", "-y", p.Identifier + "@" + p.Version} },
	"pypi": func(p *awf.Package) []string { return []string{"uvx", p.Identifier + "==" + p.Version} },
	"oci": func(p *awf.Package) []string {
		return []string{"docker", "run", "-i", "--rm", p.Identifier + ":" + p.Version}
	},
}

// granted returns the servers a task's uses names, each with the tools the
// task is granted on it, per runner section 7. prepared holds each server
// with its placeholders resolved.
func granted(t *awf.Task, prepared map[string]*harness.Server) []*harness.Server {
	var out []*harness.Server
	byName := map[string]*harness.Server{}
	for _, u := range t.Uses {
		s := u.Server
		g, ok := byName[s.Name]
		if !ok {
			p := *prepared[s.Name]
			g = &p
			byName[s.Name] = g
			out = append(out, g)
		}
		switch {
		case u.Tool != nil:
			if s.Permits(u.Tool.Name) && !slices.Contains(g.Grant.Names, u.Tool.Name) {
				g.Grant.Names = append(g.Grant.Names, u.Tool.Name)
			}
		case s.Allow.All:
			g.Grant.All, g.Grant.Deny = true, s.Deny
		default:
			for _, name := range s.Allow.Names {
				if s.Permits(name) && !slices.Contains(g.Grant.Names, name) {
					g.Grant.Names = append(g.Grant.Names, name)
				}
			}
		}
	}
	return out
}
