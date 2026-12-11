package claude

import (
	"slices"
	"strings"
	"testing"

	"github.com/dwwescalelol/awf-cli/internal/manifest"
)

const workflow = `openawf: 0.1.0
name: review
version: 1.0.0
model: anthropic/claude-sonnet-5
start: check
orchestration:
  check:
    pass: null
    fail:
      task: check
      retries: 1
      session: resume
tasks:
  check:
    timeout: 60
    uses: [git/diff, files]
    input:
      type: object
      properties:
        pr: { type: string }
    body: Review {{pr}}.
    output:
      outcomes:
        pass: { type: object }
        fail: { type: object }
mcp:
  git:
    type: stdio
    package: { registry-type: npm, identifier: git-mcp, version: 1.2.0 }
  files:
    type: http
    url: https://files.example/mcp
    allow: [read]
    x-note: kept
`

func TestExportWorkflow(t *testing.T) {
	doc, err := manifest.Unmarshal([]byte(workflow))
	if err != nil {
		t.Fatal(err)
	}
	files, losses, err := Adapter{}.ExportWorkflow(doc)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, f := range files {
		got[f.Path] = string(f.Data)
	}
	for _, path := range []string{".claude-plugin/plugin.json", "agents/check.md", "skills/review/SKILL.md", ".mcp.json", "README.md"} {
		if _, ok := got[path]; !ok {
			t.Errorf("missing %s", path)
		}
	}
	for _, want := range []string{"model: claude-sonnet-5", "tools: mcp__git__diff, mcp__files__read", "Review {{pr}}.", "### fail"} {
		if !strings.Contains(got["agents/check.md"], want) {
			t.Errorf("agents/check.md lacks %q:\n%s", want, got["agents/check.md"])
		}
	}
	if !strings.Contains(got["skills/review/SKILL.md"], "| `check` | `fail` | `check` | 1 |") {
		t.Errorf("SKILL.md lacks the fail row:\n%s", got["skills/review/SKILL.md"])
	}
	if !strings.Contains(got[".mcp.json"], `"git-mcp@1.2.0"`) {
		t.Errorf(".mcp.json lacks the npm package:\n%s", got[".mcp.json"])
	}

	var paths []string
	for _, l := range losses {
		paths = append(paths, l.Path)
	}
	for _, want := range []string{"tasks/check/timeout", "tasks/check/output", "orchestration/check/fail", "mcp/files/x-note"} {
		if !slices.Contains(paths, want) {
			t.Errorf("losses %v lack %s", paths, want)
		}
	}
}
