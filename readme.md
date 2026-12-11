# awf

`awf` is the reference CLI for [OpenAWF](https://github.com/dwwescalelol/OpenAWF-Specification), a document format for agentic workflows. It validates, seals, bundles and renders workflows and tasks against spec 0.1.0. [Try it in the browser.](https://openawf.org/ecosystem.html#playground)

## Install

```sh
go install github.com/dwwescalelol/awf-cli/cmd/awf@latest
```

## Quick start

```console
$ awf init
~/hello/.awf
created
$ awf new workflow hello
created workflow hello draft
~/hello/.awf/_/workflow/hello/draft.yaml
$ awf validate workflow hello
~/hello/.awf/_/workflow/hello/draft.yaml
valid
```

Add `version: 0.1.0` to the draft, then seal it:

```console
$ awf seal workflow hello
~/hello/.awf/_/workflow/hello/0.1.0.yaml
sealed sha256-5042646b86a11f52761215bcae60b4ac54a11ff99e115263fdc7683595861230
$ awf render workflow hello@0.1.0
```

`awf validate` checks a document against [spec section 6](https://github.com/dwwescalelol/OpenAWF-Specification/blob/v0.1.0-draft.1/0.1.0/spec.md#6-validation). `awf seal` writes the sha of [spec section 7.2](https://github.com/dwwescalelol/OpenAWF-Specification/blob/v0.1.0-draft.1/0.1.0/spec.md#72-hash). [.awf/_/](.awf/_/) holds example workflows and tasks.

## Commands

A command that acts on a document takes its kind (`workflow` or `task`) and a target: `[<namespace>#]<id>[@<version>]` in the store, or `-f <path>`. An unpinned id resolves to its draft, or to its latest version.

| Command | Action |
| --- | --- |
| `awf init` | Create a project store in the working directory |
| `awf new <kind> <id>` | Create a draft |
| `awf validate <kind> <target>` | Check a document against the spec |
| `awf seal <kind> <id>` | Write the draft's sha and move it to its version's file |
| `awf bundle workflow <id>` | Inline a draft's `$ref` tasks into one document |
| `awf render <kind> <target>` | Open a document as an HTML page |
| `awf ui` | Browse the store's workflows in the browser |
| `awf ls [<kind>]` | List the documents in the store |
| `awf install <namespace>#<id>[@<version>]` | Install a sealed document from a git repository |
| `awf import <kind> <target> [<id>]` | Copy a document into a draft in `_` |
| `awf export <kind> <target> <path> [--format claude]` | Copy a sealed document out of the store, or convert it to another format |
| `awf prompt import <path> --format claude` | Print a prompt that has an agent import another format into a draft |
| `awf lsp` | Run the language server over stdio |

`awf <command> --help` lists every flag.

## Stores

`awf` keeps documents in a `.awf` directory:

```
.awf/<namespace>/workflow/<id>/<version>.yaml
.awf/<namespace>/task/<id>/<version>.md
```

Your own documents live in the `_` namespace, where each id has at most one `draft`. Other namespaces are installed and read-only. The project store is the nearest `.awf` above the working directory. The global store is `$AWF_HOME`, or `~/.awf`, and `--global` selects it.

## Editors

`awf lsp` gives editors diagnostics, go-to-definition on `$ref`, and a live preview. [editors/](editors/README.md) covers VS Code and Neovim.

## Development

```sh
go test ./...
go build ./cmd/awf
GOOS=js GOARCH=wasm go build ./cmd/awf-wasm
```

`cmd/awf-wasm` is the browser build that the openawf.org playground runs.

`internal/schema/<version>/` holds the spec's schemas and examples. `scripts/sync-spec.sh` copies them from OpenAWF-Specification at the tag in `spec.version`, and replaces `.awf/_/` with the examples. A spec update is: change `spec.version`, run the script, commit.

## License

MIT. See [LICENSE](LICENSE).
