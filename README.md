# ghat

![alt text](ghat.png "ghat")

[![Maintenance](https://img.shields.io/badge/Maintained%3F-yes-green.svg)](https://GitHub.com/jameswoolfenden/ghat/graphs/commit-activity)
[![Build Status](https://github.com/JamesWoolfenden/ghat/workflows/CI/badge.svg?branch=master)](https://github.com/JamesWoolfenden/ghat)
[![Latest Release](https://img.shields.io/github/release/JamesWoolfenden/ghat.svg)](https://github.com/JamesWoolfenden/ghat/releases/latest)
[![GitHub tag (latest SemVer)](https://img.shields.io/github/tag/JamesWoolfenden/ghat.svg?label=latest)](https://github.com/JamesWoolfenden/ghat/releases/latest)
![Terraform Version](https://img.shields.io/badge/tf-%3E%3D0.14.0-blue.svg)
[![pre-commit](https://img.shields.io/badge/pre--commit-enabled-brightgreen?logo=pre-commit&logoColor=white)](https://github.com/pre-commit/pre-commit)
![holden](https://img.shields.io/badge/holden-scanned-brightgreen)
[![Github All Releases](https://img.shields.io/github/downloads/jameswoolfenden/ghat/total.svg)](https://github.com/JamesWoolfenden/ghat/releases)
[![codecov](https://codecov.io/gh/JamesWoolfenden/ghat/graph/badge.svg?token=P9V791WMRE)](https://codecov.io/gh/JamesWoolfenden/ghat)
[![OpenSSF Scorecard](https://api.securityscorecards.dev/projects/github.com/JamesWoolfenden/ghat/badge)](https://securityscorecards.dev/viewer/?uri=github.com/JamesWoolfenden/ghat)
[![OpenSSF Best Practices](https://www.bestpractices.dev/projects/12800/badge)](https://www.bestpractices.dev/projects/12800)

Ghat pins everything your pipelines pull in to an immutable reference: **Terraform modules and providers**, GitHub Actions, GitLab CI and Kubernetes images, and pre-commit hooks. It runs as one binary, with no bot or hosted service.

```shell
ghat sweep -d .          # pin every supported file type in this repo
ghat swot -d . --stable 14   # pin actions, but only to releases at least 14 days old
```

## Why ghat?

Renovate and Dependabot are good at keeping dependencies up to date through pull requests. Ghat is for making what you already have immutable, wherever you run it:

- **Terraform modules pinned to a commit.** A registry `version = "0.3.12"` is a pointer the publisher can move. Ghat rewrites it as a `git::` source pinned to a commit SHA, and pins providers to exact versions ([example](#terraform-modules)).
- **Moved-tag detection.** If a tag you already pinned now points to a different commit, ghat keeps your existing pin and fails. That is how the tj-actions/changed-files compromise worked ([details](#tag-mutation-detection)).
- **A read-only guardrail.** [`ghat check`](#check) verifies every pin (unpinned refs, moved tags, imposter commits, cooldown, advisories) and exits non-zero, with `--json` and SARIF output, for CI, pre-commit or an AI coding agent. [`ghat org --check`](#org) watches a whole estate.
- **A release cooldown with no bot.** `--stable N` only accepts releases that are at least N days old, across Actions, Terraform modules and providers, pre-commit hooks, submodules and images, and it works the same in a local run, a pre-commit hook or CI. A known security advisory on your pinned version lifts the cooldown so the fix is not delayed.
- **More than GitHub Actions.** It also covers GitLab CI images, Kubernetes manifests, Dockerfiles and pre-commit hooks, from one command.
- **Runs anywhere.** Use it locally, as a pre-commit hook, as a GitHub Action, or across a whole org in one go with [`ghat org`](#org).
- **Risk scoring.** [`ghat audit`](#audit) flags stale or risky dependencies before you pin them.

> **New to ghat?** Start with the [hands-on tutorial](TUTORIAL.md). It walks you from your first pin to an org-wide rollout.

## What it changes

### Terraform modules

```terraform
module "ip" {
  source      = "JamesWoolfenden/ip/http"
  version     = "0.3.12"
  permissions = "pike"
}
```

Becomes:

```terraform
module "ip" {
  source      = "git::https://github.com/JamesWoolfenden/terraform-http-ip.git?ref=a6cf071d14365133f48ed161812c14b00ad3c692"
  permissions = "pike"
}
```

### Terraform providers

Ghat queries the Terraform Registry and pins each provider to its latest stable release:

```hcl
terraform {
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 5.0"
    }
  }
}
```

Becomes:

```hcl
terraform {
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "6.22.1"
    }
  }
}
```

### GitHub Actions

```yml
   ## sets up go based on the version
      - name: Install Go
        uses: actions/setup-go@v4.0.1
        with:
          go-version: ${{ matrix.go-version }}

      ## checks out our code locally, so we can work with the files
      - name: Checkout code
        uses: actions/checkout@v3.5.3
```

Becomes

```yml
      ## sets up go based on the version
      - name: Install Go
        uses: actions/setup-go@fac708d6674e30b6ba41289acaab6d4b75aa0753 # v4.0.1
        with:
          go-version: ${{ matrix.go-version }}

      ## checks out our code locally, so we can work with the files
      - name: Checkout code
        uses: actions/checkout@c85c95e3d7251135ab7dc9ce3241c5835cc595a9 # v3.5.3
```

Ghat will use your GitHub credentials, if available, from your environment using the environmental variables GITHUB_TOKEN or GITHUB_API, but it can also drop back to anonymous access, the drawback is that this is severely rate limited by gitHub.

### GitLab CI images

Ghat replaces mutable image tags with immutable SHA256 digests:

```yaml
build-job:
  stage: build
  image: golang:1.21
  script:
    - go build
```

Becomes:

```yaml
build-job:
  stage: build
  image: golang@sha256:4746d26432a9117a5f58e95cb9f954ddf0de128e9d5816886514199316e4a2fb # 1.21
  script:
    - go build
```

## Table of Contents

<!--toc:start-->
- [ghat](#ghat)
  - [Why ghat?](#why-ghat)
  - [What it changes](#what-it-changes)
  - [Table of Contents](#table-of-contents)
  - [Install](#install)
    - [MacOS](#macos)
    - [Windows](#windows)
    - [Docker](#docker)
  - [Usage](#usage)
    - [swot](#swot)
      - [directory](#directory-scan)
      - [file](#file-scan)
      - [stable](#stable-releases)
    - [stun](#stun)
      - [directory scan](#directory-scan-1)
      - [dry-run](#dry-run)
    - [shake](#shake)
      - [directory scan](#directory-scan-2)
      - [file scan](#file-scan-1)
    - [swipe](#swipe)
    - [sift](#sift)
    - [kube](#kube)
    - [sweep](#sweep)
    - [harden](#harden)
    - [audit](#audit)
    - [check](#check)
    - [org](#org)
    - [pre-commit](#pre-commit)
  - [Editor integration](#editor-integration)
  - [What's new](#whats-new)
  - [JSON output](#json-output)
  - [Running alongside Renovate](#running-alongside-renovate)

<!--toc:end-->

## Install

Download the latest binary here:

<https://github.com/JamesWoolfenden/ghat/releases>

Install from code:

- Clone repo
- Run `go install`

Install remotely:

```shell
go install  github.com/jameswoolfenden/ghat@latest
```

### MacOS

```shell
brew tap jameswoolfenden/homebrew-tap
brew install jameswoolfenden/tap/ghat
```

### Windows

I'm now using Scoop to distribute releases, it's much quicker to update and easier to manage than previous methods,
you can install scoop from <https://scoop.sh/>.

Add my scoop bucket:

```shell
scoop bucket add iac https://github.com/JamesWoolfenden/scoop.git
```

Then you can install a tool:

```bash
scoop install ghat
```

### Docker

```shell
docker pull jameswoolfenden/ghat
docker run --tty --volume /local/path/to/repo:/repo jameswoolfenden/ghat swot -d /repo
```

<https://hub.docker.com/repository/docker/jameswoolfenden/ghat>

### GitHub Action

Pin everything in your repo on a schedule and open a PR with the changes:

```yaml
name: ghat
on:
  schedule:
    - cron: 0 4 * * 1
  workflow_dispatch:

permissions:
  contents: write
  pull-requests: write

jobs:
  pin:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v6
      - uses: JamesWoolfenden/ghat@v0  # ghat will rewrite this to a SHA
        with:
          directory: .
          stable: 7  # only releases at least 7 days old
      - uses: peter-evans/create-pull-request@v8
        with:
          commit-message: "chore: pin dependencies to immutable refs"
          title: "chore: pin dependencies to immutable refs"
          branch: ghat/pin
```

Or fail a PR that introduces unpinned refs or a moved tag (see [check](#check) for SARIF upload):

```yaml
- uses: JamesWoolfenden/ghat@v0
  with:
    verb: check
```

Inputs: `verb` (default `sweep`), `directory` (default `.`), `file`, `exclude`, `stable` (release cooldown in days, as `--stable`; ignored by `audit` and `harden`), `dryrun`, `github_token` (default `${{ github.token }}`), and for `check`: `sarif` (write a SARIF report to this path), `fail_on` (default `error`), `offline`.

## Usage

To authenticate the GitHub Api you should set up your GitHub Personal Access Token as the environment variable
*GITHUB_API* or *GITHUB_TOKEN*, it will fall back to using anonymous if you don't but RATE LIMITS.

### swot

#### Directory scan

This will look for the .github/workflow folder and update all the files it finds there, and display a diff of the changes made to each file:

```bash
$ghat swot -d .
```

#### File scan

```bash
$ghat swot -f .\.github\workflows\ci.yml
```

#### Stable releases

If you're concerned that the very latest release might be too fresh, and would rather have the latest from 2 weeks ago?
I got you covered:

```bash
$ghat swot -d . --stable 14
```

The cooldown applies to every pinner, using each source's own publish date:

| pinner | date used |
| --- | --- |
| `swot`, `swipe`, `sift`, `sub` (GitHub) | commit date of the tag |
| `shake` | the Terraform Registry `published-at` of the version |
| `kube`, `dock`, `stun` (images, tagged or not) | the image build date of each candidate tag |
| `org` | `--stable N`, passed to every repo |

If a date can't be found the item is skipped with a warning, never pinned to the newest version. Hooks and submodules hosted outside GitHub are dated from a blobless clone through your own `git`, so your credential helpers still apply.

##### Image tags move like Actions do

An image with an explicit tag is treated the way an Action is: ghat moves it to the newest release, and `--stable` holds back releases that are too new.

```text
FROM python:3.11-slim          ->  FROM python:3.13-slim@sha256:...
FROM alpine:3.20@sha256:...    ->  FROM alpine:3.24@sha256:...   (tag and digest move together)
```

- The tag keeps its shape: the same variant suffix (`-slim`, `-alpine`, `-bookworm`), the same number of version components, and the same `v` prefix. `3.11-slim` never becomes `3.13.1` or `3.13-alpine`.
- **Major versions are included.** `postgres:15` becomes `postgres:17`, which for a database or a language runtime can break a build. Use `--pin-only` to pin the tag you wrote to its digest without moving it. Tags that are not versions (`latest`, `bookworm`) are pinned, not moved.
- A tag that comes from a variable (`FROM python:${V}`) is pinned but never moved, since the file text would no longer match what was resolved.
- If the registry can't be listed or a candidate's build date can't be found, the tag is left as written.
- An image already pinned as `repo@sha256:... # 3.11` has its tag in the comment. That tag is followed the same way: if a newer release exists, the digest and the comment move together, and if not, the line is left exactly as it is. A comment that isn't a version (`# pinned by security`) is never read as a tag.

`--pin-only` is available on `dock`, `kube`, `stun`, `org`, `swot` and `all`.

##### Security fixes skip the cooldown

A cooldown that delays every update also delays security fixes. For GitHub Actions, pre-commit hooks, Terraform providers and GitHub-hosted Terraform modules, ghat asks [OSV](https://osv.dev) whether the version or commit you currently have pinned has a known advisory. If it does, the cooldown is lifted for that dependency, the latest release is used, and the advisory IDs are logged. If OSV can't be reached the normal cooldown applies. For a pre-commit hook the lookup is by commit first, and when that finds nothing by the package the hook repository is published as (PyPI, npm or a Go module named after it, at the version its tag names), because an advisory filed only under a package ecosystem has no git range for the hook's repository. A package advisory only counts when it points back at the hook's GitHub owner, so an unrelated project with the same name is ignored; `mirrors-*` repos, which republish someone else's package under its own version numbers, are matched by name. A hook pinned to a bare SHA with no `# frozen:` tag names no version, so only the commit lookup applies to it. This only runs when `--stable` is set.

For providers, a version constraint such as `~> 5.0` doesn't say what is installed, so ghat reads the version `terraform init` selected from `.terraform.lock.hcl` next to the `.tf` file. `ghat audit` runs the same lookup and reports an affected pin as RISK.

#### Excluding paths

Use `--exclude` with a regex to skip scanned paths — useful in pre-commit hooks with `always_run: true`, where ghat would otherwise also process fixture files:

```bash
$ghat swot -d . --exclude '^tests/fixtures/'
```

`--exclude` is available on `swot`, `swipe`, `shake`, `sift`, `kube`, `dock`, `sub`, `all`, `audit` and `check`.

The pattern is matched against the path relative to the scan root (for example `example/lsp/ci.yml`), so anchor it as `^example/`. A pattern with a leading slash, such as `/example/`, never matches.

#### Tag mutation detection

When `swot` processes a workflow file that already has a pinned action (`action@sha # vX.Y.Z`), it checks whether the SHA GitHub now resolves for that same tag matches what was previously pinned. `dock`, `kube`, `stun` and `sweep` do the same for image digests. If the tag name is unchanged but the SHA or digest has changed, ghat **keeps the existing pin**, writes the file's other changes and exits non-zero:

```text
WARN  SUSPICIOUS: actions/checkout@v4.2.2 — pinned abc123... now resolves to def456... with the same tag (new commit: UNSIGNED).
      The tag may have been moved. Verify before accepting.
WARN  kept existing pin ref=actions/checkout@v4.2.2
```

This is a sign that a repository maintainer (or attacker) has rewritten a published tag to point to a different commit — the pattern behind the tj-actions/changed-files compromise. The warning includes the new commit's signature status (`signed, verified` / `signed, unverified — <reason>` / `UNSIGNED`) to help triage. Review the new commit; if the move is legitimate, rerun with `--accept-moved-tags` to write the new pin. `ghat org` reports moved tags per repo, still opens the PR for the other pins, and fails the run.

[`ghat check`](#check) reports the same thing as a `moved-tag` finding without writing anything, and also catches a moved tag when no newer release exists.

## Substitutions

Sometimes an action or pre-commit hook you depend on is abandoned, taken over, or superseded by a fork. Substitutions let ghat swap the old reference for a trusted replacement before pinning, so every repo that references the old name gets silently migrated.

### Built-in defaults

ghat ships with a set of known substitutions embedded in the binary (`src/core/substitutions.yml`):

```yaml
substitutions:
  - from: iamnotaturtle/auto-gofmt
    to: JamesWoolfenden/auto-gofmt
```

These are applied automatically — no configuration required.

### User-defined substitutions

Add your own rules in `~/.ghat.yml`. They are merged with (and can override) the built-in defaults:

```yaml
substitutions:
  - from: old-org/abandoned-action
    to: your-org/maintained-fork
```

### Per-repo substitutions

A `.ghat.yml` in the root of the repo being processed is also loaded and merged last, so it takes precedence over both the built-in defaults and your global config:

```yaml
substitutions:
  - from: company/legacy-action
    to: company/new-action
```

### What gets substituted

- `uses:` lines in GitHub Actions workflows (the action owner/repo is swapped and re-pinned to the fork's latest SHA)
- `repo:` lines in `.pre-commit-config.yaml` (both the URL and the `rev:` are rewritten)

### stun

Stun updates GitLab CI/CD container image references to use immutable SHA256 digests instead of mutable tags. This prevents supply chain attacks through image tampering and ensures build reproducibility.

#### Directory scan

This will look for `.gitlab-ci.yml` in the directory and update all container image references:

```bash
$ghat stun -d .
```

#### Dry-run

Preview changes without modifying the file:

```bash
$ghat stun -d . --dry-run
```

**Features:**

- Supports both simple (`image: golang:1.21`) and complex (`image: { name: golang:1.21 }`) image formats
- Works with Docker Hub, GitHub Container Registry (ghcr.io), and custom OCI registries
- Automatically skips GitLab CI variables (e.g., `$CI_REGISTRY_IMAGE`)
- Preserves original tag as a comment for readability
- Shows colored diff of changes

**Example output:**

```yaml
# Before
image: node:18-alpine

# After
image: node@sha256:8d6421d663b4c28fd3ebc498332f249011d118945588d0a35cb9bc4b8ca09d9e # 18-alpine
```

### shake

Shake updates Terraform provider versions to their latest stable releases by querying the Terraform Registry API. It replaces version constraints with specific version numbers.

#### Directory scan

Scan all Terraform files in a directory for provider updates:

```bash
$ghat shake -d .
```

#### File scan

Update providers in a specific file:

```bash
$ghat shake -f providers.tf
```

**Features:**

- Queries the official Terraform Registry API for latest versions
- Replaces version constraints (`~>`, `>=`, etc.) with specific versions
- Supports all Terraform Registry providers
- Skips pre-release versions by default
- Shows colored diff of changes
- `--dryrun` flag for preview
- `--continue-on-error` flag to process all files even if some fail

**Example:**

```hcl
# Before
terraform {
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 5.0"
    }
    random = {
      source  = "hashicorp/random"
      version = ">= 3.0"
    }
  }
}

# After
terraform {
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "6.22.1"
    }
    random = {
      source  = "hashicorp/random"
      version = "3.7.2"
    }
  }
}
```

### Swipe

Updates Terraform modules to use secure module references, and displays a file diff:

```bash
 ghat swipe -f .\registry\module.git.tf -update
        _           _
 __ _ | |_   __ _ | |_
/ _` || ' \ / _` ||  _|
\__, ||_||_|\__,_| \__|
|___/
version: 9.9.9
1:42PM INF module source is git::https://github.com/terraform-aws-modules/terraform-aws-memory-db.git?depth=1 of type shallow and cannot be updated
module "ip" {
  source      = "git::https://github.com/JamesWoolfenden/ip/terraform-http"
  v-ip.git?rersion     f= "aca5d0.4513.1698f2f564913cfcc3534780794c800"
  permissions = "pike"
}
```

The update flag can be used to update the reference, the default behaviour is just to change the reference to a git bashed hash.

### sift

Sift updates pre-commit configs with the latest hooks using hashes.
Commands are similar, but only the directory is needed:

```shell
ghat sift -d .
```

The flag dryrun is also supported. Example outcome display:

```yaml
    - hooks:
        - id: forbid-tabs
          exclude: binary|\.bin$|rego|\.rego$|go|\.go$
          exclude_types:
            - python
            - javascript
            - dtd
            - markdown
            - makefile
            - xml
      repo: https://github.com/Lucas-C/pre-commit-hooks
      rev: 762c66ea96843b54b936fc680162ea67f85ec2d7
```

### kube

Kube pins container image references in Kubernetes manifests to immutable SHA256 digests, preventing supply chain attacks through mutable image tags. It supports Deployment, StatefulSet, DaemonSet, Job, CronJob, ReplicaSet, and Pod resources, including multi-document YAML files.

#### Directory scan

```bash
ghat kube -d ./k8s
```

#### File scan

```bash
ghat kube -f deployment.yaml
```

#### Dry run

```bash
ghat kube -d . --dryrun
```

A manifest like:

```yaml
spec:
  template:
    spec:
      initContainers:
        - name: init
          image: busybox:1.36
      containers:
        - name: app
          image: nginx:1.25
```

Becomes:

```yaml
spec:
  template:
    spec:
      initContainers:
        - name: init
          image: busybox@sha256:37f7b378a29ceb4c551b1b5582e27747b855bbfaa73fa11914fe0df028dc581f # 1.36
      containers:
        - name: app
          image: nginx@sha256:a484819eb60211f5299034ac80f6a681b06f89e65866ce91f356ed7c72af059c # 1.25
```

Variable references such as `$(IMAGE_TAG)` are skipped automatically.

#### Helm chart pinning

`kube` also pins OCI Helm charts by digest, and `sweep` includes this. Only **helmfile** is rewritten, because it is the one format that accepts a digest in the version field:

```yaml
releases:
  - name: app
    chart: oci://registry-1.docker.io/bitnamicharts/nginx
    version: "18.2.0@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
```

This needs helmfile 1.3.0 or later and Helm 3.17.0 or later. Other places a chart is referenced are audited but not rewritten, because their tools reject a digest or do not document one:

| file | pinned? |
| --- | --- |
| `helmfile.yaml` (OCI charts) | yes, `version: "<ver>@sha256:..."` |
| `Chart.yaml` `dependencies` | audit only (no digest field in Helm) |
| Argo CD `Application` with `chart:` | audit only (`targetRevision` cannot take a digest) |
| Terraform `helm_release` | audit only (digest in `chart` unverified) |

Classic `https://` chart repositories are never rewritten in place; they are recorded in a lock file instead (see [Helm lock file](#helm-lock-file)). A version that now has a different digest is kept and reported (use `--accept-moved-tags` to take it). `--stable N` skips versions whose manifest `org.opencontainers.image.created` annotation is newer than N days (it falls back to the chart config blob's created time); if the registry gives neither, ghat warns and pins anyway. `# ghat:suppress` on the `version` line skips a chart. Argo CD native OCI sources (`targetRevision: sha256:...`) are not read yet.

#### Helm lock file

Classic `https://` chart repositories have no digest syntax, so ghat records the digest in `.ghat/helm.lock.yml` and checks it later. Commit this file.

```yaml
charts:
  - repository: https://charts.example.com
    chart: nginx
    version: 18.2.0
    digest: sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
```

- **Written by** `ghat kube`, `sweep` and `kube -f`, for charts in a `https://` repository (no userinfo) with a literal version that is not suppressed. The digest comes from the repository's `index.yaml`.
- **Enforced only by `ghat check`**, online. Helm itself never reads the file, so `helm install` is not protected by it.
- **Trust on first use**: the first digest ghat sees is recorded as good. `ghat check` detects a version whose `index.yaml` digest later changes (a republish), including an entry whose digest has been dropped. ghat records the digest the repository publishes and does not download or hash the chart archive, so a swapped `.tgz` behind an unchanged index is not caught, and neither is a chart that was unsafe when recorded.
- **`.ghat/helm.lock.yml` is a trust anchor.** Review changes to it like any lock file, because `ghat check` accepts whatever digest the committed file holds.
- A version that now has a different digest keeps the old entry and exits non-zero. `--accept-moved-tags` records the new one. `--stable N` uses the index entry's `created` time (if it has none, ghat warns and records anyway). `--dry-run` writes nothing. A repository that cannot be fetched is warned about and skipped.
- A corrupt lock file, or one with two entries for the same repository, chart and version, fails the run once and is never overwritten.
- Classic repositories that need basic auth are not supported: ghat warns and skips them when recording, and `ghat audit` then reports them as unrecorded. Suppress that with `# ghat:suppress` on the version line. A repository URL with a query string or fragment is treated the same way, so a token in the URL is never fetched or logged.
- `--stable N` applies only when a chart is first recorded; a version that is already in the lock skips the cooldown.
- A pin such as `v1.2.3` or `=1.2.3` is matched against the index by exact string, so write the version exactly as the index lists it.

`Chart.lock` is not a substitute: its `digest:` hashes the dependency requirements, not the chart archive.

### sweep

Runs every pinner (swot, stun, sift, swipe, shake, kube, dock) against a directory in one pass.

```shell
ghat sweep -d .
```

Useful in CI when you don't want to enumerate which file types a repo contains.

### harden

Applies the mechanical workflow hardening fixes that auditors such as [zizmor](https://github.com/zizmorcore/zizmor) report but do not fix:

- adds `persist-credentials: false` to `actions/checkout` steps (jobs that push or open PRs are left alone and reported)
- adds top-level `cache-mode: none` to release workflows (tag pushes and `release` triggers)
- adds job-level `cache-mode: none` to a job that publishes (`npm publish`, `vsce publish`, `twine upload`, `cargo publish`, `docker push`, `gh release create`/`upload`, goreleaser, a docker build with `push: true`, and the like) in a workflow that runs on `workflow_dispatch` but is not a release workflow. It is a literal, never an expression, because GitHub does not document whether `cache-mode` accepts one. A job that already sets its own `cache-mode` is left alone
- reports, without changing, `cache-mode: write` on low-trust triggers and `permissions: read-all` on `pull_request` workflows

```shell
ghat harden -d . --dry-run
ghat harden -d .
```

ghat is not a general auditor. Run zizmor for a full audit and use `ghat harden` to fix what it can. `swot` also pins `uses: docker://image:tag` steps to `docker://image@sha256:...`.

### audit

Scores each of your dependencies as a supply-chain risk. Reads go.mod, `.github/workflows/`, `.pre-commit-config.yaml`, and Terraform module sources, resolves each to its GitHub repo, then runs the checks below against that repo and buckets it as `ok`, `STALE`, or `RISK`. Exits 1 if any `RISK` deps are found.

```shell
ghat audit -d .
ghat audit -d . --source go,gha
ghat audit -d . --source go --deep
```

`--source` narrows to one or more of `go`, `gha`, `pre-commit`, `terraform`,
`npm`, `pypi`, `cargo`, `gem` (default: all that have a manifest present).
`--deep` walks transitive Go modules via `go list -m all`.

| source | manifest read | repo resolved via |
| --- | --- | --- |
| `go` | `go.mod` | go-import meta tag |
| `gha` | `.github/workflows/*.yml` | `uses:` owner/repo |
| `pre-commit` | `.pre-commit-config.yaml` | `repo:` URL |
| `terraform` | `*.tf` | module `source` |
| `npm` | `package.json` | registry.npmjs.org |
| `pypi` | `requirements*.txt`, `pyproject.toml` | pypi.org |
| `cargo` | `Cargo.toml` | crates.io |
| `gem` | `Gemfile` | rubygems.org |

Checks (✓ pass / ✗ fail / - n/a):

| check | severity | what it means |
| --- | --- | --- |
| `ci-pinned` | RISK | the dep's own workflows pin every `uses:` to a SHA |
| `permissions` | RISK | every workflow declares a top-level `permissions:` block (no default write-all) |
| `known-advisory` | RISK | the version you pinned has no advisory on [OSV](https://osv.dev) (GitHub Actions only; skipped when there is no version tag) |
| `dangerous-trigger` | RISK | no `pull_request_target` + PR-head checkout, no `${{ github.event.* }}` in `run:` |
| `signed-pin` | STALE | the SHA you pinned is a signed/verified commit — catches account takeover, not malicious maintainers |
| `maintained` | STALE | a release or push in the last 365 days |
| `alive` | STALE | repo exists and is not archived/disabled |

Sample output:

```text
[RISK ] gha        actions/checkout                  actions/checkout       3/6
        ✓ signed-pin  ✗ ci-pinned (0/21)  ✗ permissions (7/7 default write-all)  ✗ dangerous-trigger (update-main-version.yml: github.event in run:)  ✓ maintained (115d)  ✓ alive
          codeql-analysis.yml: github/codeql-action/init@v3
          ... and 20 more
[ok   ] gha        goreleaser/goreleaser-action      goreleaser/goreleaser-action  6/6

             total    ok  risk stale
  gha           13     1    12     0
```

#### Fixing `signed-pin` on your own repos

If `✗ signed-pin` flags a repo *you* own, turn on SSH commit signing once
(git ≥ 2.34) and every future commit will pass:

```shell
git config --global gpg.format ssh
git config --global user.signingkey ~/.ssh/id_ed25519.pub   # or id_rsa.pub
git config --global commit.gpgsign true
git config --global tag.gpgsign true
```

Then register the same public key as a **signing** key (separate from auth):

- GitHub: Settings → SSH and GPG keys → New SSH key → Key type: **Signing Key**
- GitLab: Preferences → SSH Keys → Usage type: **Authentication & Signing**

Third-party deps failing `signed-pin` aren't yours to fix — that's why the
check is STALE, not RISK.

#### MCP server configs

An MCP server launched as `npx -y some-server` or `uvx some-server` fetches whatever is newest on every start, so the config pins nothing. `audit` reads the MCP client configs checked into your repo (`.mcp.json`, `.vscode/mcp.json`, `.cursor/mcp.json`, `claude_desktop_config.json` and `.gemini/settings.json`; copies under `node_modules` and `vendor` are skipped) and lists each server that starts from a mutable reference under `local unpinned installs`, with the file, the server name and the package or image:

| runner | flagged when |
| --- | --- |
| `npx`, `bunx`, `pnpm dlx`, `yarn dlx` | the package has no exact version (none, `@latest`, `@next`, a range such as `@1` or `@^1.2.0`), or a git spec has no `#<commit>` |
| `uvx`, `uv tool run`, `pipx run` | the package has no `==` version (`pkg@1.2.3` also counts as pinned) |
| `docker run`, `podman run` | the image has no `@sha256:` digest |

A launch through `cmd /c npx ...` is read as `npx`. Servers reached by `url` and local commands such as `node server.js` have nothing to pin and are not reported. Rewriting these to exact versions (`swipe`/`sift`) and checking the pinned version exists upstream are not implemented yet.

#### Where dependencies come from

A lockfile pins *what* is installed, not *where it comes from*: change a package's `resolved` URL and its integrity hash together and `npm ci` still passes. `audit` also lists dependencies whose source is somewhere unexpected, from files in the audited directory (anything under `node_modules`, `vendor` and `.terraform` is skipped):

| file | flagged |
| --- | --- |
| `package-lock.json` | `resolved` URLs on a host that isn't an allowed registry (grouped per host) |
| `package.json` | `git:`, `github:`, `user/repo`, `http(s):` specs as `RISK`; `file:` / `link:` as informational |
| `.npmrc` | `registry=` and `@scope:registry=` on a host that isn't allowed |
| `go.mod` | `replace` to a different module as `RISK`; `replace` to a local path as informational |
| `requirements*.txt` | `--index-url`, `--extra-index-url`, `--find-links` on a host that isn't allowed |

`registry.npmjs.org`, `registry.yarnpkg.com`, `pypi.org` and `files.pythonhosted.org` are allowed by default. Add your own (an internal Artifactory or Nexus) with `--registry`:

```shell
ghat audit -d . --registry artifactory.example.com
```

#### Helm chart audit

`audit` also reads Helm chart references in `Chart.yaml`, helmfiles, Argo CD `Application` manifests and Terraform `helm_release` resources, and reports:

- a chart with no version, or a range (`~>`, `^`, `>=`, `*`), as `RISK`;
- an `http://` repository as `RISK`;
- an OCI chart pinned by version only, in a format that accepts a digest (helmfile), as `RISK`;
- a repository host outside the `--registry` allowlist, as informational only, and only when an allowlist is configured;
- an eligible `https://` chart with no entry in `.ghat/helm.lock.yml`, as `RISK`;
- a `Chart.yaml` with `https://` or `http://` dependencies and no `Chart.lock`, as `RISK`;
- a dependency missing from `Chart.lock`, or locked at a version that does not satisfy the `Chart.yaml` constraint, as `RISK`;
- a corrupt `.ghat/helm.lock.yml`, as one `RISK` per scan.

Until `ghat kube` has been run once to record them, the audit flags every existing `https://` chart as unrecorded.

A chart with no `repository` field is not host-checked. `# ghat:suppress` on the version line silences a chart.

Any `RISK` makes the command exit non-zero. `yarn.lock`, `pnpm-lock.yaml`, `uv.lock` and a `--base <ref>` diff mode are not covered yet.

### check

`ghat check` is read-only. It verifies every pin in a directory or file and exits non-zero when it finds a problem, so it can be a required status check, a pre-commit hook or a guardrail for an AI coding agent. It never writes.

```shell
ghat check -d .                      # online checks, table output
ghat check -d . --offline            # static checks only, no network requests
ghat check -d . --stable 7           # also flag pins committed in the last 7 days
ghat check -d . --exclude '^example/' # skip paths, e.g. deliberately bad demo files
ghat check -d . --sarif > ghat.sarif # SARIF 2.1.0 for code scanning
ghat --json check -d .               # one JSON report on stdout
```

It reads GitHub workflows and composite actions, pre-commit configs, Dockerfiles, GitLab CI, Kubernetes manifests, Compose files and Terraform modules. Vendored directories (`node_modules`, `vendor`, virtualenvs) are skipped, and `# ghat:suppress` is honoured.

| check | severity | needs network | what it means |
| --- | --- | --- | --- |
| `unpinned` | error | no | a tag, branch, registry version or missing ref that the publisher can move |
| `short-sha` | error | no | an abbreviated commit SHA, which is cheap to collide |
| `no-tag-comment` | warning | no | a SHA pin with no `# tag` comment, so neither a reviewer nor ghat can tell what it is |
| `moved-tag` | error | yes | the tag in the pin's comment now resolves to a different commit or digest |
| `tag-missing` | error | yes | the tag in the pin's comment no longer exists upstream |
| `not-upstream` | error | yes | the pinned commit is not in the upstream repository's history (an imposter commit from a fork) |
| `too-fresh` | warning | yes | the pinned commit is newer than `--stable N` days |
| `known-advisory` | error | yes | OSV has an advisory against the pinned version |
| `lookup-failed` | note | yes | an online check could not complete; it never fails the run on its own |

Helm charts in the lock file are checked too (see [Helm lock file](#helm-lock-file)): a version whose digest in the repository's `index.yaml` differs from the lock is a `moved-tag` error with kind `helm`; a repository that cannot be fetched is a `lookup-failed` note, and an unreadable lock is one `lookup-failed` warning. `ghat org --check` does not run the Helm check.

`--fail-on error|warning|note` sets the lowest severity that fails the run (default `error`). Exit codes: `0` clean, `1` findings at or above `--fail-on`, `2` the check itself could not run.

#### In CI, with code scanning

```yaml
permissions:
  contents: read
  security-events: write

jobs:
  check:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v6
      - uses: JamesWoolfenden/ghat@v0
        with:
          verb: check
          sarif: ghat.sarif
      - uses: github/codeql-action/upload-sarif@v4
        if: always()
        with:
          sarif_file: ghat.sarif
```

#### As a guardrail for Claude Code

A `PostToolUse` hook runs the fast offline checks on every file Claude edits. Exit code 2 sends ghat's findings back to Claude so it fixes the pin before moving on. In `.claude/settings.json`:

```json
{
  "hooks": {
    "PostToolUse": [
      {
        "matcher": "Edit|Write",
        "hooks": [
          {
            "type": "command",
            "command": "f=$(jq -r '.tool_input.file_path // empty'); [ -z \"$f\" ] && exit 0; ghat --quiet check --offline -f \"$f\" >&2 || exit 2"
          }
        ]
      }
    ]
  }
}
```

Files ghat doesn't read give no findings, so the hook is silent for everything else.

#### From Go

The same checks are a library call, for tools such as holden. Static checks make no requests; set `Online` to add the network checks:

```go
findings := core.VerifyPins(".github/workflows/ci.yml", content, core.VerifyOptions{Online: false})
```

Use `core.NewVerifier(opts).Verify(...)` to share lookups across many files.

### org

Runs `sweep` against every non-fork repo owned by a user, organisation, or GitLab group, and optionally opens a PR/MR with the pinning changes. Use this to roll out SHA-pinning across an entire estate in one shot.

```shell
# dry-run across every repo the token owns
ghat org --dry-run

# pin and open PRs for every repo in an org
ghat org --owner my-org --pr

# target specific repos only
ghat org --repo my-org/app --repo my-org/infra --pr --auto-merge

# GitLab (gitlab.com or self-hosted)
ghat org --provider gitlab --owner my-group --pr
ghat org --provider gitlab --base-url https://gitlab.example.com --owner my-group --pr
```

Each repo is shallow-cloned to a temp dir, swept, and (with `--pr`) pushed to `--branch` (default `ghat/pin-dependencies`) before a PR/MR is opened. Re-running is idempotent: if the branch and PR already exist they're force-pushed and refreshed rather than duplicated. `--auto-merge` enables squash-auto-merge on each PR where the repo allows it.

`--token` falls back to `$GITHUB_TOKEN` / `$GITLAB_TOKEN`. The token needs `repo` scope on GitHub, or `api` + `write_repository` on GitLab. `--offset`/`--limit` let you shard a large org across multiple runs, and `--rate-threshold` pauses before exhausting the GitHub rate limit.

The summary also reports **gaps**: version-pinned installs ghat doesn't yet rewrite (e.g. `go install …@v1.2.3`, `pip install foo==1.0`, `curl …/releases/download/…`) so you can see what's left to lock down by hand.

#### Watching an estate with `--check`

`ghat org --check` runs [`ghat check`](#check) on every repo instead of pinning. It only reads: nothing is committed, pushed or opened. Lookups are shared across repos, each repo's `.ghat.yml` trusted registries apply, and findings carry repo-relative paths. It exits `1` when any repo has a finding at or above `--fail-on` and `2` when a repo could not be checked.

```shell
ghat org --check --owner my-org                  # table per repo
ghat --json org --check --owner my-org > report.json
```

Run it on a schedule to hear about a moved tag in any repo, not only the one you happen to be working in. Wire the failure to whatever notifies you:

```yaml
name: ghat-watch
on:
  schedule:
    - cron: 17 5 * * *
permissions:
  contents: read
jobs:
  watch:
    runs-on: ubuntu-latest
    steps:
      - run: go install github.com/jameswoolfenden/ghat@latest
      - run: ghat --json org --check --owner my-org > ghat-watch.json
        env:
          GITHUB_TOKEN: ${{ secrets.GHAT_READ_TOKEN }}
      - uses: actions/upload-artifact@v4
        if: always()
        with:
          name: ghat-watch
          path: ghat-watch.json
```

## Editor integration

`ghat lsp` is a language server that flags unpinned actions, images and pre-commit revs, missing `permissions:` blocks and dangerous triggers as you type, with quick fixes that pin them.

- **VS Code:** install [ghat — CI Supply-Chain Linter](https://marketplace.visualstudio.com/items?itemName=jameswoolfenden.ghat) from the Marketplace, or run `code --install-extension jameswoolfenden.ghat`. It needs the `ghat` binary on your `PATH`. To install from a file instead, `make vsix` builds `bin/ghat.vsix`.
- **JetBrains:** `make jetbrains-ext` builds `bin/ghat-jetbrains.zip`, which you install from disk.
- **Neovim, Helix, Zed** and the JetBrains Community Edition work through their own LSP clients.

Diagnostics, quick fixes and per-editor setup are in [docs/editor-integration.md](docs/editor-integration.md).

## What's new

What changed in each release and why, from `v0.1.61` on: [docs/whats-new.md](docs/whats-new.md).

## JSON output

Every command takes the global `--json` flag and then writes exactly one JSON document on stdout, so scripts and AI agents can read the result without scraping logs:

```shell
ghat --json sweep -d . --dry-run
```

```json
{
  "tool": "ghat",
  "version": "0.1.61",
  "command": "sweep",
  "findings": [],
  "changes": [
    {
      "file": ".github/workflows/ci.yml",
      "line": 8,
      "before": "      - uses: actions/checkout@v4",
      "after": "      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1"
    }
  ],
  "warnings": [],
  "errors": []
}
```

- `findings` come from `check` (see [check](#check) for the fields).
- `changes` are the lines a pinner rewrote, or would rewrite with `--dry-run`.
- `warnings` are the warning and error log lines, with their fields, e.g. `kept existing pin [ref=actions/checkout@v4.2.2]`.
- `errors` holds the failure, if any. The exit code is unchanged by `--json`, and the report is still written when the run fails.
- `org` adds `repos` (one entry per repository) and `audit` adds `audit` (dependencies, local unpinned installs and dependency sources).

The banner and console log go to stderr, so stdout is only the report. Add `--quiet` to drop the console log too.

## Running alongside Renovate

Renovate and ghat both write to the same lines: action SHAs, image digests, pre-commit `rev`s and Terraform versions. They can share a repo, but only if each one has its own job. Otherwise they undo each other's work or let a change through that the other would have stopped.

**What works together:**

- **GitHub Actions.** ghat writes `uses: actions/checkout@<sha> # v4.2.2`. Renovate's [`helpers:pinGitHubActionDigests`](https://docs.renovatebot.com/modules/manager/github-actions/#digest-pinning-and-updating) uses the same format: it reads the trailing comment as the version and updates the SHA and the comment together. A repo pinned by ghat can be kept current by Renovate.
- **Terraform providers.** ghat pins exact versions, and Renovate bumps an exact version without trouble.

**What clashes:**

- **Moved tags.** Renovate follows the tag in the comment. If `v4.2.2` is moved to a different commit, Renovate opens a digest update PR for the same version and doesn't warn you. ghat keeps the old pin and fails ([tag mutation detection](#tag-mutation-detection)). Run `ghat check` as a required check so a Renovate digest PR for a moved tag fails with `moved-tag`, and don't automerge digest-only updates:

  ```json
  {
    "packageRules": [
      { "matchUpdateTypes": ["digest"], "automerge": false }
    ]
  }
  ```

- **Terraform modules.** ghat drops `version` and rewrites the module as `git::...?ref=<sha>`. Renovate's Terraform manager reads git sources by tag, so it has no version to compare a bare SHA against and stops updating that module. Choose one owner per repo: let ghat keep modules pinned (`ghat swipe --update` moves them on), or leave modules on registry versions for Renovate and don't run `swipe`.
- **Cooldowns.** `--stable N` and Renovate's [`minimumReleaseAge`](https://docs.renovatebot.com/configuration-options/#minimumreleaseage) do the same job. Set them to the same number of days. If they differ, one tool proposes a release the other rejects, and the next `ghat sweep` can rewrite what Renovate just merged. ghat lifts its cooldown when OSV has an advisory against the pinned version, and Renovate's `vulnerabilityAlerts` handling uses rules of its own, so a security fix can still land from one tool before the other.
- **`actions.lock`.** If a repo has `.github/workflows/actions.lock`, Renovate runs `gh actions-lock`, which turns SHA-pinned `uses:` lines back into plain tags and records the SHAs in the lock file. ghat then pins them again on its next run. Use either the lock file or inline pins, not both.

**A split that works:** ghat owns pinning and moved-tag detection, with `ghat check` as a required check. Renovate owns version bumps, with `minimumReleaseAge` set to ghat's `--stable` value and digest-only updates reviewed by a person.

## Help

```bash
 ghat --help
       _           _
 __ _ | |_   __ _ | |_
/ _` || ' \ / _` ||  _|
\__, ||_||_|\__,_| \__|
|___/
version: v0.1.26
NAME:
   ghat - Update GHA dependencies

USAGE:
   ghat [global options] command [command options]

VERSION:
   v0.1.26

AUTHOR:
   James Woolfenden <jim.wolf@duck.com>

COMMANDS:
   all, sweep  runs every pinner (GHA, GitLab, pre-commit, Terraform, Kubernetes, Dockerfiles) against a directory
   audit, sc   scores your dependencies (go.mod, GHA uses:, pre-commit, Terraform, npm, PyPI, Cargo, RubyGems) on supply-chain hygiene
   cache       Manage API response cache
   dock, df    pins Dockerfile FROM and COPY --from images to SHA digests
   kube, k8s   pins container images in Kubernetes manifests to SHA digests
   org         run ghat all across every non-fork repo for a GitHub/GitLab user, org or group
   shake, k    updates Terraform provider versions to latest
   sift, p     updates pre-commit version with hashes
   stun, t     updates Gitlab versions for hashes
   sub, m      updates git submodule pins to latest tagged release SHA
   swipe, w    updates Terraform module versions with versioned hashes
   swot, a     updates GHA versions for hashes
   version, v  Outputs the application version
   help, h     Shows a list of commands or help for one command

GLOBAL OPTIONS:
   --quiet        suppress banner and log output (useful in pre-commit hooks) (default: false)
   --help, -h     show help
   --version, -v  print the version

COPYRIGHT:
   James Woolfenden
```

### pre-commit

I've added a number of pre-commit hooks to this repo that will update your build configs,
update .pre-commit-config.yaml

```yaml
  - repo: https://github.com/JamesWoolfenden/ghat/actions
    rev: v0.0.10
    hooks:
      - id: ghat-go
        name: ghat
        description: upgrade action dependencies
        language: golang
        entry: ghat swot -d .
        pass_filenames: false
        always_run: true
        types: [ yaml ]

```

## Building

```shell
go build
```

or

```Make
Make build
```

## Extending

Log an issue, a pr or an email to jim.wolf @ duck.com.
