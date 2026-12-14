# What's new

Releases since `v0.1.61`, newest first, with the reason for each change. The release pages on GitHub list commits only.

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

- [#73](https://github.com/JamesWoolfenden/ghat/issues/73) stages 2 and 3: pinning MCP servers with `swipe`/`sift`, and online verification.
- The VS Code extension has no exclude setting. Its only settings are `ghat.path` and `ghat.githubToken`; per-line `# ghat:suppress` is the only way to silence a finding in the editor.
