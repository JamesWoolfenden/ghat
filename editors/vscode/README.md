# ghat — CI Supply-Chain Linter

Flags unpinned references in your CI and build files as you type, and pins them to immutable commit SHAs or digests with a quick fix. It is a thin client for the `ghat lsp` language server.

## What it checks

| Finding | Files |
| --- | --- |
| `uses:` or `rev:` not pinned to a 40-character commit SHA | GitHub Actions, pre-commit |
| Container image not pinned to a `sha256:` digest | GitLab CI, Dockerfile |
| Missing or `write-all` `permissions:` block | GitHub Actions |
| `pull_request_target` with a PR-head checkout, or `github.event.*` in `run:` | GitHub Actions |
| No job timeout | GitHub Actions, GitLab CI |
| Secrets exposed in `env:`, no `concurrency:` block | GitHub Actions |

Hover a finding for the reason and the fix. Quick fixes: pin to SHA, pin to digest, insert a least-privilege `permissions:` block, or suppress with `# ghat:suppress`.

## Requirements

The `ghat` binary must be on your `PATH` (`go install github.com/jameswoolfenden/ghat@latest`), or set `ghat.path`. Set `GITHUB_TOKEN`, or `ghat.githubToken`, so the pin actions can call the GitHub API without hitting rate limits.

## Settings

| Setting | Default | Purpose |
| --- | --- | --- |
| `ghat.path` | `ghat` | Path to the ghat binary |
| `ghat.githubToken` | empty | GitHub token for the pin actions; falls back to `$GITHUB_TOKEN` |

Both settings can only be set in user or machine settings, not workspace settings, because the extension runs an external binary.

## More

Project, CLI and documentation: <https://github.com/JamesWoolfenden/ghat>
