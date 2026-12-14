# Design

## Context

`ci.yml` and `release.yml` reference ten remote actions on 25 `uses:` lines, each by a
major tag, plus one local `./.github/workflows/ci.yml` call. The `publish` job in
`release.yml` gives `GITHUB_TOKEN` with `packages: write` to the `docker/*` actions, and the
gated `release-please` job holds `contents` and `pull-requests: write`. There is no
`.github/dependabot.yml`. `TestDockerfilesAgree` and `TestSidecarCopiesAgree` already guard
other repository files from a Go test in `cmd/tail-watch/`.

## Goals / Non-Goals

**Goals:**

- No remote action runs from a mutable reference.
- A pin that is dropped or added without a version comment fails `mise run test`.
- Keeping the pins current is a weekly pull request, not a manual chore.

**Non-Goals:**

- Turning release-please on (see the proposal).
- Verifying the pinned commits' contents beyond the tag they resolve to.

## Decisions

**Pin all remote actions, not only the ones that receive a write token.** The review named
the `docker/*` actions, but a moved tag runs new code in any job, and GitHub-owned actions
are no different in that respect. One rule is simpler to check than a list of exceptions.
Alternative: pin only the actions with a write token. Rejected: the list drifts, and
Dependabot makes pinning cheap. The local `./.github/workflows/ci.yml` call is exempt
because it is this repository's own code at the same commit.

**Check the pins with a test, not a convention.** `TestWorkflowActionsPinned` reads
`.github/workflows/*.yml` line by line and fails on a remote `uses:` whose reference is not
40 hex characters or has no trailing `#` comment, listing every offending `file:line`.
Alternative: a CI lint step with an extra tool. Rejected: it adds a dependency for a rule a
short test enforces with the tooling already pinned. A line-based scan is enough because
every `uses:` in these files is a single `key: value` line.

**Comment with the full release tag.** The trailing comment is the most specific release
tag that points at the pinned commit (for example `v7.0.1`, not `v7`), because Dependabot
rewrites a comment that matches a version it knows. Annotated tags are dereferenced
(`refs/tags/<tag>^{}`) so the SHA is the commit, not the tag object.

**Use Dependabot.** CONTEXT.md asks for a written reason when a non-Tailscale service is
chosen. There is no Tailscale equivalent for updating GitHub Actions references; Dependabot
is built into GitHub, needs no token or app install, and runs only as pull requests that a
maintainer reviews. Updates are grouped into one weekly pull request to keep the noise low.

## Risks / Trade-offs

- [Dependabot pull requests] → One grouped pull request a week. A maintainer reviews it
  like any change; `release-check` and the test job run on it.
- [A pinned action stops receiving fixes] → That is what Dependabot is for. If its pull
  requests are ignored, the pins fall behind, where a major tag would have moved forward
  on its own. The trade is review before new action code runs.
- [Manual pin mistakes] → The test checks shape only. The apply task spot-checks three SHAs
  against their tags on github.com.
- [No CONTEXT.md boundary is crossed] → Nothing touches tailscaled, secrets handling or
  discovery, and no existing spec is contradicted.
