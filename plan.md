# awf-cli plan

Reference CLI for the OpenAWF spec: https://github.com/dwwescalelol/OpenAWF-Specification

## Stack

| concern | choice |
|---|---|
| language | Go |
| commands | cobra |
| TUI | Bubble Tea v2 + Lip Gloss v2 + Bubbles v2 |
| schema | JSON Schema 2020-12 (`santhosh-tekuri/jsonschema/v6`) |
| YAML | comment-preserving round-trip (`goccy/go-yaml` AST, or line-patch `sha:`) |
| schema file | embedded via `go:embed` |

## Representations

- **Workflow.** YAML or JSON. Header, `start`, `orchestration`, `tasks`, `mcp`.
- **Task.** `.md` with YAML frontmatter. All schema fields except `body` in frontmatter; `body` is the markdown.

A task file is a fragment, not a document. The spec's "YAML or JSON" line covers workflows only.

## Scopes

```
./.awf/   local   default, walks up ancestors like .git
~/.awf/   global  fallback, and the target outside any project
```

`--global` forces global. Created lazily on first use, never at install time.

## Commands

| cmd | does |
|---|---|
| `validate` | syntax → graph → sha |
| `seal` | bundle → validate → hash → write. The sealed file is self-contained |
| `bundle` | inline external `$ref`s into `tasks` |
| `extract` | split `tasks` to `.md` files, replace with `$ref`s |
| `new` | create the draft of a workflow or task in `_`: unversioned and unsealed |
| `install` | fetch a document from a git remote by `<id>@<version>` |
| `publish` | commit, tag and push a sealed document to a git remote |
| `propose` | push a change to a review branch and open it for review |
| `remote` | `init` a remote's layout; `ls`, `render`, `diff` its contents and proposals |
| `ls` | installed workflows and tasks in scope |
| `describe` | print one document's header, tasks, orchestration and mcp |
| `render` | swagger-style HTML, serves on localhost (`--out` for a file) |
| `run` | execute the FSM, live TUI view |
| `-v` | CLI version |

## validate

Three passes, in order: structure, graph, hash. The rules follow spec section 7.

**1. Structural.** JSON Schema 2020-12, from the schema embedded in the binary.

**2. Graph**

| check | rule |
|---|---|
| start resolves | `start` names a key in `tasks` |
| edges resolve | every edge target is a defined task |
| orchestration and tasks | keys match |
| branch required | a task with `outcomes` needs a branch, not a plain edge or `null` |
| branch coverage | branch keys equal the task's `outcomes` keys |
| branch needs outcomes | a task with no `outcomes` takes no branch |
| results | a task has `outcomes` or `output`, never both; no outcome schema declares a property `outcome` |
| terminal exists | at least one node is `null` |
| liveness | a terminal is reachable from every task reachable from `start` |
| reachability | every task is reachable from `start` (warning) |
| mcp uses | `uses` names a server in `mcp`; a `<server>/<tool>` name has its server in `mcp` and its tool allowed |
| mcp servers | not both `allow` and `deny`; `allow` is not empty; `stdio` has exactly one of `command` and `package`; `http` and `sse` have `url`; a server carries only fields its `type` takes |
| packages | `mcpb` has `file-sha256`; `version` is not `latest` |
| prompt parameters | every `{{field}}` in `body` or `system` names a top-level property of the task's `input` |
| `$ref`s | resolve, and the target validates |

Liveness catches retry cycles with no exit. No other check does.

Severity line: **can't proceed = error** (edge to an undefined task), **won't be used = warning** (unreachable task).

**3. Hash.** Only when `sha` is non-null. Recompute over the canonical form, compare.

## Hashing

Canonical form, spec section 8.2: **bundle, then YAML to JSON, then omit empty optional members, then write plain edges as task names, then remove the top-level `sha` and `version`, then JCS (RFC 8785), then sha256**.

Values inside `input`, `output`, the `outcomes` schemas, `metadata` and extension keys are kept exactly as written. Defaults are not filled in, so `session: fresh` and an omitted `session` hash differently.

Bundling first is what makes it work. Hashing the document as written would hash a `$ref` string rather than the task content, so `bundle` and `extract` would change the hash of a semantically identical workflow and break `seal`/`verify` across the pair. Bundling first makes them hash-neutral.

Excluded from the hash: `sha` itself and the version. The version is a mutable label until its tag is pushed, so including it would change the sha of unchanged content. Two versions with identical content therefore share a sha, and sha to `id@version` is one-to-many. An inline task keeps its own `sha` and `version` in the hashed content.

Tasks hash the same way: frontmatter and `body` as one canonical JSON object. An inline task's sha is its hash as a task document carrying the workflow's `openawf`, with `source` removed when it was bundled.

No separate `lint`. Advisory checks are warnings on `validate`.

## bundle / extract

`tasks:` is the definition store, the equivalent of OpenAPI `components/schemas`.

- **bundle.** Pull external `$ref` content into `tasks`. Orchestration edges stay bare names, unchanged.
- **extract.** The inverse.

Not dereference: nothing is inlined at the use site.

`$ref` is external only. Tasks are name-keyed, so an internal `#/tasks/x` would be a second syntax for `x`.

## new

