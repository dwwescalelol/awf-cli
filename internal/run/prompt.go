package run

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"strings"

	"github.com/dwwescalelol/awf-cli/internal/awf"
	"github.com/dwwescalelol/awf-cli/internal/prompt"
	"github.com/firebase/genkit/go/ai"
)

// Substitute replaces each prompt parameter in text with its field of input,
// per spec section 4.3.
func Substitute(text string, input any) string {
	fields, _ := input.(map[string]any)
	var b strings.Builder
	for _, p := range prompt.Parse(text) {
		if !p.IsParam() {
			b.WriteString(p.Text)
			continue
		}
		switch v := fields[p.Field].(type) {
		case nil:
		case string:
			b.WriteString(v)
		default:
			data, _ := json.Marshal(v)
			b.Write(data)
		}
	}
	return b.String()
}

// Tag is the artifact tag of a task in a run, per spec section 4.6.
type Tag struct {
	Workflow string
	Version  string
	SHA      string
	Task     string
	Run      string
}

func (t Tag) String() string {
	return fmt.Sprintf("Awf-Workflow: %s@%s\nAwf-Workflow-Sha: %s\nAwf-Task: %s\nAwf-Run: %s", t.Workflow, t.Version, t.SHA, t.Task, t.Run)
}

// artifactInstructions tells the agent to tag each artifact the task makes,
// and, when record is set, to record each one before making it.
func artifactInstructions(t *awf.Task, tag Tag, record bool) string {
	made := t.Made()
	if len(made) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("## Artifacts\n\n")
	if record {
		b.WriteString("You MUST call `" + recordTool + "` before every call that creates or changes an artifact below, with the artifact's name and where it will be. It returns an id. After the creating call, you MUST call `" + confirmTool + "` with that id and the exact location the creating call returned: a path, URL or id. Creating an artifact without a record first is an error.\n\n")
	}
	b.WriteString("Tag every artifact below that you create or change with these lines:\n\n```\n")
	b.WriteString(tag.String())
	b.WriteString("\n```\n")
	for _, m := range made {
		fmt.Fprintf(&b, "\n### %s\n\n", m.Artifact.Name)
		if record && m.Tool != nil {
			fmt.Fprintf(&b, "Created by `%s`. Call `%s` with artifact `%s` before calling `%s`, and `%s` after it.\n\n", m.Tool.Name, recordTool, m.Artifact.Name, m.Tool.Name, confirmTool)
		}
		b.WriteString(strings.TrimSpace(m.Artifact.Placement) + "\n")
	}
	return b.String()
}

const resultPrefix = "awf_result"

var unsafe = regexp.MustCompile(`[^A-Za-z0-9_-]`)

// resultTools are the tools the agent calls to report its result: one per
// outcome, or one for a task without outcomes. It maps each tool name to its
// outcome, empty for a task without outcomes.
func resultTools(t *awf.Task) ([]*ai.ToolDefinition, map[string]string) {
	names := map[string]string{}
	var defs []*ai.ToolDefinition
	add := func(name, outcome, desc string, schema map[string]any) {
		defs = append(defs, &ai.ToolDefinition{Name: name, Description: desc, InputSchema: objectSchema(schema)})
		names[name] = outcome
	}
	if len(t.Outcomes) == 0 {
		add(resultPrefix, "", "Report the task's result and end the task.", t.Output)
		return defs, names
	}
	for i, o := range t.Outcomes {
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

// systemPrompt is the task's system with its parameters replaced, and the
// runner's instructions for results and artifacts.
func systemPrompt(t *awf.Task, input any, tag Tag) string {
	var b strings.Builder
	if s := strings.TrimSpace(Substitute(t.System, input)); s != "" {
		b.WriteString(s + "\n\n")
	}
	b.WriteString("## Result\n\nEnd the task by calling exactly one tool whose name starts with `" + resultPrefix + "`. Its arguments are the task's result.\n")
	if a := artifactInstructions(t, tag, false); a != "" {
		b.WriteString("\n" + a)
	}
	return b.String()
}

// userPrompt is the task's body with its parameters replaced, followed by the
// task's input data.
func userPrompt(t *awf.Task, input any) string {
	body := strings.TrimSpace(Substitute(t.Body, input))
	if input == nil {
		return body
	}
	data, err := json.MarshalIndent(input, "", "  ")
	if err != nil {
		return body
	}
	return body + "\n\n## Input\n\n```json\n" + string(data) + "\n```\n"
}

// agentSystemPrompt is the task's system with its parameters replaced, and
// the runner's instructions for artifacts. The agent's structured output
// carries the result.
func agentSystemPrompt(t *awf.Task, input any, tag Tag, record bool) string {
	var parts []string
	if s := strings.TrimSpace(Substitute(t.System, input)); s != "" {
		parts = append(parts, s)
	}
	if a := artifactInstructions(t, tag, record); a != "" {
		parts = append(parts, a)
	}
	return strings.Join(parts, "\n\n")
}

// resultSchema is the JSON Schema of an agent's result: the outcome and its
// data, or only the data for a task without outcomes. Tool input schemas
// reject anyOf at the top level, so the schema pairs no outcome with its data.
// The runner checks the data against the reported outcome's schema.
func resultSchema(t *awf.Task) map[string]any {
	orEmpty := func(s map[string]any) map[string]any {
		if s == nil {
			return map[string]any{}
		}
		return s
	}
	if len(t.Outcomes) == 0 {
		return map[string]any{
			"type":       "object",
			"required":   []any{"data"},
			"properties": map[string]any{"data": orEmpty(t.Output)},
		}
	}
	var names, data []any
	for _, o := range t.Outcomes {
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
