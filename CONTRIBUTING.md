# Contributing

Core reads the pinned JAWS contract and enforces project policy. Include regression coverage for changes to validation or preview behavior. Coding agents should read [AGENTS.md](AGENTS.md).

## Local development setup

For local development, install Go 1.25 or newer, Node.js 24, [pre-commit](https://pre-commit.com) and the GitHub CLI (`gh`).

```sh
git clone https://github.com/Jaws-Platform/core.git
cd core
go mod download
npm ci
pre-commit install
```

The pre-commit hook checks staged Go files with `gofmt` and runs `go vet ./...` for changes to Go code or module files. If formatting fails, run `gofmt -w` on the listed files and stage the result. The commit-message hook runs commitlint.

The contract is a Go dependency. To adopt a new release, update `github.com/Jaws-Platform/contract` with `go get` at the intended tag, run `go mod tidy`, and include `go.mod` and `go.sum` in the Core change. Review decoding and policy behavior against that version's public examples.

Use a current stable Go toolchain for the quality checks. The vulnerability scan downloads the pinned scanner and queries the Go advisory database.

```sh
npm test
make check-go review test demo GO_TEST_FLAGS=-race
make vulncheck
```

## Where a change belongs

Core ships as one on-demand executable. Its built-in workloads have distinct responsibilities.

| Package | Responsibility |
| --- | --- |
| `cmd/jaws-core` | Parse commands, resolve configuration, select the provider and render workload results and exit codes. |
| `internal/config` | Decode literal HCL using the bundled schemas. Resolve onboarding, grants and typed workload bindings. |
| `internal/userconfig` | Read, check and change the named profiles in one person's `~/.jaws/config.hcl`. It holds no secrets and contacts nothing. |
| `internal/workload/site` | Decide which keys may change, bind a preview to a target, reject stale evidence and verify recovery. This package defines the operations it needs from a build and a target. |
| `internal/provider/local` | Inspect the local filesystem, identify and lock the target, verify bytes, and atomically replace or remove files. |
| `internal/provider/s3` | Verify the operator binding and bucket settings, observe owned revisions, and conditionally write new versions or delete markers. Preserve serving metadata and tags on replacements. |
| `internal/provider/cloudfront` | Verify that the distribution serves the bound S3 origin, submit the plan’s idempotent invalidation and report its propagation status. |
| `internal/artifact` | Validate relative file keys and compare SHA-256 inventories shared by the workload and provider. |

A new site storage backend implements the site workload’s target operations. Its implementation must establish writer coordination and stale-write protection for its own storage system. A training or service-release operation belongs in a sibling workload package with its own inputs, success evidence and recovery rules. Durable orchestration belongs to the designated customer-side executor. The CLI may return a receipt and exit.

`make test` checks that configuration imports neither workloads nor providers, and that workloads have no dependency on a concrete provider. CLI tests exercise those boundaries together using the pinned contract’s example HCL, disposable directories and simulated AWS endpoints. For S3 changes, exercise stale previews, conditional write failures, interrupted publication and cache refresh after a lost response. The standard suite runs locally with test credentials.

## Commits

Each commit message is a **single-line** Conventional Commit with a type and a scope:

```
type(scope): subject
```

- At most 100 characters, with an imperative, lowercase subject and no trailing period.
- Breaking changes are marked with `!`, for example `feat(cli)!: change the preview arguments`.
- The **only** content allowed after the header is a blank line followed by `Co-authored-by: Name <email>` trailers (any letter case). No body text; details belong in the pull request description.

commitlint enforces this: `@commitlint/config-conventional` plus the local rules `single-scope`, `subject-lowercase` (which lets Dependabot's fixed `chore(deps): Bump ...` through) and `only-coauthor-trailers` in `tools/commitlint/`. The fixtures in `tests/commitlint/` show accepted and rejected messages; CI checks them.

### Types

`feat`, `fix`, `perf`, `revert`, `docs`, `refactor`, `test`, `build`, `ci`, `style`, `chore`. The set is the same in every repository; see [repository-conventions.md](https://github.com/JWall-Engineering/repository-template/blob/v0.5.0/repository-conventions.md#types) for what each is for.

### Scopes

Every commit names exactly one of this repository's scopes. They are `SCOPES` in `commitlint.config.mjs`; this table mirrors it, in the same order, and `npm test` fails if they drift.

| Scope | Covers |
| --- | --- |
| `contract` | Contract pin, HCL decoding and validation |
| `cli` | Command-line interface and diagnostics |
| `preview` | Site planning, artifact inputs and preview examples |
| `workflows` | CI workflows and Dependabot configuration |
| `repo` | Repository documentation, contribution rules and tooling |
| `deps` | Dependency updates |
| `release` | Release Please configuration and release pull requests |

## Pull requests

- After the initial scaffold commit, **every change reaches `main` through a pull request**. Direct pushes are blocked.
- Merges are **squash or rebase only**. No merge commits; history is linear.
- The **title must be a valid commit header**, scope included, because a squash merge uses it as the commit message.
- Fill in every section of the [template](.github/pull_request_template.md): Summary, Why, Changes, Verification. Write "n/a" rather than deleting one.

CI runs these jobs on every pull request, and all of them are required on `main`:

| Job | Checks |
| --- | --- |
| `commitlint` | Every commit in the range `base..head`, so rebase-merged commits are all checked |
| `pr-title` | The title, through the same commitlint config as a commit |
| `commitlint-rules` | Unit tests for the local rules, the scopes table, the fixture messages, and the check that every action is pinned to a commit SHA |
| `core-tests` | Requires both Linux Go lanes to pass. Stable checks formatting, module tidiness and integrity, vet, the race detector and reachable vulnerabilities. Go 1.25 builds Core, runs the suite and exercises the public example. |

On macOS, run `make review test demo` to exercise the local build, test suite and example.

`pr-title` runs in its own workflow, `pr-title.yml`, the only one that runs when a pull request is edited, so an edit re-runs it alone. `ci.yml` runs the other checks, and never on `edited`.

## Issues

Open issues from the forms: **Bug**, **Feature** or **Task**. Blank issues are off.

## Releases and versioning

Releases are managed by [Release Please](https://github.com/googleapis/release-please).

- One version for the whole repository (`release-type: simple`), tagged `vX.Y.Z`, starting at `v0.1.0`. Release Please owns `CHANGELOG.md` and `version.txt`; nobody edits them by hand.
- On every push to `main`, the `release-please` workflow opens or updates a release pull request titled `chore(release): release X.Y.Z`, authored by the release bot so CI runs on it. Its credentials, `RELEASE_BOT_CLIENT_ID` and `RELEASE_BOT_PRIVATE_KEY` for the organization's release App `jaws-platform-release-bot`, are secrets of the repository's `release` environment, which deploys from `main` only.
- **Merging the Release Please pull request is the deliberate, human-reviewed act that releases a version.** Nobody creates tags by hand.

| Change | Commit type | Bump |
| --- | --- | --- |
| An incompatible change to a public field or behavior | `feat!` / `fix!` | major (minor while `0.x`) |
| A new contract capability | `feat` | minor |
| A correction | `fix` | patch |
| `docs`, `chore`, `ci`, `refactor`, `test`, `style`, `build` | | no release on their own |

## Repository settings

`scripts/apply-repo-settings.sh Jaws-Platform/core` applies the settings through the GitHub API:

- Squash and rebase merges only; squash commits use the pull request title and a blank body. Head branches are deleted after merge.
- The `bug`, `enhancement` and `task` labels the issue forms apply.
- A ruleset on `main` requires a pull request, squash or rebase merges, every CI job as a status check and linear history, and blocks force pushes and deletion, with no bypass actors.
