# ghat — Claude guidance

## What this project is

`ghat` is a CLI tool and Go library for auditing and updating GitHub Actions workflow
files. It pins `uses:` action references to immutable commit SHAs, pins container image
references to digest SHAs, inserts least-privilege `permissions:` blocks, and detects
dangerous trigger patterns.

Module path: `github.com/jameswoolfenden/ghat`
Main package: `github.com/jameswoolfenden/ghat/src/core`

## Exported static-analysis API (`src/core/analysis.go`)

An exported, network-free analysis API was added so external tools (e.g. holden) can
consume ghat's checks as a library without importing the CLI flags or making network calls.

### Types

```go
type WorkflowAnalysis struct {
    HasPermissions       bool   // top-level permissions: block is present
    IsWriteAll           bool   // permissions: write-all is set
    HasDangerousTrigger  bool   // pull_request_target+checkout OR run: injection
    DangerousTriggerDesc string // human-readable description of the trigger pattern
    Steps                []StepAnalysis
    Jobs                 []JobAnalysis
}

type StepAnalysis struct {
    Action      string // "actions/checkout"
    Ref         string // raw ref as written; "" when no @ref at all
    IsSHAPinned bool   // ref is a 40-char SHA (bare or "sha # tag" format)
    SHA         string // extracted SHA when IsSHAPinned is true
    Tag         string // tag from "sha # tag" comment, or floating tag/branch
    Suppressed  bool   // uses: line carries # ghat:suppress
}

type JobAnalysis struct {
    Name           string
    HasTimeout     bool
    TimeoutMinutes int
}
```

### Exploit-pattern facts (issue #74)

`AnalyzeWorkflow` also reports the facts behind four Black Hat Europe 2026
exploit patterns. ghat only supplies facts; the rules live in holden.

| Pattern | Facts |
|---|---|
| Taint through outputs | `StepAnalysis`/`RunStepAnalysis`: `ID`, `ReadsUntrusted`, `WritesOutput`, `OutputRefs` (`steps.*.outputs.*`, `needs.*.outputs.*`); `JobAnalysis.Outputs` (`[]JobOutput` with the step ids each feeds from) |
| `issue_comment` gates | `If Condition` (`Expr`, `RefsPullRequest`, `ChecksAuthorAssociation`) on jobs and both step types; `WorkflowAnalysis.IssueCommentTypes` (empty = none declared, so `edited` is live) |
| `pull_request_target` checkout then interpreter | `StepAnalysis.ChecksOutPRHead` (ref/repository points at the PR head, merge ref, `github.head_ref` or a `workflow_run` head); `RunStepAnalysis.AfterPRHeadCheckout` |
| `workflow_run` artifact chains | `WorkflowAnalysis.Name`, `WorkflowRunWorkflows`, `ArtifactSteps` (`ArtifactStepAnalysis`: upload or download, name, pattern, run-id, github-token) for a repo-level join |

Also on the facts:
- `RunStepAnalysis.ChecksOutPRHead`: the script fetches or checks out the PR's code itself (`gh pr checkout`, `git fetch ... pull/...`); later steps get `AfterPRHeadCheckout`.
- `JobAnalysis.LocalActionAfterPRHeadCheckout`: a `uses: ./...` local action runs after a PR-head checkout (local actions are not in `Steps`).
- `ScriptOutputRefs` (both step types): the output references written into the `run:` script or github-script `script:` itself, excluding those passed through `env:` (the safe form). `StepAnalysis.ScriptUntrusted`: an untrusted expression written directly into github-script `script:`.
- `HasDangerousTrigger` now also fires on `pull_request_target` (any `on:` form, via `Triggers`) with any `ChecksOutPRHead` step; the old regex missed `on: pull_request_target` and `on: [pull_request_target]`.
- `JobAnalysis.Secrets`: secret names the job references anywhere, sorted, plus `inherit` for `secrets: inherit`; `GITHUB_TOKEN` is left out (permissions govern it).

`ReadsUntrusted` uses the same definition as `findRunInjection`
(`github.event.*`, `github.head_ref`, and `inputs.*` on `workflow_dispatch`,
`workflow_call` or `issue_comment` workflows) and looks at the step's own
script, `env:` and `with:` values. The code is in `src/core/analysis_exploit.go`.

