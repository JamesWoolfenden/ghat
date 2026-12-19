# Helm chart pinning (issue #76) - design

Status: draft, awaiting approval. Slice 1 of 2 (see Scope).

## Intent

A chart pinned only by `version: 1.2.3` is mutable: classic repos let a publisher overwrite a
version, and proxy/virtual repos can be poisoned (CVE-2026-69106). A content digest defeats both.
ghat should pin Helm charts by digest the way it already pins container images, and audit the
references it cannot pin.

## Scope

- **This slice:** OCI chart digest pinning (writer) + static audit checks + network-free analysis API.
- **Next slice (done by `2026-12-19-helm-lock-design.md`):** classic-repo verification - `Chart.lock` digest vs upstream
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

## Verified digest syntax

Researched 2026-12-19 against each tool's source, docs and tracker (Task 2). Where the evidence
is thin or conflicting the format is audit-only. Implemented by `helmDigestWritable` and
`helmDigestForm` in `src/core/helm_digest.go`.

| Format | Digest accepted? Field and exact form | Min version | Source | Decision |
| --- | --- | --- | --- | --- |
| Helm CLI (`pull`/`install`/`template`) | yes: `oci://host/repo/chart@sha256:<64 hex>`, with or without `--version`; tag+digest `chart:1.2.3@sha256:...` fails on Helm 4.0-4.1 (`encoding/hex: invalid byte`) | v3.17.0 (digest only); v4.2.0 for tag+digest on Helm 4 | [helm#12690](https://github.com/helm/helm/pull/12690), [registries docs](https://helm.sh/docs/topics/registries/), [helm#31600](https://github.com/helm/helm/issues/31600), [helm#31601](https://github.com/helm/helm/pull/31601) | reference only (ghat never writes a CLI line) |
| `Chart.yaml` `dependencies[]` | no: `version` is a semver constraint, no digest field; the `name: chart@sha256:...` hack breaks `helm dependency list` and `helm template` | none | [helm#32133](https://github.com/helm/helm/issues/32133) (open, HIP stalled) | not writable (audit-only) |
| helmfile `releases[]` | yes: `version: "<version>@sha256:<64 hex>"` (also `@sha256:...` alone, or the digest in `chart:`); helmfile runs `helm pull oci://.../chart@sha256:...` without `--version` | helmfile v1.3.0 (with Helm v3.17.0) | [helmfile#2398](https://github.com/helmfile/helmfile/pull/2398), [issue-2097 integration test](https://github.com/helmfile/helmfile/blob/main/test/integration/test-cases/issue-2097.sh), [helmfile#2097](https://github.com/helmfile/helmfile/issues/2097) | writable: field `version` |
| Argo CD `Application` with `chart:` (Helm OCI, scheme-less `repoURL` such as `registry-1.docker.io/bitnamicharts`) | no: `targetRevision: sha256:...` is passed to Helm as `--version` and fails; maintainers will not add it to "classic" Helm OCI | none | [argo-cd#25078](https://github.com/argoproj/argo-cd/issues/25078) (closed not planned), [argo-cd#23234](https://github.com/argoproj/argo-cd/issues/23234), [Helm user guide](https://argo-cd.readthedocs.io/en/stable/user-guide/helm/) | not writable (audit-only) |
| Argo CD native OCI source (`repoURL: oci://host/repo/chart`, `path: .`, no `chart:`) | yes: `targetRevision: sha256:<64 hex>` ("image tag or digest") | v3.1 | [OCI user guide](https://argo-cd.readthedocs.io/en/stable/user-guide/oci/), [argo-cd#23234 comment](https://github.com/argoproj/argo-cd/issues/23234) | not read by `AnalyzeHelm` (no `chart:`); converting a source is a restructure, out of scope; audit may suggest it |
| Terraform `helm_release` | unverified: `chart = "oci://...@sha256:..."` failed with `invalid tag` on provider v2.17.0; the fix PR was closed unmerged and the issue is open. v3.3.0 vendors Helm SDK v3.20.2 and passes `chart` to `LocateChart`, so it may now work, but nothing tests or documents it | none | [terraform-provider-helm#1596](https://github.com/hashicorp/terraform-provider-helm/issues/1596), [#1848](https://github.com/hashicorp/terraform-provider-helm/pull/1848), [v3.3.0 `chartPathOptions`](https://github.com/hashicorp/terraform-provider-helm/blob/v3.3.0/helm/resource_helm_release.go) | not writable (audit-only) |

Written form for helmfile: the `version` value becomes `<version>@sha256:<digest>`, so the
version stays visible in the value itself; the writer may also add a trailing `# <version>`
comment as it does for images. A re-pin replaces any existing `@...` digest. Audit-only formats
log that the format has no verified digest syntax.
