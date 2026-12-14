# Spec Delta

## Purpose

Defines how the GitHub Actions workflows reference third-party actions, so that no
mutable tag decides which code runs with the repository's tokens.

## ADDED Requirements

### Requirement: Actions are pinned to commit SHAs

Every `uses:` in `.github/workflows/` that names a remote action SHALL pin it to a full
40-character commit SHA, with the release tag it resolves to in a trailing comment on the
same line. A `uses:` that names a workflow in this repository (`./...`) is exempt. A test in
`cmd/tail-watch/` SHALL fail when a remote `uses:` is not pinned, naming the file and line.

#### Scenario: A workflow names an action by tag

- **WHEN** a workflow step has `uses: docker/login-action@v4`
- **THEN** the check for pinned actions fails and names the file and the line

#### Scenario: A pinned action

- **WHEN** a workflow step has `uses: docker/login-action@<40-character SHA> # v4.0.0`
- **THEN** the step is accepted

#### Scenario: A pin without its version comment

- **WHEN** a workflow step has `uses: docker/login-action@<40-character SHA>` and no
  trailing comment
- **THEN** the check for pinned actions fails

#### Scenario: A local workflow

- **WHEN** a workflow step has `uses: ./.github/workflows/ci.yml`
- **THEN** the step is accepted

### Requirement: Pins are kept current by Dependabot

The repository SHALL configure Dependabot for the `github-actions` ecosystem in
`.github/dependabot.yml`, checking weekly and grouping all action updates into one pull
request. The test for pinned actions SHALL fail when that file or its `github-actions`
entry is missing.

#### Scenario: A new action version

- **WHEN** a pinned action publishes a new release
- **THEN** Dependabot opens one pull request that changes the SHA and its version comment

#### Scenario: Dependabot config removed

- **WHEN** `.github/dependabot.yml` is deleted or loses its `github-actions` entry
- **THEN** the test for pinned actions fails
