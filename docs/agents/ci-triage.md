# CI triage

CI is **BuildBuddy Workflows** (`buildbuddy.yaml`), not GitHub Actions, and every
build runs remotely on RBE. The `pr-checks` action runs on pull request events
targeting any branch and on pushes to `main` or `gh-readonly-queue/*` (merge-queue
candidates). A push to a feature branch with no open PR therefore has no
`pr-checks` invocation to look up.

The action runs in stages:

- **Format**: standalone formatters plus gazelle, auto-committing fixes to PR
  branches as `ci-format-bot`.
- **Test**: affected targets on PR branches, the full `//...` on merge-queue
  candidates.
- **Publish** (main only): image pushes, chart publish, and the
  `chart-version-bot` write-back.

## Quote before hypothesizing

When CI is red, the first action is to fetch the actual log. With the
BuildBuddy MCP tools:

1. `get_invocation` with the `commitSha` selector, which skips the
   invocation-ID lookup.
2. `get_target` to find the failing targets.
3. `get_log` for the trace.

With factory-observe, pass the lowercase invocation UUID from the failed
check’s BuildBuddy URL to `ci_log` as `invocation`. By default it returns
error matches and the next three lines. Use `grep` for a case-insensitive
substring or `all: true` for unfiltered lines. If `truncated` is true,
the read missed the end of the log or of a line over 64 KiB.

Without factory-observe or BuildBuddy MCP, the workflow log for a `pr-checks` run
is readable without auth. Take the invocation ID from the
status `target_url` (`GET /repos/{owner}/{repo}/commits/{sha}/status`), then:

```bash
curl -sS -X POST -H "Content-Type: application/json" \
  https://jomcgi.buildbuddy.io/rpc/BuildBuddyService/GetEventLogChunk \
  -d '{"invocationId":"<id>","chunkId":"","minLines":500}' | jq -r .buffer | base64 -d
```

An empty `chunkId` returns the tail; walk back with `previousChunkId` (chunks
are `0000`, `0001`, ...) until the failure is on screen.

**Quote the real assertion error or exception verbatim before proposing a
cause.** Do not raise infrastructure (BuildBuddy outages, flaky runners, RBE
hiccups) until a real test failure has been ruled out.

A green exit proves nothing on its own: judge a run by its `Executed N out of
M tests` line (`docs/agents/reference.md`, Commands).

## Retrigger discipline

Never retrigger a red run before reading the failing log and naming the
failure. A red `pr-checks` run whose bazel summary looks green is usually a
build action failing inside the build. A known flake that recurs is
still new evidence, not the same flake.

Fix a flaky test at its cause. Do not skip it, or make it pass with a sleep, a
retry or reruns. If the cause stays unknown, replace it with a deterministic
test of the same behaviour, and name the replacement in the commit message.
If no replacement exists, keep the test and put the evidence on a HOME issue.
CI runs a failed test a second time (`--flaky_test_attempts=2` in
`bazel/tools/preset.bazelrc`), and BuildBuddy marks a pass on that attempt
`FLAKY`. A `FLAKY` test needs the same fix.

## Reproduce locally

`ci test` runs the affected subset on one hosted Linux runner with the runner
image and test flags of PR CI. Use the explicit target escape hatch to reproduce
the full merge-queue test:

```bash
ci test -- //...
```

Both runs use the hosted Linux runner and PR test flags, so their test actions
share the remote cache.

## Failures with a known shape

- **A test asserting on a number you changed.** Bumping a TTL, timeout,
  `max_tokens`, or retry count breaks assertions that hardcode the old value.
  Grep the test tree for the old value and fix the assertions in the same commit,
  or the failure looks like flakiness and takes a second push.
- **The main-only publish stage of `pr-checks` failing after a merge.** PRs do
  not carry chart versions, so this is never a missed bump. Read the failing
  stage.
  - **write-back (`write-back-versions.sh`)**: the charts published but main
    does not reference them yet, so nothing deploys until it is resolved.
    Re-running the action is safe and idempotent.
  - **"is published with other content"**: the number of this commit is in use.
    Do not re-run. The next merge gets a higher number and releases the chart.
  - anything else: a normal build failure.
- **Merged but never deployed, everything green.** Check whether the publish of
  the merge is complete: `git fetch origin refs/published/charts`, then
  `git merge-base --is-ancestor <merge> FETCH_HEAD`. Then check whether the chart
  version actually moved: `git log --author=chart-version-bot -3 origin/main`.
  A merge that changes the content of a chart must produce a write-back. If it
  did not, read the publish log. "already has this content" means that the
  package and the deploy files match the version on main. The `Chart-Content`
  line of a write-back commit holds that digest (`bazel/helm/release-digest.py`).
- **Generated files drifting.** `ci regen` runs the committed generators
  (push-all image list, guest environment docs, posts manifest). If CI auto-commits a regen you did not run, that is the format
  bot, not a failure.

## Build graph questions without a local Bazel

There is no local Bazel server, so ad-hoc `bazel query` (deps, rdeps, target
patterns) does not run on a Mac. For a one-off question, read a recent
BuildBuddy invocation with `mcp__buildbuddy__get_invocation` to see which
targets built. For a programmatic traversal, add a temporary CI step that runs
`bazel query` and prints the result, push the branch, and read the output
through the MCP.

The targets CI builds and publishes (none of them run locally):

| Target | Description |
| ------ | ----------- |
| `//projects/<service>/...:image` | A container image (`go_image`, `py3_image` or `apko_image`) |
| `//projects/<service>/...:image.push` | Push that image to GHCR, main only |
| `//bazel/images:push_all` | Every image and chart push; PR CI builds it and runs nothing |
| `//bazel/tools/format:format` | Formatters, generators and gazelle |

apko configs, locks and the `apko_image` macro are covered by
`docs/runbooks/apko.md`.
