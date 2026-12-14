# Proposal

## Why

Every `uses:` in `.github/workflows/ci.yml` and `release.yml` names a remote action by a
mutable major tag (`actions/checkout@v7`, `docker/login-action@v4`, and so on). Whoever
controls a tag can move it, and the next run executes the new code with the job's
`GITHUB_TOKEN`. The `publish` job hands that token to the `docker/*` actions with
`packages: write`. An automated security review flagged it.

This work was task group 1 of `enable-release-please`, a change about turning release
automation back on. Release-please does not work for this repository and releases are cut
by hand, so that change is dropped. Pinning the actions is worth doing on its own.

## What Changes

- Pin every remote `uses:` in `.github/workflows/` to a full 40-character commit SHA, with
  the release tag it resolves to in a trailing comment. A `uses:` that names a workflow in
  this repository (`./...`) is exempt.
- Add `TestWorkflowActionsPinned` in `cmd/tail-watch/`, which fails on a remote `uses:`
  that is not pinned, in the style of `TestDockerfilesAgree` and `TestSidecarCopiesAgree`.
- Add `.github/dependabot.yml` with a weekly, grouped `github-actions` entry so the pins
  are updated by one pull request a week.
- Remove the `enable-release-please` change, and the sentence in
  `docs/contributing/releases.md` that points to it.

No Go code outside tests changes, and no config key, flag, metric, event field or log
message changes, so `docs/reference/` is untouched. This delivers no ROADMAP.md item.

Non-goals:

- Turning release-please on, the `RELEASE_PLEASE_ENABLED` switch, the `extra-files`
  updater types and the repository settings from `enable-release-please`. Releases stay
  manual, as `docs/contributing/releases.md` describes. The gated `release-please` job
  stays in `release.yml` and is pinned like the rest.
- Pinning the tool versions the actions install (golangci-lint, goreleaser, govulncheck).
  CI already pins those by hand next to `mise.toml`.

## Capabilities

### New Capabilities

- `workflow-actions`: how the GitHub Actions workflows reference third-party actions,
  how the references are checked, and how they are kept current.

### Modified Capabilities

None.

## Impact

- Workflows: `.github/workflows/ci.yml` and `.github/workflows/release.yml`, every remote
  `uses:` line. Behavior of each job is unchanged.
- Repository config: new `.github/dependabot.yml`.
- Tests: new `cmd/tail-watch/workflow_pins_test.go`. It reads files only and needs no
  network.
- Docs: `docs/contributing/releases.md` and `CLAUDE.md` say the actions are pinned and
  Dependabot moves them.
- OpenSpec: `openspec/changes/enable-release-please/` is deleted.
- Dependencies: no new Go modules.
