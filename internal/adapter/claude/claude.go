// Package claude exports an AWF manifest as a Claude Code plugin.
//
// A workflow becomes one plugin. Each task becomes a subagent of the same
// name. A skill named after the workflow walks the orchestration, calling one
// subagent per task. The workflow's MCP servers go to .mcp.json.
package claude

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/dwwescalelol/awf-cli/internal/adapter"
	"github.com/dwwescalelol/awf-cli/internal/manifest"
	"github.com/goccy/go-yaml"
)

// Adapter converts between AWF manifests and Claude Code plugins.
type Adapter struct{}

var (
	_ adapter.Exporter = Adapter{}
	_ adapter.Importer = Adapter{}
)

type export struct {
	files  []adapter.File
	losses []adapter.Loss
}

func (e *export) lose(path, reason string) {
	e.losses = append(e.losses, adapter.Loss{Path: path, Reason: reason})
}

func (e *export) add(path string, data []byte) {
	e.files = append(e.files, adapter.File{Path: path, Data: data})
}

func (e *export) addJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	e.add(path, append(data, '\n'))
	return nil
}

func (Adapter) ExportWorkflow(doc *manifest.Workflow) ([]adapter.File, []adapter.Loss, error) {
	e := &export{}
	if err := e.addJSON(".claude-plugin/plugin.json", plugin{Name: doc.Name, Version: doc.Version.String(), Description: doc.Summary}); err != nil {
		return nil, nil, err
	}
	if doc.Effort != "" {
		e.lose("effort", "Claude Code has no per-plugin effort")
	}
	extensions(e, "", doc.Extensions)

	names := sortedKeys(doc.Tasks)
	for _, name := range names {
		entry := doc.Tasks[name]
		if entry.Task == nil {
			return nil, nil, fmt.Errorf("tasks/%s: not bundled, export a sealed workflow", name)
		}
		t := *entry.Task
		if t.Model == nil {
			t.Model = doc.Model
		}
		if t.Effort == "" {
			t.Effort = doc.Effort
		}
		data, err := agent(e, "tasks/"+name, name, &t, doc.MCP)
		if err != nil {
			return nil, nil, err
		}
		e.add("agents/"+name+".md", data)
	}

	body := orchestrator(e, doc, names)
	data, err := skill(frontmatter{Name: doc.Name, Description: describe(doc.Summary, "Run the "+doc.Name+" workflow.")}, body)
	if err != nil {
		return nil, nil, err
	}
	e.add("skills/"+doc.Name+"/SKILL.md", data)

	if len(doc.MCP) > 0 {
		if err := e.addJSON(".mcp.json", mcpConfig{Servers: servers(e, doc.MCP)}); err != nil {
			return nil, nil, err
		}
	}
	e.add("README.md", readme(doc.Name, e.losses))
	return e.files, e.losses, nil
}

func (Adapter) ExportTask(name string, doc *manifest.TaskDocument) ([]adapter.File, []adapter.Loss, error) {
	e := &export{}
	if err := e.addJSON(".claude-plugin/plugin.json", plugin{Name: name, Version: doc.Version.String(), Description: doc.Summary}); err != nil {
		return nil, nil, err
	}
	data, err := agent(e, "", name, &doc.Task, nil)
	if err != nil {
		return nil, nil, err
	}
	e.add("agents/"+name+".md", data)
	e.add("README.md", readme(name, e.losses))
	return e.files, e.losses, nil
}

type plugin struct {
	Name        string `json:"name"`
	Version     string `json:"version,omitempty"`
	Description string `json:"description,omitempty"`
}

type frontmatter struct {
	Name        string `yaml:"name"`
	Description string `yaml:"description"`
	Model       string `yaml:"model,omitempty"`
	Tools       string `yaml:"tools,omitempty"`
}

func skill(fm frontmatter, body string) ([]byte, error) {
	front, err := yaml.Marshal(fm)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	b.WriteString("---\n")
	b.Write(front)
	b.WriteString("---\n\n")
	b.WriteString(body)
	return b.Bytes(), nil
}

func describe(summary, fallback string) string {
	if summary != "" {
		return summary
	}
	return fallback
}

