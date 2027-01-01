# Agent reference

Task-specific details for `AGENTS.md`. Read the section needed for the work.
Root merge authority applies throughout these procedures.

## Commands

```bash
ci              # lint changed files + selective regen + remote Linux test
ci lint         # format only files changed vs origin/main
ci regen        # generators only, and only when inputs changed
ci ratchet      # commit titles, chart versions, source patterns, invariant markers, content scan
ci test         # affected tests through NativeLink, ATE or BuildBuddy
ci test -- //...  # explicit full-suite escape hatch
ci attest       # full pr-checks for the clean HEAD, recorded before the push

helm template <rel> projects/<svc>/chart/ -f projects/<svc>/deploy/values.yaml
```

`./bootstrap.sh` then `direnv allow` puts `ci`, `helm`, `crane`, `go`,
`python`, `pnpm`, `node` and the formatters on PATH.

- `CI_TEST_BACKEND=auto` uses NativeLink on Linux amd64 with `bazel` or `bb`
  when `CI_NATIVELINK_ENDPOINT` is set, `127.0.0.1:50051` is open, or `kubectl`
  and `${KUBECONFIG:-$HOME/.kube/factory-sessions.yaml}` are present (starting a
  temporary port forward to `pod/nativelink-session-forward-0`). Otherwise it
  uses BuildBuddy. Set `CI_TEST_BACKEND=bb` to force BuildBuddy.
- `CI_TEST_BACKEND=ate ci test` uses a warm remote session. For explicit
  targets, append `-- //pkg:target`. Install the client with
  `go install github.com/jomcgi-org/ate-ci-runner/cmd/ate-ci-runner@v0.8.0`
  or set `ATE_CI_RUNNER_BIN`. By default, `ci` uses the session kubeconfig
  above to forward a local port to
  `ate-system/bazel-scaleset-ate-ci-runner-remote-0`.
  Set `CI_ATE_REMOTE_SERVER` or `ATE_REMOTE_SERVER` to connect directly.
  If the server requires authentication, `ci` passes `CI_ATE_REMOTE_TOKEN`
  or `ATE_REMOTE_TOKEN` as `--token`, visible in local process arguments.
  Set `CI_ATE_REMOTE_SESSION` to name the session or `CI_ATE_REMOTE_REFRESH=1`
  to replace its sandbox with a fork of the latest snapshot.
- `ci attest` asks `factory-ci-attester` to run the full `pr-checks` profile for
  the commit at HEAD (RFC 5), and prints the attestation ID. The worktree must be
  clean. The `pr-checks` job of the PR then finds the record and skips the checks,
  and the v2 review can start without them. Push the same commit: an amend or a
  rebase needs a new run. The attester refuses a commit that changes a file in
  `bazel/tools/ci/ci_profile_files.txt`. It runs one commit at a time, and `busy`
  means try again later. Only the node session can open its port forward to
  `factory/factory-ci-attester-0`.
- Use `ci`, not bare `bazel` or `bazelisk`: a Mac has no matching remote
  executors. `bb remote` is allowed, but a direct call gets neither the runner
  image of PR CI nor the generated BUILD files: for tests, use
  `ci test -- //pkg:target`. Targeted `pytest` on pure-Python files you edited
  is fine as an advisory check.
