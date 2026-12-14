# Tasks

## 1. Pin check

- [ ] 1.1 Write `TestWorkflowActionsPinned` in `cmd/tail-watch/workflow_pins_test.go`: for every `uses:` in `.github/workflows/*.yml` that is not a `./` reference, require a 40-character hex SHA after `@` and a trailing `#` version comment on the same line, and report every offending `file:line`. Verify it fails on the current workflows and lists each tag-pinned line.

## 2. Pin the actions

- [ ] 2.1 List the remote actions with `grep -h 'uses:' .github/workflows/*.yml` (ten actions on 25 lines when this change was written; count again). Resolve each to the commit of its newest release tag that the current major tag points to, with `git ls-remote https://github.com/<owner>/<repo> 'refs/tags/<tag>^{}' 'refs/tags/<tag>'`, preferring the dereferenced line. Rewrite every remote `uses:` line in `.github/workflows/ci.yml` and `.github/workflows/release.yml` as `uses: <owner>/<repo>@<sha> # <tag>`. Verify `TestWorkflowActionsPinned` passes, `actionlint .github/workflows/*.yml` is clean, and three SHAs match their tags on github.com.

## 3. Dependabot

- [ ] 3.1 Add `.github/dependabot.yml` with a weekly `github-actions` entry for `/` that groups all updates into one pull request. Extend `TestWorkflowActionsPinned` in `cmd/tail-watch/workflow_pins_test.go` (or a sibling test in that file) to require the file and its `github-actions` ecosystem. Verify the test passes, and fails when the entry is removed.

## 4. Docs

- [ ] 4.1 Say in `docs/contributing/releases.md` and in the CI paragraph of `CLAUDE.md` that every remote action is pinned to a SHA, that `TestWorkflowActionsPinned` enforces it, and that Dependabot moves the pins in one weekly pull request. Verify `markdownlint-cli2` passes on both files.

## 5. Validation

- [ ] 5.1 Run `mise run build`, `mise exec -- go vet ./...` and `mise run test`. Verify all three succeed.
- [ ] 5.2 Run `mise run lint` and `mise run vulncheck`. Verify zero lint issues and no reachable vulnerabilities.
- [ ] 5.3 Run `actionlint .github/workflows/*.yml`, `markdownlint-cli2` on `docs/contributing/releases.md`, `CLAUDE.md` and `openspec/changes/pin-workflow-actions/`, and `mise exec -- openspec validate pin-workflow-actions --strict`. Verify all pass.