// agent writes a task as a subagent. Its body holds the task's system, its
// request and the result it must return.
func agent(e *export, path, name string, t *manifest.Task, mcp map[string]manifest.MCPServer) ([]byte, error) {
	at := func(field string) string {
		if path == "" {
			return field
		}
		return path + "/" + field
	}
	fm := frontmatter{Name: name, Description: describe(t.Summary, "Run the "+name+" task.")}
	if len(t.Model) > 0 {
		model, ok := strings.CutPrefix(t.Model[0], "anthropic/")
		if ok {
			fm.Model = model
		} else {
			e.lose(at("model"), t.Model[0]+" is not an Anthropic model")
		}
		if len(t.Model) > 1 {
			e.lose(at("model"), "Claude Code has no fallback chain, only "+t.Model[0]+" is kept")
		}
	}
	if t.Effort != "" {
		e.lose(at("effort"), "a subagent has no effort setting")
	}
	if t.MaxTurns != 0 {
		e.lose(at("max-turns"), "a subagent has no turn limit")
	}
	if t.Timeout != 0 {
		e.lose(at("timeout"), "a subagent has no timeout")
	}
	if len(t.Artifacts) > 0 {
		e.lose(at("artifacts"), "the subagent is not given artifact tags")
	}
	extensions(e, path, t.Extensions)
	fm.Tools = strings.Join(tools(t.Uses, mcp), ", ")

	var b strings.Builder
	if t.System != "" {
		b.WriteString(strings.TrimSpace(string(t.System)) + "\n\n")
	}
	b.WriteString("## Request\n\n")
	b.WriteString(strings.TrimSpace(string(t.Body)) + "\n")
	if t.Input != nil {
		b.WriteString("\n## Input\n\nYour prompt is a JSON object that matches this schema. `{{field}}` in the request stands for that field of the input.\n\n")
		if err := schemaBlock(&b, t.Input); err != nil {
			return nil, err
		}
	}
	if err := result(&b, t.Output); err != nil {
		return nil, err
	}
	if !t.Output.IsZero() {
		e.lose(at("output"), "Claude Code does not enforce the result schema")
	}
	return skill(fm, b.String())
}

func result(b *strings.Builder, out manifest.Output) error {
	switch {
	case out.Outcomes != nil:
		b.WriteString("\n## Result\n\nEnd with only a JSON object: `outcome` set to one of the outcomes below, plus the fields of that outcome's schema.\n\n")
		for _, o := range out.Outcomes {
			fmt.Fprintf(b, "### %s\n\n", o.Name)
			if err := schemaBlock(b, o.Schema); err != nil {
				return err
			}
		}
	case out.Schema != nil:
		b.WriteString("\n## Result\n\nEnd with only a JSON object that matches this schema.\n\n")
		return schemaBlock(b, out.Schema)
	}
	return nil
}

func schemaBlock(b *strings.Builder, schema map[string]any) error {
	data, err := json.MarshalIndent(schema, "", "  ")
	if err != nil {
		return err
	}
	b.WriteString("```json\n")
	b.Write(data)
	b.WriteString("\n```\n\n")
	return nil
}

// tools turns a task's uses into Claude Code tool names. A server name grants
// the tools its allow list names, or the whole server.
func tools(uses []string, mcp map[string]manifest.MCPServer) []string {
	var out []string
	for _, use := range uses {
		server, tool, ok := strings.Cut(use, "/")
		if ok {
			out = append(out, "mcp__"+server+"__"+tool)
			continue
		}
		srv := mcp[server]
		if srv.Allow != nil && !srv.Allow.All {
			for _, name := range srv.Allow.Names {
				out = append(out, "mcp__"+server+"__"+name)
			}
			continue
		}
		out = append(out, "mcp__"+server)
	}
	return out
}