```
awf new workflow feat-dev          # id is free    → draft.yaml, blank skeleton
awf new workflow feat-dev          # id exists     → draft.yaml, copy of the latest version, sha nulled
awf new task create-diff
awf seal workflow feat-dev         # draft.yaml    → <version>.yaml, the version written in the draft
```

A draft is `<id>/draft.<ext>`: unsealed, one per id, in `_` only. `new` writes it without a version. `seal` moves it to `<version>.<ext>`, using the version written in the draft, which must be newer than the latest. A document without a version cannot be sealed.

One verb. Whether the id already exists decides which case it is, so the user never picks. No `add`: everywhere else `add` means putting an existing thing into a set (`cargo add`, `helm repo add`), never creating one.

Noun subcommand, not a flag. `install` detects type from content; `new` has no content yet, so the kind must be stated. Defaults to the project store. Output passes `validate` immediately: a blank workflow has a `start` task with `pass` and `fail` outcomes. `pass` leads to a terminal `finish` task, and `fail` leads back to `start`. A blank task declares the same two outcomes.

| state | editable |
|---|---|
| `sha: null` | yes, a draft |
| sealed | no, `seal` refuses to overwrite |

Editing a sealed document is a validate **error**, not a warning: the sha cannot match.

`seal` is a precondition of `publish`, not a replacement for it. `publish` commits, tags and pushes; see `remotes`.

## describe

Opens one document and prints it. Noun subcommand, because the output differs by kind.

```
awf describe workflow feat-dev
```

```
feat-dev 0.2.0    draft
model    anthropic/claude-opus-5
effort   high
start    plan

tasks
  plan    0.1.0  anthropic/claude-opus-5
  review  0.1.0  anthropic/claude-sonnet-5   ok, fail   fs, gh/create_pr
  ship    0.1.0  anthropic/claude-opus-5     $ref ./ship.md

orchestration
  plan    -> review
  review  ok   -> ship
          fail -> plan  retries 2  resume
  ship    end

mcp
  fs  stdio  npx @modelcontextprotocol/server-filesystem  *
  gh  http   https://api.githubcopilot.com/mcp/          allow create_pr, list_issues
```

```
awf describe task create-diff
```

```
create-diff 0.1.0    draft
model    anthropic/claude-opus-5
uses     fs, gh

input    {branch: string}
outcomes
  ok     {diff: string}
  fail   {reason: string}

summary  Produce a diff for the branch.

---
# create-diff

Describe the work this task performs, and what it returns.
```

## Layout

Name is id. Versions coexist, so a workflow can pin an exact task version.

```
.awf/
  wf/<id>/<version>.yaml
  task/<id>/<version>.md
```

`<id>/` groups versions together for `ls`. No leaf directory per version. A workflow is a single file. Content is immutable once written; nothing is overwritten in place.

ASSUMPTION: extracted tasks land in the shared `task/` tree rather than beside their workflow, so two workflows using the same task version share one copy.

Namespacing (`author@wf-name`) deferred. Worth reserving `@` in ids now so it stays available.

## install

```
awf install github.com/zaz/flows feat-dev@0.3.0
awf install github.com/zaz/flows tasks/create-diff@0.1.0
```

Git plumbing only, no HTTPS raw fetch, no host API, no registry. Resolution is one `git ls-remote` globbing `refs/tags/awf/*/<id>/v<version>`, then a fetch of that commit and a `cat-file` of the blob. Identical on GitHub, GitLab, Bitbucket and a bare repo on a fileshare.

Zero matches is not found. One match recovers the docType from the tag. Two or more is ambiguous and the user must qualify with `<docType>/<id>@<version>`.

Workflow or task is detected from content, not a flag: a workflow has `openawf` and `orchestration` at the top level; a task is a Markdown body under frontmatter that has `openawf`. Extension is a hint only. Neither shape is a validate error. Both land in scope; a task installed alone is referencable by `$ref` from any local workflow.

On landing: fetch → validate → write to scope. No lockfile. The version is in the coordinate and the `sha` is in the document.

Private repos use the user's existing git credentials.

## Versioning

Exact pins only. No semver ranges, no solver. Tasks are leaves, so there is no diamond problem.

No lockfile. The point of versioning is provenance, and the sha is its key, not the version: a version is a mutable label until its tag exists, so a document can be run locally and renumbered before publish. `run` stamps the sha of the workflow and of every task that ran into the run record, carrying versions alongside them. A document with `sha: null` is unsealed and has no provenance.

## TUI

The TUI belongs on `run`, not `render`. `render`'s HTML already covers static document browsing; a TUI copy of it renders the same data twice. The TUI earns its place watching an FSM execute live: current task, outcome, retries, cost.

## Spec dependency

`versions/0.1.0.md` in the spec repository is normative. The embedded schema is generated from the spec's `schemas/0.1.0/schema.yaml`. Where the CLI and the spec differ, the spec wins.

## Known bugs

1. An inline task's `source` is forgeable when its task was sealed without one. Inlining sets `source` to the `$ref`, and the inline sha check retries with `source` cleared, so any `source` string passes. The sha does not tell a source written by inlining from one written by hand. Next to fix.
2. On a case-insensitive filesystem, a path into the global store spelled in a different case passes `store.InScope`. `within` compares strings, and `EvalSymlinks` keeps the given case, so `export` can write a version into `$AWF_HOME`.
