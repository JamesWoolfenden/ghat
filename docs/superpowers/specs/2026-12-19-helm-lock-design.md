# Helm classic-repo lock (issue #77) - design

Status: approved in conversation. Slice 2 of 2; slice 1 is `2026-12-19-helm-chart-pinning-design.md`.

## Intent

Classic `https://` chart repos let a publisher overwrite a version and update `index.yaml` to match;
proxy and virtual repos can be poisoned (CVE-2026-69106). Helm has no digest syntax for these
charts, and `Chart.lock` does not help: its `digest:` is a hash of the requirements
(`HashReq` in Helm's `internal/resolver`), and each locked entry holds only `name`, `version` and
`repository`. ghat therefore keeps its own record of the archive digest it trusted, and
`ghat check` fails when upstream later serves a different digest for the same version.

## Scope

- Goals: record archive digests for every `https://` chart reference (all four sources); detect a
  moved version online; static audit of missing records and of `Chart.lock`.
- Non-goals: writing Helm's `Chart.lock` (`helm dependency update` does); enforcing at install time
  (Helm never reads the file); downloading and hashing archives; classic-repo basic auth.
- Anti-goals: a network call from offline analysis or audit; a failed lookup failing a run.
- Limits to document: trust on first use (the first fetch is unprotected), and only `ghat check`
  in CI enforces.

## Approaches

1. **ghat-owned lock file (chosen).** Covers every source, catches an overwrite on the origin itself.
   Costs a new file format.
2. Compare a proxy's `index.yaml` with the upstream origin: needs a configured origin and misses
   overwrites on the origin. Rejected.
3. Static `Chart.lock` audit only: no moved-version detection. Rejected as the sole deliverable, kept
   as part of this one.

## The lock file

`.ghat/helm.lock.yml` (name chosen so it is not confused with Helm's `Chart.lock`), committed:

```yaml
charts:
  - repository: https://charts.example.com
    chart: nginx
    version: 1.2.3
    digest: sha256:<64 hex>
```

Key is `repository` (trailing slash trimmed) + `chart` + `version`; entries are sorted by key.
The digest is copied from the repo's `index.yaml` entry for that version, lowercase hex only.
Location (my call): the scan root for a directory run, the working directory for `kube -f`.

## Writer (`ghat kube`, `sweep`; extends `src/core/helm.go`)

- For each `https://` reference with a literal version, fetch `<repository>/index.yaml`, take the
  entry's `digest`, and add it to the lock file. Fetches are shared per repository per run.
- Entry exists and upstream differs: moved version. Keep the recorded digest and return a
  `*MovedTagsError` via `keepMovedTag`; `--accept-moved-tags` re-records it.
- `--stable N`: use the entry's `created`; a version newer than the cooldown is not recorded
  (warn, as the OCI writer does). No `created` warns and records anyway.
- A failed fetch, a missing version, or an entry without a digest warns, skips that chart and
  leaves the file unchanged; no error, as for the OCI writer.
- `--dry-run`, `--json` and `printDiff` behave as for the other writers. `http://` repositories
  are never recorded (audit already flags them). References with `# ghat:suppress` are skipped.

## Check (`ghat check`, `VerifyPins`, online only)

Per `https://` reference: recorded digest vs the upstream digest. A difference is a `moved-tag`
finding (new kind `helm`); a failed fetch is a `lookup-failed` note. With `Online: false` there is
no network request.

## Audit (static; `audit_helm.go`)

- An `https://` reference with a literal version and no lock entry: RISK.
- `Chart.yaml` with `https://` dependencies and no `Chart.lock` beside it: RISK.
- `Chart.lock` disagreeing with `Chart.yaml` (a dependency missing from the lock, or a locked
  version that does not satisfy the constraint): RISK.
- The lock file is read by the audit only; `AnalyzeHelm` stays file-free and network-free.

## Left to the builder

The `index.yaml` fetch and parse code (HTTP client, timeouts, size cap, redirect and scheme rules),
the lock file's parse and write helpers, and test fixtures. Tests use a stubbed fetch function, as
slice 1 stubs `helmDigestFunc`.