- **Never pipe `ci` or `bb remote` output into a filter or discard it.** Run
  unpiped or `| tee` to a file. `ci test` has exited 0 without running
  anything (#4118): judge a run by its `Executed N out of M tests` line.
- **BUILD generation uses the repository's pinned Gazelle.** Factory source
  guests use the packaged Linux `//:gazelle_binary` during complete pre-push
  validation. Ordinary local `ci regen` still leaves BUILD generation to CI.
  Never substitute PATH Gazelle. Fetch and rebase after any CI writeback.
- **Generated sources needed by ordinary tooling belong in a clean checkout.**
  Keep pinned Bazel generation authoritative, seed only the required outputs
  as tracked files, and verify their bytes against regenerated outputs in
  Linux CI. Reuse the trusted branch autoformat writeback with `git add -u`,
  after parallel formatters finish; never nest Bazel in `run-generators.sh`.
  Keep main and merge-queue no-write guards. Do not check in other build
  artifacts ([pattern](../../bazel/ARCHITECTURE.md#generated-sources-in-clean-checkouts), #7066).
- Image push happens only in CI on merge to main.

## Delivery mechanics

These commands are for the role that owns implementation or landing.
Factory workers use the assigned branch and return their role's artifact;
they do not launch their own planner, review or landing sequence.

- For standalone edits, use a dedicated branch and worktree, or a new branch
  through connected GitHub tools. Keep the assigned branch for factory work.
  Never edit or switch branches in the repo root (`~/repos/homelab`). Keep it
  clean on `main`. A dirty root or a work branch there makes a T3 `git checkout`
  fail.
- Run `ci` before pushing when available, otherwise use PR CI. Read failed
  logs before retrying. Never push to a merged branch.
- Keep a PR in draft while you push. The reviewer skips drafts, and each
  ready head costs one review. Mark it ready when `pr-checks` passes on the
  head, you have read your own diff, and about 60 seconds have passed since
  your last push. When you start to iterate again (a finding, a CI failure,
  a change of plan), convert the PR to draft first and mark it ready when the
  new head is stable. A factory worker does not change PR state: the worker
  `author-apply` opens its PR.
- Check your own diff before you mark a PR ready, or finish a factory turn.
  Reviewers most often raise these five. Answer them with evidence in the
  change, never with an argument aimed at the reviewer.
  1. Each claim of approval, decision, authority or measurement links to
     something a reviewer can open, or says what is not verified.
  2. On a fresh install and on a revert, what must exist before the change
     is used, and what the revert leaves behind.
  3. Any check, test, permission or guard the diff removes or loosens, and
     why that is safe.
  4. A test that fails without the change.
  5. One read of the diff, hunk by hunk, as the reviewer would.

  A factory worker also states, for each line of the issue's "Done when"
  list, whether the diff meets it and which file or command shows it. That
  goes in the final message, which is private. The PR body keeps only
  evidence that is safe to publish.
- The landing owner checks required CI and independent approval against the
  current PR head. On main, that is `pr-checks` and the reviewer App's
  `factory review` check. A failing `factory review` lists its findings, or
  names the check or approval that it waits for. Fix each finding and push. On
  a PR authored by `jomcgi`, a human-gate finding clears through the verified
  authorship waiver in `REVIEW.md` "Joe decides"
  ([decision](https://github.com/jomcgi-org/homelab/issues/8049)). Review
  guidance: `docs/agents/review.md`.
- A session PR that completes a HOME issue puts `Closes HOME-N` on its own line
  in the PR body, beside the `Refs` line. The pass `session-merge-closes` runs
  every 10 minutes and moves the issue to Done after the merge. It reads the
  title and the body of the PR, and not the commit messages. When a step
  remains, put `Activation: <step>` in the body too. The pass then files the
  subtask "Activate HOME-N after PR #M", and a person moves the issue to Done
  after the step. `Refs HOME-N` alone closes nothing, so use it on every PR
  before the last one. The pass skips an issue with the label `human` or
  `needs-human`. It does not skip an issue of another person yet
  ([HOME-2523](https://factory-plan.jomcgi.dev/factory/issue/HOME-2523)).
- `gh pr merge <n> --auto` enters the merge queue; pass no strategy flag.
  Rebase only for conflicts or CI's branch writeback, not because main moved.
- Queue entries can have `autoMergeRequest: null`; inspect
  `mergeQueueEntry{state}`. Read an ejection's failure before re-enqueueing.
- No program reverts a failed rollout. The landing owner opens a PR
  `revert(<scope>): ...` with `Reverts #N`. Ordinary checks, review and queue
  order apply. After the merge, reopen the issue and record the outcome there.
- For deployable changes, wait for chart writeback, then verify Argo CD
  Synced/Healthy at the expected revision, the new pod image and a
  responding service.
  Docs need no rollout.

## Gotchas

- **Never hand-pin `@sha256:` digests for this repo's images in values
  files.** Build-time pinning replaces tags; hand pins go stale into
  `ImagePullBackOff`. Gated. Third-party digest pins are fine.
- **Never hardcode a `.svc.cluster.local` URL.** Helm prepends the release
  name, so a rename silently breaks it. Read it from an env var set in
  `values.yaml` (`envOr("URL", "")`, no default). Gated.
- **Keep bulk data out of `chart/migrations/*.sql`.** The migrations ConfigMap
  has a 256 KiB client-side annotation cap; load seeds out of band.
- **Grep the tests before changing a number.** TTLs, timeouts, `max_tokens`
  and retry counts are asserted; update the assertions in the same change.
- **Images are apko plus `rules_apko`, never Dockerfiles**, amd64 only (all
  callers pass `arm64 = False`; the macro default is `True`),
  non-root uid 65532 with `runAsNonRoot: true`. Re-adding arm64 needs
  `arm64 = True` and per-arch `tars`: `arm64 = False` with `multiarch_tars`
  fails only at push.
- **Python deps are `@pip//package` via `aspect_rules_py`.** `requirement()`
  does not exist here. JS is pnpm plus `rules_js`.
- **Cluster reads** use `kubectl` with
  `KUBECONFIG=~/.kube/factory-sessions.yaml` on node-1. The Argo CD UI is
  `factory-argocd.jomcgi.dev`, behind Authentik. Kargo has no UI.
- **New service:** a chart and `deploy/` under `projects/<svc>/` (copy
  `projects/hikes/deploy/` for the factory pattern), plus an entry for that
  `deploy/` directory in `projects/home-cluster/platform/kustomization.yaml`.
  `ci regen` does not create the Application.

## Tracker

itsaplan project HOME, at `https://factory-plan.jomcgi.dev/factory/HOME`
behind Authentik, holds outstanding work. An issue's link is
`https://factory-plan.jomcgi.dev/factory/issue/HOME-N`, and a comment's adds
`#comment-<id>`. Columns are 1 Backlog, 2 Todo, 3 In Progress, 36 Reviewing,
4 Done and 5 Canceled; priorities are `urgent`, `high`, `medium` and `low`.

A session on Joe's account uses the API as `joe-sessions` ("Joe (sessions)"),
signing in with `joe-sessions@jomcgi.dev`. itsaplan 1.13.0 allows no hyphen in
a human username, so its mention handle is `@joesessions`. It is a regular
member of HOME; it has no admin role in the factory workspace and is not an
agent. Record Joe's decisions as `joe` or this sessions account and link the
record from the HOME issue. `factoryadmin` is reserved for bootstrap and
break-glass recovery; its comments are never evidence of Joe's decisions.
Factory agents have no itsaplan access. `author-apply` writes the title and the
description of the issue into the coder's prompt.

### Ticket shape

Follow [docs/writing.md](../writing.md) and
[Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-126#comment-841).

- **Title:** state the outcome as an instruction in 70 characters or fewer.
- **Description:** use 200 words or fewer, in this order:
  1. The `Refs` line: "Put `Refs HOME-N` in the commit message."
  2. **Problem:** three sentences or fewer.
  3. **Goal:** one sentence.
  4. **Decisions:** state each decision the coder needs and link its record.
  5. **Out of scope:** name the excluded work.
- **Flows and state machines:** use a small diagram in a code block.
- **Done when:** create one checklist with this exact title. Each item states
  one check a reviewer can verify. Do not add an approval, the human gate or
  the merge as an item. A goal check cannot see an approval in the diff, and
  the human gate covers it
  ([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-759#comment-10159)).
  If the description has a Done-when heading, use one plain list. A fenced
  code block, HTML or a thematic rule in the description makes it unreadable
  ([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-436#comment-10910)).
  V2 checks those lines and then the native checklist on each pushed head
  ([HOME-2511](https://factory-plan.jomcgi.dev/factory/issue/HOME-2511)).
  Only the goal turn's review prompt gets issue text. An unreadable list or
  unmet line fails `factory review` under the [severity rules](../../REVIEW.md#severity).
  An issue edit alone does not start a check. Comment on the PR or edit its
  description after the issue changes.
- **Long design or reference text:** put the full record in an itsaplan document. Summarize required design details in the description and link the document.
- **Logs and screenshots:** add attachments. State the relevant errors, reproduction steps and visible results in **Problem**.
- **Joe's decisions:** record each in a comment by `joe` or `joesessions`. State the decision under **Decisions** and link the comment.

A coder sees only the title and the description of its issue. Documents,
comments ([HOME-2530](https://factory-plan.jomcgi.dev/factory/issue/HOME-2530))
and attachments do not reach it. Before delegation, put all required context in
the description and use **Done when** for the checks. Links preserve the source
records for human readers. If the required context exceeds the ticket limits,
split the work into smaller sub-tasks before delegation.

### Initiatives and subtasks

Use an initiative for a measurable outcome that needs several HOME issues.
Add each related issue to the initiative in itsaplan. Use native subtasks for
steps with a separate owner, start time, or acceptance decision. Scope each
implementation subtask to one PR. Keep steps that one agent finishes in one run
in its `Done when` checklist. itsaplan supports one level of subtasks within a
project.

```mermaid
flowchart TD
  I["Initiative · CI/CD improvements"] -->|contains| P["Issue · Move linting out of Bazel"]
  P -->|subtask| A["Capture baseline and ship the change"]
  P -->|subtask| B["Assess CI performance after 24 hours"]
  A -->|blocks| B
```

Use `blocked_by` for prerequisites, so that the factory keeps the run order.
When the subtasks carry all the work, leave the parent undelegated. Move the
parent to Done when the subtasks finish and the acceptance evidence is recorded.

For the linting example, record the rollout timestamp after the new CI path
runs and the required lint checks pass. Compare PR check duration and lint
coverage with the baseline. Record the verdict on the assessment subtask.
Explain the 24-hour window on the issue because the
[evolution contract](evolution.md#improvements-earn-their-place) defaults to
72 hours.

### API access

Use the [local node-1 session kubeconfig](../../projects/home-cluster/README.md#kubectl-from-node-1).
Confirm `kubectl auth whoami` reports
`system:serviceaccount:kube-system:factory-node1-sessions` before accessing the
tracker. During a rollback, use the dedicated OIDC sessions account only
after the rollback identity and permission checks pass.

- Port-forward the API: `KUBECONFIG=~/.kube/factory-sessions.yaml kubectl -n factory
  port-forward pod/factory-itsaplan-session-forward-0 13000:3000`.
- Sign in with `POST /api/auth/sign-in/email`, using fields `email` and
  `password` from Secret `factory/factory-itsaplan-joe-sessions`, read with
  `KUBECONFIG=~/.kube/factory-sessions.yaml`. Keep the values and session cookie out of
  command output and logs. Send header
  `Origin: https://factory-plan.jomcgi.dev`, keep the session cookie, and
  call `POST /api/auth/sign-out` when done. Sign-in is rate-limited (429), so
  use one sign-in per batch of calls.
- Check `GET /me` returns a `user` with `name: "Joe (sessions)"`, `username: "joesessions"`,
  `role: "user"` and `isAgent: false` before writing. Do not fall back to
  `factoryadmin` if this sign-in fails.
- Read the board with `GET /projects/HOME/issues/board`; user IDs are under
  `assignees` in `GET /projects/HOME`.
- Write with `POST /projects/HOME/issues` (`title`, `description`,
  `columnId`, `priority`, `assigneeUserId`, `delegateUserId`, `initiativeId`,
  `parentId`),
  `PATCH /issues/<id>`, `POST /issues/<id>/comments` (`body`) and
  `POST /issues/<id>/links` (`targetIssueId`, `kind`: `blocks`,
  `blocked_by`, `relates`, `duplicates`).

To start a run, set `delegateUserId` to the coding agent (`task-agent`) on a
Todo issue. The pass `itsaplan-reconcile` runs every 10 minutes and starts one
issue, highest priority first, while fewer than two runs are open and the Codex
use is below 80%. It passes over an issue with a human assignee, an open
blocker or one of the labels `human`, `needs-human`, `hold`, `security` and
`deferred`. A canceled blocker holds the issue too, and nothing comments on it:
complete the blocker or change the link. Complete the ticket before delegation.
Never predict a new issue's key: other sessions create issues concurrently, so
read it from the response.

A merge moves the issue to Done and clears its delegate. Each other end leaves
the issue in Todo with its delegate:

| End of the run | What it writes |
| --- | --- |
| Before the PR, a turn that runs out of time, makes no commit or has a failed manifest | A comment with the result |
| A handover to a person ([causes](../../projects/factory/v2-architecture.md#workitemworkflow)) | A new issue in Backlog, without an assignee |
| A closed PR, or a run that failed | Nothing |

The factory starts the issue again after 168 hours, or at the next pass when
the run itself failed
([HOME-2522](https://factory-plan.jomcgi.dev/factory/issue/HOME-2522)). To
continue earlier, file a new issue.

To schedule factory work for later, put the issue in Backlog, set its start
date, add the project label `deferred`, and leave its delegate empty. Nothing
starts it on that date now
([HOME-2518](https://factory-plan.jomcgi.dev/factory/issue/HOME-2518)). On the
date, remove the label, move the issue to Todo and delegate it.

For a full observation window, calculate its end from the verified rollout, and
delegate the issue after that time.

### Private text

The storyboard publishes the titles and descriptions of issues, and not their
comments. Keep private text out of both, and out of PR text, commits and the
tasks of factory agents. A security finding belongs in its INTSEC issue. Web
sign-in to itsaplan admits only `factory-operators` and authentik admins, with
a second factor.

## Human handoff

A HOME issue in Todo or In Progress that is assigned to Joe with no delegate
is Joe's: no run starts on it, and the "Needs Joe" view
(`/factory/HOME/view/1`) lists it.

Give an escalation two to four numbered choices in its description. Put the
recommended choice first and end it with `(Recommended)`. Use one line per item.

```markdown
## Choices

1. Ship the smaller change (Recommended)
2. Wait for the full migration
```

To take delegated work from the factory:

1. Assign the issue to its new owner and remove its delegate. No new run starts.
2. Close the PR of the run: `gh pr list --head factory/home-N --state all`
   finds it. The branch name has the issue key in lower case. A closed PR
   cannot merge, and it ends the run.
3. If the run has no PR yet, look again, and close the PR when it opens. A run
   can also end without a PR, or wait without end for an archived blocker
   ([HOME-2530](https://factory-plan.jomcgi.dev/factory/issue/HOME-2530)).

The T3 commands `/steer` and `/decide` do not reach a run
([HOME-2519](https://factory-plan.jomcgi.dev/factory/issue/HOME-2519)). To hand
the work back, file a new HOME issue that links the old one, name what remains,
and delegate it. The old issue cannot start a second run for 168 hours, unless
its last run failed.

On a PR, `human` means a person owns it and `needs-human` asks for a decision.
Each one makes `factory review` fail until a person clears it, and so does
`hold`. Agents must not add or remove them without an explicit handoff
instruction.

The hub factory retired (HOME-262). Its GitHub issue label rules (`human`,
`needs-human`, `agent-ready`) stay at tag
[`hub-final`](https://github.com/jomcgi-org/homelab/blob/hub-final/projects/monolith/factory/orchestration/FACTORY.md).

## Knowledge and production evidence

Use the Hindsight `memory` recall, when your session has it, for recurring
failures; confirm results against current code and live state. A factory turn
has no recall now
([HOME-1717](https://factory-plan.jomcgi.dev/factory/issue/HOME-1717)). Report
durable findings with evidence and dispute facts shown wrong. Unavailable MCP
tools are not a blocker; briefs for other agents must include the evidence they
need.

Follow `docs/runbooks/argocd-outofsync.md` for rollout failures.

## Where to look next

Files under `docs/agents/` are procedures for specific jobs. Open one only
when its row applies.

| When | Read |
|------|------|
| Working under `projects/jomcgi-site/web/`, `projects/factory-landing/web/` or `projects/grimoire/web/friends/` | that directory's `AGENTS.md` |
| Factory: components, stores, credentials, delivery | [factory architecture](../../projects/factory/ARCHITECTURE.md); `projects/factory/REVIEW.md` for its review rules |
| Factory: workflows, turns, scheduled passes, known gaps | [factory v2](../../projects/factory/v2-architecture.md) |
| Factory home cluster request path, authentication and storage | [Platform §1, Cluster](../../projects/home-cluster/platform/ARCHITECTURE.md#1-cluster) · [Factory cluster architecture](../../projects/home-cluster/ARCHITECTURE.md) |
| Factory home cluster bootstrap and recovery | [Operator steps](../../projects/home-cluster/README.md) |
| The earlier hub factory (retired) | [FACTORY.md](https://github.com/jomcgi-org/homelab/blob/hub-final/projects/monolith/factory/orchestration/FACTORY.md) at tag `hub-final` |
| A red CI run you need to diagnose | `docs/agents/ci-triage.md` |
| Opening, readying or enqueuing a PR without GraphQL (cloud session) | `docs/agents/cloud-sessions.md` |
| Running Go or pytest checks in a cloud session without `ci` | `docs/agents/local-tests.md` |
| Proposing or judging a factory improvement | `docs/agents/evolution.md` |
| Reviewing a finished PR diff | `docs/agents/review.md` |
| Shipping a feature | `docs/agents/ship.md` |
| Writing a PR title and description | `docs/agents/pull-requests.md` |
| Refreshing a system's STPA model | `docs/agents/stpa.md` |
| Cutting BuildBuddy cache traffic | `docs/agents/buildbuddy-usage.md` |
| Security-sensitive change | `docs/security.md`; `docs/THREAT-MODEL.md` for assets, attacker positions and trust boundaries |
| Security incident containment or kill switches | `docs/runbooks/security-containment.md` |
| ArgoCD OutOfSync, stuck rollout, "is my change live?" | `docs/runbooks/argocd-outofsync.md` |
| Adding a service | "New service" in Gotchas above, `projects/home-cluster/platform/ARCHITECTURE.md` section 4, `projects/home-cluster/platform/kustomization.yaml` (the live workload list) |
| Observability or alerting | `docs/observability.md` |
| Frontend or design: tokens, palette, motion, a11y, data states, charts | `docs/visuals.md`: the house language, and under "Carry forward" the token file and the phase of each surface. The token source is `projects/shared/design-system/`. Then the owning guide of the surface, from the "Scope" table |
| Audience, brand personality and the archived hub design of `jomcgi.dev` | `.impeccable.md` |
| Any writing: docs, PRs, commits, comments, tickets, chat, site copy | `docs/writing.md` |
| How a domain works today | `projects/<domain>/ARCHITECTURE.md`; each `**Why.**` paragraph carries the rationale |
| Creating or restructuring a README, `ARCHITECTURE.md` or other document | `docs/writing.md` "Document types"; templates in `docs/templates/` |
| Build, CI, tooling, hooks, Semgrep | `bazel/ARCHITECTURE.md` |
| Recording a decision | Joe's decision from an account that is his alone ("Tracker" above), linked from its HOME issue; then a `**Why.**` paragraph in the domain's ARCHITECTURE.md linking it and a Direction row with its HOME issue; no ADRs (#4667) |
| Filing, delegating or updating work | "Tracker" above |

**Runbooks** (`docs/runbooks/`) are explicit-only: open one when Joe names it,
a row above points at it, or a task asks for it. Index:
`docs/runbooks/README.md`.

**Claude Code hooks** (`.claude/settings.json`) duplicate CI and git gates to
fail fast; a rule every author must follow lives in CI or a git hook.

## State machines

Register each state machine in [the
registry](../../projects/state-machines.json) with its implementation paths,
specification and simulation; CI validates it. The daily TLA check stopped with
factory v1
([HOME-2508](https://factory-plan.jomcgi.dev/factory/issue/HOME-2508)). Link a
HOME modeling ticket for any missing artifact. When a PR changes a covered path
without changing its specification, the reviewer asks whether the model needs
updating and treats the question as advisory.
