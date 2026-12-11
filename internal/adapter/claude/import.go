package claude

// Sources maps a Claude Code plugin onto an AWF workflow.
func (Adapter) Sources() string {
	return `- name, summary, version: .claude-plugin/plugin.json name, description and version. author, keywords, homepage and repository go under metadata.
- tasks: one task per subagent in agents/*.md and per skill in skills/*/SKILL.md that does one piece of work. The task's name is the file's name field. summary is its description.
- system: a subagent's Markdown body is its standing instructions. A skill has no system.
- body: a skill's Markdown body is its request. For a subagent, body is the request its caller sends it. When the body is a subagent's whole prompt, keep it as system and write body as a one-line request to perform that role.
- awf export: a plugin that awf exported has one subagent per task. Text above its ## Request heading is system, and the section under that heading is body. Its ## Input and ## Result sections restate input and outcomes. The skill's transitions table is the orchestration, with its retries column.
- model: a subagent's model. Write sonnet, opus and haiku as the matching anthropic/claude-* model. Leave inherit out.
- uses: a subagent's tools or a skill's allowed-tools. mcp__<server>__<tool> becomes <server>/<tool>, and mcp__<server> becomes <server>. Built-in tools such as Read, Bash and Edit have no OpenAWF field: put them under x-claude-tools on the task.
- orchestration and start: a skill or command that calls the other tasks in order is the orchestrator. Its steps give start and the edges. A step that loops back on failure is a branch with a retry. The orchestrator itself is not a task. When no orchestrator exists, order the tasks as the README or the prompts describe.
- outcomes: a task that reports pass or fail, approve or reject, or similar has one outcome per result. A task with one result has no branch in orchestration.
- input: the fields a task's prompt says it receives.
- mcp: .mcp.json mcpServers, or plugin.json mcpServers. type, command, args, env, url and headers map one to one. An npx or uvx command that runs a published package may become package.
- x-claude: hooks, permissionMode, settings, commands that start no task, and output styles.`
}
