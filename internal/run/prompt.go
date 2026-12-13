package run

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/dwwescalelol/awf-cli/internal/awf"
	"github.com/dwwescalelol/awf-cli/internal/prompt"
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

// systemPrompt is the task's system with its parameters replaced, and the
// runner's instructions for artifacts.
func systemPrompt(t *awf.Task, input any, tag Tag, record bool) string {
	var parts []string
	if s := strings.TrimSpace(Substitute(t.System, input)); s != "" {
		parts = append(parts, s)
	}
	if a := artifactInstructions(t, tag, record); a != "" {
		parts = append(parts, a)
	}
	return strings.Join(parts, "\n\n")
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