func orchestrator(e *export, doc *manifest.Workflow, names []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", doc.Name)
	if doc.Summary != "" {
		b.WriteString(doc.Summary + "\n\n")
	}
	fmt.Fprintf(&b, "Run this workflow as a state machine. Each task is the subagent of the same name. Start at `%s` with the user's request as its input. Call the task's subagent with its input as JSON. The subagent ends with a JSON result: `outcome` plus data. Follow the row for that task and outcome, and pass the data, without `outcome`, as the next task's input. An attempt fails when its result names no listed outcome or misses that outcome's schema. A failed attempt of the next task is retried up to the row's retries, and a blank means no limit. When the retries run out, the run stops. The run ends at a task with no row.\n\n", doc.Start)
	b.WriteString("| Task | Outcome | Next | Retries |\n| --- | --- | --- | --- |\n")
	for _, name := range names {
		node, ok := doc.Orchestration[name]
		if !ok || node.Edge == nil && node.Branch == nil {
			continue
		}
		if node.Edge != nil {
			b.WriteString(row(e, name, "", *node.Edge))
			continue
		}
		for _, outcome := range sortedKeys(node.Branch) {
			b.WriteString(row(e, name, outcome, node.Branch[outcome]))
		}
	}
	return b.String()
}

func row(e *export, task, outcome string, edge manifest.Edge) string {
	path := "orchestration/" + task
	if outcome != "" {
		path += "/" + outcome
	}
	if edge.Session == manifest.Resume {
		e.lose(path, "session: resume runs as a fresh subagent")
	}
	extensions(e, path, edge.Extensions)
	retries := ""
	if edge.Retries != nil {
		retries = fmt.Sprint(*edge.Retries)
	}
	if outcome == "" {
		outcome = "any"
	}
	return fmt.Sprintf("| `%s` | `%s` | `%s` | %s |\n", task, outcome, edge.Task, retries)
}

type mcpConfig struct {
	Servers map[string]mcpServer `json:"mcpServers"`
}

type mcpServer struct {
	Type    string            `json:"type"`
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
}

// packageRunners maps a package registry to the command that runs a package
// from it.
var packageRunners = map[string]func(p *manifest.Package) []string{
	"npm":  func(p *manifest.Package) []string { return []string{"npx", "-y", p.Identifier + "@" + p.Version} },
	"pypi": func(p *manifest.Package) []string { return []string{"uvx", p.Identifier + "==" + p.Version} },
}

func servers(e *export, mcp map[string]manifest.MCPServer) map[string]mcpServer {
	out := make(map[string]mcpServer, len(mcp))
	for _, name := range sortedKeys(mcp) {
		srv := mcp[name]
		path := "mcp/" + name
		s := mcpServer{Type: srv.Type, Command: srv.Command, Args: srv.Args, Env: stringMap(srv.Env), URL: srv.URL, Headers: stringMap(srv.Headers)}
		if srv.Package != nil {
			if run, ok := packageRunners[srv.Package.RegistryType]; ok {
				cmd := run(srv.Package)
				s.Command, s.Args = cmd[0], append(cmd[1:], srv.Args...)
			} else {
				e.lose(path+"/package", "no runner for registry "+srv.Package.RegistryType)
			}
		}
		if srv.OAuth != nil {
			e.lose(path+"/oauth", ".mcp.json has no OAuth client settings")
		}
		if len(srv.Deny) > 0 {
			e.lose(path+"/deny", "subagent tools only allow")
		}
		if srv.Timeout != 0 {
			e.lose(path+"/timeout", ".mcp.json has no per-server timeout")
		}
		if len(srv.Artifacts) > 0 {
			e.lose(path+"/artifacts", "the subagent is not given artifact tags")
		}
		extensions(e, path, srv.Extensions)
		out[name] = s
	}
	return out
}

func stringMap(m manifest.StringMap) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for _, kv := range m {
		out[kv.Key] = kv.Value
	}
	return out
}

func extensions(e *export, path string, ext manifest.Extensions) {
	for _, item := range ext {
		key := fmt.Sprint(item.Key)
		if path != "" {
			key = path + "/" + key
		}
		e.lose(key, "extension keys are not exported")
	}
}

func readme(name string, losses []adapter.Loss) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\nA Claude Code plugin exported from the OpenAWF document %s.\n", name, name)
	if len(losses) > 0 {
		b.WriteString("\n## Not enforced\n\nClaude Code cannot carry these fields of the source document.\n\n")
		for _, l := range losses {
			fmt.Fprintf(&b, "- `%s`: %s\n", l.Path, l.Reason)
		}
	}
	return []byte(b.String())
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