### MCP client configs (`src/core/analysis_mcp.go`)

`IsMCPConfig(path)` and `AnalyzeMCPConfig(content) []MCPServerAnalysis` expose the config
reading behind `ghat audit`'s MCP check: per server the key (`mcpServers` or VS Code's
`servers`), `Type`, derived `Transport` (stdio/http/sse), `Command`/`Args`, `URL` (`url` or
Gemini's `httpUrl`), `Env` and `Headers` as written, `Runner`/`MutableRef` from the pin check,
and a best-effort `Line`. Static only; holden builds its MCP rules on it.

### Helm charts (`src/core/analysis_helm.go`)

`IsHelmFile(path, content)` and `AnalyzeHelm(path, content) []HelmChartRef` read chart references
without network calls. Sources (`HelmSource`): `chart-yaml` (`Chart.yaml` `dependencies`),
`helmfile` (`releases`), `argocd` (`Application` `spec.source`/`spec.sources[]` that set `chart:`) and
`terraform` (`helm_release`). Per reference: `Source`, `Repository`, `Chart`, `Version`, `IsOCI`,
`IsDigestPinned`/`Digest` (version ends `@sha256:...`), `IsRange` (empty, range or wildcard), `Insecure`
(`http://` repository), `Suppressed` (`# ghat:suppress` on the version line) and `Line`. Local
(`file://`, relative path) charts are skipped, and so is a repository or chart built from a variable and
any reference whose version, chart or repository holds a Go template (`{{`). A Terraform `version` that
is not a literal (`var.x`) is returned as written with `IsRange` true. A helmfile repository with
`oci: true` is read as `oci://<url>`, and a digest in an `oci://` chart reference counts as pinned.

Writer (`src/core/helm.go`, from `ghat kube`, `sweep` and `kube -f`): pins OCI charts by digest in
**helmfile only** (`version: "<ver>@sha256:<hex>"`; needs helmfile 1.3.0 and Helm 3.17.0). `Chart.yaml`,
Argo CD `chart:` sources and Terraform `helm_release` are audit-only: their tools reject or do not
document a digest (`helmDigestWritable` in `helm_digest.go`; evidence in the design doc). A moved
version follows the `keepMovedTag` path. `--stable` uses the manifest's
`org.opencontainers.image.created`, falling back to the config blob's created time; with neither, ghat warns and pins anyway. `https://` repos are never
rewritten. Audit checks are in `audit_helm.go`.

Lock file (`src/core/helm_lock.go`, `helm_index.go`, `helm_lock_writer.go`, `audit_helm_lock.go`): `.ghat/helm.lock.yml`
(`HelmLockFile`) records `repository`/`chart`/`version`/`digest` (`sha256:<hex>`) for `https://` charts, written by `kube`/`sweep`/`kube -f`
and enforced only by `ghat check`; Helm never reads it (trust on first use). It detects a changed or dropped index digest, not a swapped archive (ghat never hashes the `.tgz`), and the committed file is a trust anchor: `check` accepts whatever digest it holds. `LoadHelmLock` rejects duplicate keys. Symbols: `HelmLock`, `LoadHelmLock`, `HelmLockFile`,
`helmLockEligible` (https, no userinfo/query/fragment, literal version, not suppressed), `helmIndexFetch` (digest from the repo `index.yaml`),
`KindHelm` (the `moved-tag` finding kind) and `VerifyOptions.HelmLockRoot` (empty disables the check; `check.go` sets it from the
directory, and `org --check` leaves it unset so it does not run). A moved version keeps the old digest and goes through `keepMovedTag`;
a corrupt lock errors once and is never overwritten. `Chart.lock`'s `digest:` hashes the requirements, not the archive, so it is not used.

### Functions

```go
// AnalyzeWorkflow performs fully static analysis on a workflow file's raw bytes.
// No network calls, no file I/O beyond what the caller provides.
func AnalyzeWorkflow(filename string, content []byte) WorkflowAnalysis

// IsSHAPinnedRef reports whether a raw ref value is pinned to an immutable SHA.
// Accepts both a bare 40-char hex SHA and the "sha # tag" comment format.
func IsSHAPinnedRef(ref string) bool
```

### Tests

Tests live in `src/core/analysis_test.go`. Run with:

```
go test ./src/core/ -run "^TestIsSHAPinnedRef$|^TestAnalyzeWorkflow"
```

## Pin verification API (`src/core/verify.go`)

`VerifyPins(filename, content, VerifyOptions) []PinFinding` (and `NewVerifier(opts).Verify`, which
shares lookups across files and is safe for concurrent use) is the engine behind `ghat check` and
`ghat org --check`, and the opt-in online API for holden.

- Static checks (`Online: false`) make **no network requests** - keep it that way; holden's default
  scan is offline. Tests use `noNetwork(t)` to assert it.
- Online checks: `moved-tag`, `tag-missing`, `not-upstream`, `too-fresh`, `known-advisory`. A failed
  lookup is a `lookup-failed` note, never an error.
- A pin may be an annotated tag's own object SHA; `tagMatchesPin` accepts it (seen in the wild).
- Check ids, severities and kinds are exported constants; `PinChecks` describes each (SARIF rules).

## Moved tags in the writers

Every `isTagMutation` site calls `Flags.keepMovedTag`: unless `AcceptMovedTags`, the old pin is kept
and the action returns a `*MovedTagsError` (non-zero exit). `org` treats a sweep whose only failure
is moved tags as a success for that repo and reports `MovedTags`.

## `--json`

`main.go` sets `jsonReport` in `Before`; each command sets `myFlags.Report = jsonReport`. Writers
record changes in `printDiff` (`src/core/diff.go`) - the single choke point every writer calls - so
nothing that prints to stdout may bypass it when `f.Report != nil`. Warn/error log lines are teed
into the report by `Report.LogWriter`. `finish` writes the report, then exits with the command's code.

## Key internals consumed by the analysis API

All of these are unexported package-level symbols in `src/core/`:

| Symbol | File | Purpose |
|---|---|---|
| `permsRe` | `audit_checks.go` | matches `^permissions:` |
| `writeAllRe` | `gha.go` | matches `permissions: write-all` |
| `prTargetRe` | `audit_checks.go` | matches `pull_request_target:` trigger |
| `checkoutPRRe` | `audit_checks.go` | matches checkout of PR head ref |
| `findRunInjection` | `inject.go` | finds untrusted `${{ }}` expressions in `run:` scripts (parses YAML) |
| `parsePinnedRef` | `gha.go` | extracts SHA+tag from "sha # tag" format |
| `parseSuppression` | `suppress.go` | parses `# ghat:suppress` annotation |

## `findRunInjection` — all `run:` forms

`findRunInjection` (`inject.go`) replaces the old `runInjectRe` regex (kept only as a fallback for workflows that do not parse as YAML). It parses the YAML and inspects each `run:` scalar, so it detects the
compact, expanded and block-scalar `run:` forms:

```
# compact (list-item dash on same line as run:)
- run: echo ${{ github.event.issue.title }}

# expanded (run: on its own line under a named step)
- name: greet
  run: echo ${{ github.event.issue.title }}

# block scalar (injection on a continuation line)
- run: |
    echo ${{ github.event.issue.title }}
```

Block scalars (`|`, `>`) are covered because the whole scalar is inspected. It flags `github.event.*`
and `github.head_ref`, plus `inputs.*` when the workflow has a `workflow_dispatch`,
`workflow_call` or `issue_comment` trigger. Expressions passed via `env:` are not flagged.

## Suppression annotation

`# ghat:suppress` on a `uses:` line marks a step as intentionally exempt from pinning.
An optional reason can be provided:

```yaml
- uses: actions/checkout@v4  # ghat:suppress:reason=tag pinning is our design choice
```

`parseSuppression(line string) (bool, string)` returns `(suppressed, reason)`.

## Commit message style

Do **not** add `Co-Authored-By:` attribution lines to commits in this repo.

## Release process

Releases are tagged on `master`. The current series is `v0.1.x`. After landing changes,
tag and push:

```
git tag v0.1.<N>
git push origin master --tags
```

External consumers (e.g. holden) pin to a specific tag via `go get`.
