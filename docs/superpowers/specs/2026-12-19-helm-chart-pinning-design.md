# Helm chart pinning (issue #76) - design

Status: draft, awaiting approval. Slice 1 of 2 (see Scope).

## Intent

A chart pinned only by `version: 1.2.3` is mutable: classic repos let a publisher overwrite a
version, and proxy/virtual repos can be poisoned (CVE-2026-69106). A content digest defeats both.
ghat should pin Helm charts by digest the way it already pins container images, and audit the
references it cannot pin.

## Scope

- **This slice:** OCI chart digest pinning (writer) + static audit checks + network-free analysis API.
- **Next slice (separate design):** classic-repo verification - `Chart.lock` digest vs upstream
  `index.yaml`, moved-version detection, `audit` check that `Chart.lock` is committed.
- **Non-goals:** a new CLI command; pinning classic `https://` repo charts (no digest syntax exists);
  running `helm`.
- **Anti-goal:** writing a digest syntax the consuming tool rejects. A broken pin is worse than none.

## Approach (chosen: dedicated Helm code, run from `ghat kube`)

Helm is part of Kubernetes, so there is no `ghat helm` and no new `sweep` entry: `UpdateKubes`
(already in `sweep` and `ghat kube`) also calls the Helm pinner. Logic lives in `src/core/helm.go`,
modelled on `kube.go`; it reuses `getImageDigest`/registry resolution, `keepMovedTag`, `printDiff`,
`safeWriteFile`, `# ghat:suppress`, `--stable`, `--dry-run`, `--json`.
Rejected: folding logic into `swipe`/`kube` internals (scatters `--stable` and audit, no home for the
next slice); audit-only (does not deliver pinning).

## Where charts are referenced

| Source | Discovered by | Pin written? |
| --- | --- | --- |
| `Chart.yaml` `dependencies` (`repository: oci://...`) | filename | only if digest syntax verified valid |
| `helmfile.yaml` releases | filename | only if verified |
| Argo CD `Application` `spec.source` (`chart` + `targetRevision`) | `kind: Application` | only if verified |
| Terraform `helm_release` (`repository`, `chart`, `version`) in `.tf` | `.tf` scan from `UpdateKubes` (my call: Helm lives under kube even when the file is Terraform) | only if verified |

**First implementation task, before any writer:** verify per format whether a digest is accepted
(Helm accepts `oci://host/chart@sha256:...` on pull/install; `Chart.yaml` `version` is a semver
constraint and probably does not; Argo `targetRevision` and the Terraform provider need checking).
Where a format has no valid digest syntax, that format is audit-only and says so in the log.
Pin form where valid: digest plus the version as a comment, like images.

## Behaviour

- OCI ref -> resolve version to manifest digest -> pin; re-run is a no-op.
- `--stable N`: skip versions whose OCI manifest created date is younger than N.
- Moved version (same version, new digest) -> `keepMovedTag` path, `*MovedTagsError` unless
  `--accept-moved-tags`.
- Non-OCI (`https://`) refs: untouched by the writer; audited only.
- Lookup failure: warn and skip the chart, as `UpdateKube` does for images.

## Audit (static, offline) - `audit_ecosystems.go`

- chart dependency / `helm_release` with no `version`, or a range (`~>`, `^`, `>=`, `*`): RISK.
- `repository` using `http://`: RISK.
- unpinned OCI chart where the format supports a digest: finding.
- proxy/virtual repo host: informational, driven by config allowlist (#48); skipped if no allowlist.

## Analysis API - `src/core/analysis_helm.go`

`AnalyzeHelm(path, content) []HelmChartRef` (`Source`, `Repository`, `Chart`, `Version`,
`IsOCI`, `IsDigestPinned`, `Digest`, `IsRange`, `Insecure`, `Suppressed`, `Line`). Static, no network,
like `AnalyzeMCPConfig`; holden builds rules on it. Documented in CLAUDE.md.

## Tests (from the issue, plus)

- OCI chart pinned to `@sha256`, second run no-op.
- `helm_release` `version = "~> 1.2"` flagged as a range.
- `http://` repository flagged; chart with no version flagged.
- Moved version kept and reported (writer; classic-repo detection is slice 2).
- `# ghat:suppress` honoured; `--dry-run` writes nothing; no network in static analysis (`noNetwork(t)`).
- Registry lookups stubbed via the existing `imageDigestFunc`-style hook.

## Left to the builder

File/func naming, regexes vs YAML/HCL parsing per format (prefer YAML parse for read, minimal
textual rewrite to keep comments), exact config key for the proxy allowlist.
