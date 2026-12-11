package adapter

import (
	"fmt"
	"strings"
)

// Import is what an import prompt needs: the format and path to read, the
// spec version to write, an example document, and the format's sources.
type Import struct {
	Format  string
	Path    string
	Spec    string
	Example []byte
	Sources string
}

// ImportPrompt returns a prompt that has an agent convert the format at
// in.Path into an AWF workflow draft in the store.
func ImportPrompt(in Import) string {
	var b strings.Builder
	fmt.Fprintf(&b, `# Import %[1]s into OpenAWF

Convert the %[1]s source at %[2]s into an OpenAWF %[3]s workflow, and save it as a draft in the awf store.

An OpenAWF workflow is a finite-state machine of tasks. It runs from the task named in start to a task whose orchestration entry is null. Each task is a prompt for an agent: body is the request, system holds standing instructions, input is the JSON Schema of what it receives, and output.outcomes maps each outcome it may report to the JSON Schema of its result. orchestration maps each task to its next task, or to one next task per outcome. mcp declares the MCP servers, and a task's uses names the servers or server/tool pairs it may call.

## Rules

- This is a change of format. Copy every prompt, body and system text word for word. Do not reword, summarise, merge or split them.
- Read orchestration, outcomes and result schemas from the source when it declares them. When it does not, infer them from what the prompts say they do, and keep each result schema to the fields a prompt says it returns.
- Leave artifacts out. Artifacts record the author's intent, and the author adds them.
- Put each setting that has no OpenAWF field under an x-%[4]s key on the object it belongs to, with its value as written in the source. Drop nothing silently.
- Write credentials only as ${NAME} placeholders. Never copy a secret value.
- Write every key in lowercase kebab-case. Write models as provider/name, such as anthropic/claude-sonnet-5.
- Define every task inline under tasks.

## Where each field comes from

%[5]s

## Steps

1. Read every file under %[2]s.
2. Pick the workflow id: the source's name in lowercase kebab-case.
3. Run `+"`awf new workflow <id>`"+`. It prints the path of the draft.
4. Replace the draft with the converted workflow.
5. Run `+"`awf validate workflow <id>`"+`. Fix each problem it reports and run it again until it reports none.
6. Report the id, the draft's path, and every x-%[4]s key you wrote.

Do not run awf seal. The author reviews the draft and seals it.

## Example workflow

`+"```yaml\n", in.Format, in.Path, in.Spec, strings.ToLower(in.Format), strings.TrimSpace(in.Sources))
	b.Write(in.Example)
	if len(in.Example) > 0 && in.Example[len(in.Example)-1] != '\n' {
		b.WriteString("\n")
	}
	b.WriteString("```\n")
	return b.String()
}
