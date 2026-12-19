# What's new

Releases since `v0.1.61`, newest first, with the reason for each change. The release pages on GitHub list commits only.

## Unreleased

- **Helm lock file for `https://` chart repositories** (#77, second slice). Classic chart repositories have no digest syntax, so `ghat kube`, `sweep` and `kube -f` now record each chart's digest from the repository's `index.yaml` in `.ghat/helm.lock.yml`, and `ghat check` reports a version whose index digest later changes (a republish) as a `moved-tag` error of kind `helm`. ghat does not download or hash the chart archive, Helm itself never reads the file, and the first digest seen is trusted, so review `.ghat/helm.lock.yml` like any lock file. `Chart.lock` is no help here: its digest covers the requirements, not the archive. `ghat audit` now flags a chart with no lock entry, a `Chart.yaml` with remote dependencies and no `Chart.lock`, and a `Chart.lock` that is missing a dependency or locks a version outside the constraint; run `ghat kube` once to record existing charts. `org --check` does not run the Helm check. See [Helm lock file](../README.md#helm-lock-file).
- **Helm charts are pinned by digest and audited** ([#76](https://github.com/JamesWoolfenden/ghat/issues/76), first slice). `ghat kube` (and `sweep`) now pins OCI charts in a helmfile to `version: "<ver>@sha256:..."`, which needs helmfile 1.3.0 and Helm 3.17.0. `Chart.yaml`, Argo CD `chart:` sources and Terraform `helm_release` are audit only, because their tools reject a digest or do not document one; ghat never writes a pin that the consuming tool would refuse. A version that moved to a new digest is kept and reported unless `--accept-moved-tags`, and `--stable` uses the manifest's created annotation. `ghat audit` flags a chart with no version or a range, an `http://` repository, and an OCI chart pinned by version only where a digest is possible, plus a reminder for hosts outside the `--registry` allowlist. `AnalyzeHelm` exposes the facts to library users. See [Helm chart pinning](../README.md#helm-chart-pinning) and [Helm chart audit](../README.md#helm-chart-audit).

## v0.1.64 (2026-12-14)

- **`--exclude '^example/'` now works, and ghat's own config uses it.** `--exclude` is a regex matched against the path *relative to the scan root* (`example/lsp/ci.yml`), so a pattern with a leading slash such as `/example/` never matched anything. ghat's pre-commit hook and its weekly update workflow both used `/example/`, so they were still processing the deliberately unpinned demo files. Both now use `^example/`. `ghat check --exclude` works the same way, and the README now says so.
- **ghat's own CI passes a `holden` scan.** goreleaser and zizmor are pinned to exact releases (a moving version means a different binary with no change in the repo), and the release, Scorecard and extension-build jobs set `cache-mode: none` so a cache entry written by a lower-trust run can't end up in a shipped artifact. The extension builds no longer use the npm or Gradle cache, which costs some build time.

## v0.1.63 (2026-12-14)

- **`ghat audit` reports MCP servers that start from a mutable reference** ([#73](https://github.com/JamesWoolfenden/ghat/issues/73), stage 1). An MCP config that launches `npx -y some-server` or `uvx some-server` fetches whatever is newest on every start, so the file pins nothing and a hijacked package runs inside your editor or agent. `audit` reads `.mcp.json`, `.vscode/mcp.json`, `.cursor/mcp.json`, `claude_desktop_config.json` and `.gemini/settings.json`, and lists each server using an unpinned `npx`, `bunx`, `pnpm dlx`, `yarn dlx`, `uvx`, `pipx run`, `docker run` or `podman run` reference. See [MCP server configs](../README.md#audit). Not done yet: rewriting these to exact versions or digests with `swipe`/`sift`, and checking online that the pinned version exists and isn't yanked.
- **New workflow facts for exploit patterns** ([#74](https://github.com/JamesWoolfenden/ghat/issues/74)). The analysis API now reports facts that known GitHub Actions attacks depend on: untrusted values written to step outputs, `issue_comment` gates that check the commenter's author association, `pull_request_target` and `workflow_run` workflows that check out the PR head, and artifacts passed between workflows. They come from the real cases in the issue (Apache Doris, Sentinel, license-eyes, Mattermost). ghat reports the facts and does not decide what is a finding; holden holds the rules. This is a library change for holden to consume, with no new CLI output. See the exploit-pattern section of [CLAUDE.md](../CLAUDE.md).
- **The VS Code extension publishes with Marketplace trusted publishing.** The `publish-vsix` job failed on releases before this one because the `VSCE_PAT` secret was empty. It now uses `vsce publish --oidc` with `id-token: write`, so there is no token to store or rotate. Microsoft's guidance is to move off PATs, and Azure DevOps global PATs were scheduled to retire on 1 December 2026. The extension is published as [`jameswoolfenden.ghat`](https://marketplace.visualstudio.com/items?itemName=jameswoolfenden.ghat).
- **Tests no longer touch the repo they run from.** When a git hook ran the test suite, the `GIT_DIR` and `GIT_INDEX_FILE` variables it exports reached a test that creates its own throwaway repository, so that test committed and tagged in the real repository and flipped its `core.bare` setting. The test environment now clears every `GIT_*` variable.

## v0.1.62 (2026-12-12)

Listed from the commit titles only; the README has the detail.

- **`ghat check`**, a read-only verification of every pin, with JSON and SARIF output, and **`org --check`** for a whole-estate pin watch.
- **`--json` on every command**, and an exported `VerifyPins` API for other tools.
- Pins to an annotated tag's own object are accepted, and a pinned tag that has moved keeps the existing pin.
- `--exclude` matches paths relative to the scan root.

## Not done yet

- [#76](https://github.com/JamesWoolfenden/ghat/issues/76) slice 2: `Chart.lock` and `index.yaml` checks for moved versions in classic chart repositories, and reading Argo CD native OCI sources.
- [#73](https://github.com/JamesWoolfenden/ghat/issues/73) stages 2 and 3: pinning MCP servers with `swipe`/`sift`, and online verification.
- The VS Code extension has no exclude setting. Its only settings are `ghat.path` and `ghat.githubToken`; per-line `# ghat:suppress` is the only way to silence a finding in the editor.
