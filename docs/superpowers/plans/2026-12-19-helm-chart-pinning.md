# Helm chart pinning (slice 1) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Pin OCI Helm charts by digest under `ghat kube`, audit un-pinnable chart references, and expose a network-free `AnalyzeHelm` API.

**Architecture:** One extractor (`analysis_helm.go`) parses all four reference sites into `[]HelmChartRef`. Audit checks and the writer both consume it. The writer (`helm.go`) runs from `UpdateKubes`, resolves digests with the existing registry code, and only rewrites formats verified (Task 2) to accept a digest.

**Tech Stack:** Go, `gopkg.in/yaml.v3` (already used by `kube.go`), `go-containerregistry` (already used by `getImageDigest`), HCL via whatever `modules.go` already uses for `.tf`.

**Spec:** `docs/superpowers/specs/2026-12-19-helm-chart-pinning-design.md` (issue #76)

## Global Constraints

- Static analysis and audit make **no network requests** (tests use `noNetwork(t)`).
- No new CLI command; no new `sweep` entry. Helm runs from `UpdateKubes`.
- All writes go through `printDiff` and `safeWriteFile`; honour `--dry-run`, `--json`, `--stable`, `# ghat:suppress`.
- Never write a digest form the consuming tool rejects: unverified format = audit-only.
- Classic `https://` charts are never rewritten (slice 2).
- No `Co-Authored-By` or "Generated with" lines in commits (project and user rule).
- Commit straight on `master` is not assumed: work on a branch `feat/helm-pinning`.

## Review Focus

- Multi-document YAML (Argo `Application` or `Chart.yaml` inside a `---` stream) must yield every chart.
- `helm_release` with `repository` and `chart` as variables/interpolations: skip, never rewrite or flag as a range.
- `version = "1.2.3"` exact vs `"~> 1.2"`, `"^1.2.0"`, `">=1"`, `"*"`, empty: only exact is non-range; `v`-prefixed exact is exact.
- Chart already pinned (`@sha256:` present) with a stale digest: updated, not duplicated; re-run is a no-op.
- Registry lookup fails (offline/auth): warn, leave file byte-identical, no error unless not `ContinueOnError`... follow `UpdateKube` (warn and skip).
- CRLF files and files with comments: comments preserved, line endings untouched.

---

### Task 1: Chart reference extractor and `AnalyzeHelm`

**Files:**

- Create: `src/core/analysis_helm.go`, `src/core/analysis_helm_test.go`
- Test data: `src/core/testdata/helm/` (one fixture per source)

**Interfaces:**

- Produces:

  ```go
  type HelmSource string // "chart-yaml" | "helmfile" | "argocd" | "terraform"
  type HelmChartRef struct {
      Source HelmSource
      Repository, Chart, Version string // as written
      IsOCI, IsDigestPinned, IsRange, Insecure, Suppressed bool
      Digest string // sha256:... when IsDigestPinned
      Line int      // 1-based line of the version value (0 if unknown)
  }
  func IsHelmFile(path string, content []byte) bool
  func AnalyzeHelm(path string, content []byte) []HelmChartRef
  ```

  `IsRange` is true for empty version, or any of `~ ^ > < * x X ||` / spaces / `,` in it. `Insecure` is `http://` repository. `IsOCI` is `oci://` repository, or Argo/helmfile chart reference starting `oci://`.

- [ ] **Step 1: Write failing tests** in `analysis_helm_test.go`: `TestAnalyzeHelm_ChartYamlDeps`, `_Helmfile`, `_ArgoApplication` (multi-doc stream with two Applications, one non-Helm source ignored), `_TerraformHelmRelease` (exact, `"~> 1.2"` => `IsRange`, variable `chart` => skipped), `_Suppressed` (`# ghat:suppress` on the version line), `TestIsHelmFile`, and `TestAnalyzeHelm_NoNetwork` using `noNetwork(t)`. Assert the exact `HelmChartRef` values for each fixture.
- [ ] **Step 2: Run** `go test ./src/core/ -run "TestAnalyzeHelm|TestIsHelmFile"`. Expected: FAIL (undefined).
- [ ] **Step 3: Implement** the types and functions above. Parse YAML with `yaml.v3` Node API (for `Line`), HCL `helm_release` blocks the way `collectTerraformDeps` reads `.tf`; reuse `parseSuppression` for the annotation. File detection: `Chart.yaml`, `helmfile.y*ml`, YAML containing `kind: Application` with `argoproj.io`, `*.tf`.
- [ ] **Step 4: Run** the tests. Expected: PASS.
- [ ] **Step 5: Commit** `feat(helm): extract chart references from Chart.yaml, helmfile, Argo CD and helm_release`.

### Task 2: Verify digest syntax per format

**Files:**

- Modify: `src/core/analysis_helm.go` (add table), `docs/superpowers/specs/2026-12-19-helm-chart-pinning-design.md` (record results)
- Test: `analysis_helm_test.go`

**Interfaces:**

- Consumes: `HelmSource` from Task 1.
- Produces: `func helmDigestWritable(s HelmSource) bool` and `func helmDigestForm(s HelmSource, ref HelmChartRef, digest string) (field, value string)` giving which field to rewrite and the exact text.

- [ ] **Step 1: Research** (web, official docs/source) for each source whether a digest is accepted: Helm `oci://host/chart@sha256:...` (pull/install; min Helm version); `Chart.yaml` `dependencies[].version` (expected: no); helmfile `chart:`/`version:`; Argo CD `targetRevision` for OCI charts (min version); Terraform `helm_release` `chart`/`version` with OCI. Record each answer, source URL and min version in the spec under a new "Verified digest syntax" section.
- [ ] **Step 2: Write failing test** `TestHelmDigestWritable` asserting the table from Step 1 (unverified formats must be `false`).
- [ ] **Step 3: Implement** the two functions from the recorded table; default `false`.
- [ ] **Step 4: Run** `go test ./src/core/ -run TestHelmDigestWritable`. Expected: PASS.
- [ ] **Step 5: Commit** `docs/feat(helm): record which formats accept a digest`.

### Task 3: Static audit checks

**Files:**

- Create: `src/core/audit_helm.go`, `src/core/audit_helm_test.go`
- Modify: `src/core/audit_sources.go:210-233` (call from `scanDependencySources`; extend its file filter to `IsHelmFile`)

**Interfaces:**

- Consumes: `AnalyzeHelm`, `sourceFinding`, `allowedHostSet`, `hostOf`.
- Produces: `func findHelmSources(path string, body []byte, allowed map[string]bool) []sourceFinding`

Findings (Risk true unless noted): no version or range; `http://` repository; OCI chart in a `helmDigestWritable` format with no digest; non-allowlisted repository host (informational, Risk false, message says the pin must be a digest there). Suppressed refs yield nothing.

- [ ] **Step 1: Write failing tests**: `TestFindHelmSources_Range` (`helm_release` `version = "~> 1.2"` => one RISK mentioning range), `_NoVersion`, `_PlainHTTP`, `_UnpinnedOCI`, `_ProxyHostInfo`, `_Suppressed`, `_PinnedClean` (no findings).
- [ ] **Step 2: Run** `go test ./src/core/ -run TestFindHelmSources`. Expected: FAIL.
- [ ] **Step 3: Implement** `findHelmSources`; wire into `scanDependencySources`.
- [ ] **Step 4: Run** the new tests plus `go test ./src/core/ -run "Audit|Sources"`. Expected: PASS.
- [ ] **Step 5: Commit** `feat(audit): helm chart version, range and http repository checks`.

### Task 4: OCI digest pinning writer

**Files:**

- Create: `src/core/helm.go`, `src/core/helm_test.go`
- Modify: `src/core/kube.go:26-45` (`UpdateKubes` also calls `UpdateHelms`)

**Interfaces:**

- Consumes: `AnalyzeHelm`, `helmDigestWritable`, `helmDigestForm`, `getImageDigest`-style resolution, `keepMovedTag`, `printDiff`, `safeWriteFile`.
- Produces:

  ```go
  var helmDigestFunc = func(f *Flags, repository, chart, version string) (digest string, created time.Time, err error)
  func (f *Flags) UpdateHelms() error
  func (f *Flags) UpdateHelm(file string) error
  func (f *Flags) GetHelmFiles() []string
  ```

  `helmDigestFunc` is a variable so tests stub the registry, like `imageDigestFunc`. It resolves `repository/chart:version` to a manifest digest and reports the manifest's created time for `--stable`.

- [ ] **Step 1: Write failing tests** with `helmDigestFunc` stubbed: `TestUpdateHelm_PinsOCI` (writes the form from `helmDigestForm`, version kept as `# <version>` comment), `TestUpdateHelm_Idempotent` (second run byte-identical), `TestUpdateHelm_StaleDigestUpdated`, `TestUpdateHelm_MovedVersionKept` (same version, new digest => unchanged file, `*MovedTagsError` unless `AcceptMovedTags`), `TestUpdateHelm_StableSkipsYoung`, `TestUpdateHelm_SkipsHTTPSAndSuppressed`, `TestUpdateHelm_DryRunWritesNothing`, `TestUpdateHelm_LookupFailureLeavesFile`, `TestUpdateHelm_CRLFPreserved`, `TestUpdateKubes_RunsHelm`.
- [ ] **Step 2: Run** `go test ./src/core/ -run "TestUpdateHelm|TestUpdateKubes_RunsHelm"`. Expected: FAIL.
- [ ] **Step 3: Implement** the four symbols. Rewrite textually at the `Line` from `AnalyzeHelm` so comments survive; real `helmDigestFunc` uses `name.ParseReference` + `remote.Head` with the same keychain/token fallback as `getImageDigest`, and reads created time from the image config. `UpdateHelms` follows `UpdateKubes`' `ContinueOnError` handling.
- [ ] **Step 4: Run** the new tests and `go test ./src/core/` in full. Expected: PASS.
- [ ] **Step 5: Commit** `feat(kube): pin OCI helm charts by digest`.

### Task 5: Docs

**Files:**

- Modify: `CLAUDE.md` (document `AnalyzeHelm`/`HelmChartRef`), `README.md` (kube section: Helm charts, audit checks), the "what's new" doc.

- [ ] **Step 1:** Add the three doc updates, listing which formats pin and which are audit-only (from Task 2).
- [ ] **Step 2: Run** `go vet ./... && go test ./...`. Expected: PASS.
- [ ] **Step 3: Commit** `docs: helm chart pinning`.

---
Self-review: spec coverage - OCI pin (T4), `--stable` (T4), audit checks (T3), analysis API (T1), digest-syntax gate (T2), `helm_release` under kube (T1, T4), docs (T5). Classic-repo verification is slice 2 by design.
