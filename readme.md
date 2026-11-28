# awf

`awf` is a command-line implementation of the [OpenAWF Specification](https://github.com/dwwescalelol/OpenAWF-Specification). OpenAWF describes an agentic workflow as a single document: a finite-state machine of tasks that runs from a start task to a terminal one.

`awf` validates, seals, bundles and renders OpenAWF workflows and tasks. It supports spec version 0.1.0.

## Install

```sh
go install github.com/dwwescalelol/awf-cli/cmd/awf@latest
```

## Documents

A workflow is a `.yaml` file with a top-level `openawf` key. A task is a `.md` file whose YAML frontmatter has an `openawf` key, with the task's instructions in the Markdown body. A workflow can reference a task with `$ref`, either by path or as `[<namespace>#]<id>@<version>`.

A workflow has `openawf`, `name`, `start`, `orchestration` and `tasks`. It also takes `summary`, `model`, `effort`, `metadata`, `license`, `version`, `sha`, `external-version`, `source` and `mcp`.

`orchestration` maps each task to its transition. A transition is `null` for a terminal task, an edge, or a branch that maps each outcome to an edge. An edge is a task name, or an object with `task`, `retries` and `session` (`fresh` or `resume`).

A task has `body`. It also takes `system`, `summary`, `input`, `outcomes` or `output`, `model`, `effort`, `max-turns`, `timeout`, `metadata`, `license`, `uses`, `version`, `sha`, `external-version` and `source`. `outcomes` maps each outcome name to the JSON Schema of the result it returns. A task without outcomes declares its result in `output`. `{{field}}` in `body` or `system` is a prompt parameter that reads a top-level field of `input`.

A model is written `provider/name`, such as `anthropic/claude-sonnet-5`. A list of models is a fallback chain. `effort` is `low`, `medium` or `high`.

`mcp` maps each server name to a server. A server has `type`: `stdio`, `http` or `sse`. A `stdio` server takes `command` or `package`, `args` and `env`. An `http` or `sse` server takes `url`, `headers` and `oauth`. Every server takes `allow` or `deny`, and `timeout`. A task names servers and `<server>/<tool>` names in `uses`. Credentials appear only as `${NAME}` placeholders in `args`, `env` and `headers`.

Keys starting with `x-` are extensions. They are kept by `bundle` and `seal`, and they are hashed.

## Validation

`awf validate` checks structure against the JSON Schema, then the graph, then the sha. It reports an error when:

- `start` names no task, or an edge names a task not in `tasks`.
- A task has no orchestration key, or an orchestration key names no task.
- A task with `outcomes` has a plain edge or `null` instead of a branch.
- A branch names an undeclared outcome, misses one of the task's outcomes, or belongs to a task with no `outcomes`.
- A task has both `outcomes` and `output`, or an outcome's schema declares a property named `outcome`.
- No task is terminal, or a task reachable from `start` has no path to a terminal task.
- `uses` names a server not in `mcp`, or a tool that its server's `allow` leaves out or its `deny` lists.
- A prompt parameter names a field that is not a top-level property of the task's `input`, or the task has no `input`.
- A server has both `allow` and `deny`, an empty `allow`, or a field its `type` does not take.
- A `stdio` server has neither or both of `command` and `package`, or an `http` or `sse` server has no `url`.
- An `mcpb` package has no `file-sha256`, or a package `version` is `latest`.
- A non-null `sha` does not match the content.
- A `$ref` does not resolve, or its target does not validate.

A task that is unreachable from `start` is a warning.

`seal` hashes the canonical form of spec section 8.2: the bundled document as JSON, with empty optional members omitted, plain edges written as task names, and the top-level `sha` and `version` removed, serialized with RFC 8785 and hashed with SHA-256.

## Stores

`awf` keeps documents in a store, a `.awf` directory:

```
.awf/
  <namespace>/workflow/<id>/<version>.yaml
  <namespace>/task/<id>/<version>.md
  _/workflow/<id>/draft.yaml
  _/task/<id>/draft.md
```

Your own documents live in the `_` namespace. An id names one as `<id>`, and a document in another namespace as `<namespace>#<id>`. Other namespaces are read-only.

A draft is an unsealed document. Each id has at most one. `new` writes it without a version. `seal` needs one written in it, and moves the draft to that version's file.

The project store is the nearest `.awf` directory above the working directory, searched up to the home directory. The global store is `$AWF_HOME`, or `~/.awf` when it is unset. `--global` selects the global store.

## Commands

Commands that act on a document take its kind, then a target: `awf <command> <kind> <target>`. The kind is `workflow` or `task`. The target is `[<namespace>#]<id>[@<version>]` in the store, or `-f <path>` for a file. An unpinned `<id>` resolves to its draft, or to its latest version when it has no draft.

| Command | Action |
| --- | --- |
| `awf init` | Create a project store in the working directory. Refuses inside an existing project store. |
| `awf install (<namespace>#<id>[@<version>] \| <url>)` | Install a sealed document from the git repository at `<namespace>`, or from a document's URL. `-b` picks a branch. |
| `awf import <kind> <target> [<id>]` | Copy a document from any namespace or file into the draft of `<id>` in `_`, or of its own id. |
| `awf new <kind> <id>` | Create the draft of a document in `_`. A new draft of an existing id copies its latest version. |
| `awf ls [<kind>]` | List the documents in the store. |
| `awf validate <kind> <target>` | Check a document against the spec. |
| `awf seal <kind> <id>` | Validate the draft of `<id>` in `_` and write its sha. The draft needs a `version`, newer than its latest version, and moves to that version's file. A sealed document needs a new draft to change. |
| `awf bundle workflow <id>` | Inline the `$ref` tasks of the draft of `<id>` in `_` into one document. A sealed workflow carries its tasks inline. |
| `awf export <kind> <target> <path>` | Copy a sealed document to `<path>`, a file outside any awf scope. Refuses a draft, an unsealed file, and an existing `<path>`. |
| `awf render <kind> <target>` | Open a document as an HTML page in the browser. |
| `awf ui` | Browse the store's workflows in the browser. |
| `awf lsp` | Run the OpenAWF language server over stdio. |

`awf <command> --help` lists every flag.

## Editors

`awf lsp` gives editors diagnostics, go-to-definition on `$ref`, and a live preview. [editors/](editors/README.md) covers the VS Code extension and Neovim setup.

## Development

```sh
go test ./...
go build ./cmd/awf
```

## License

MIT. See [LICENSE](LICENSE).

---