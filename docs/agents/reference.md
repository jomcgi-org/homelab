# Agent reference

Task-specific details for `AGENTS.md`. Read the section needed for the work.
Root merge authority applies throughout these procedures.

## Commands

```bash
ci              # lint changed files + selective regen + remote Linux test
ci lint         # format only files changed vs origin/main
ci regen        # generators only, and only when inputs changed
ci ratchet      # check branch commit titles, chart versions and source patterns
ci test         # affected tests on one hosted Linux runner
ci test -- //...  # explicit full-suite escape hatch

helm template <rel> projects/<svc>/chart/ -f projects/<svc>/deploy/values.yaml
```

The software-factory Application loads `values-homelab.yaml` from its pinned chart.
For factory values changes, `//projects/factory/deploy:deploy_values` supplies
the bundled chart values to Bazel consumers. To verify a deployment or rollback
pin, compare renders of the published archive as described in the
[factory architecture](../../projects/factory/ARCHITECTURE.md).

`./bootstrap.sh` then `direnv allow` puts `ci`, `helm`, `crane`, `go`,
`python`, `pnpm`, `node` and the formatters on PATH.

- Use `ci`, not bare `bazel` or `bazelisk`: a Mac has no matching remote
  executors. `bb remote` is allowed. Targeted `pytest` on pure-Python files
  you edited is fine as an advisory check.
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
  new head is stable. A factory worker does not change PR state: the
  connector opens its PR.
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
  `factory review` check. A failing `factory review` lists its findings, so
  fix and push. On a PR authored by `jomcgi`, a human-gate finding clears
  through the verified authorship waiver in `REVIEW.md` "Joe decides"
  ([decision](https://github.com/jomcgi-org/homelab/issues/8049)). Review guidance:
  `docs/agents/review.md`.
- A session PR that completes a HOME issue puts `Closes HOME-N` on its own
  line in the PR body or a commit message, beside the `Refs` line. After the
  merge the connector moves the issue to Done, with no person. Put
  `Activation: <step>` there too when a step remains: the connector then
  files a blocking "Activate HOME-N" follow-up and moves the issue after the
  follow-up completes. `Refs HOME-N` alone closes nothing, so use it on every
  PR before the last one. The connector skips an issue that a person owns
  ([session merges](../../projects/factory/connector/specs/session_merge/README.md)).
- `gh pr merge <n> --auto` enters the merge queue; pass no strategy flag.
  Rebase only for conflicts or CI's branch writeback, not because main moved.
- Queue entries can have `autoMergeRequest: null`; inspect
  `mergeQueueEntry{state}`. Read an ejection's failure before re-enqueueing.
- The #7450 rollback implementation is staged default-off. Durable rollout
  failure creates a recovery receipt only when enabled. Its worker reverses
  the full landed PR range and creates or adopts `revert(<scope>): ...` with
  `Reverts #N`. Ordinary admission, required Linux checks, independent exact-head
  review and queue ordering still apply. Landing reopens the original issue
  with evidence and records the reverted outcome. Source holds and human
  ownership stay binding. The revision gate stays off; operational acceptance
  remains on #7450 with the authorized landing and validation owner.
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
`#comment-<id>`. Columns are 1 Backlog, 2 Todo, 3 In Progress, 4 Done and
5 Canceled; priorities are `urgent`, `high`, `medium` and `low`.

A session on Joe's account uses the API as `joe-sessions` ("Joe (sessions)"),
signing in with `joe-sessions@jomcgi.dev`. itsaplan 1.10.0 allows no hyphen in
a human username, so its mention handle is `@joesessions`. It is a regular
member of HOME; it has no admin role in the factory workspace and is not an
agent. Record Joe's decisions as `joe` or this sessions account and link the
record from the HOME issue. `factoryadmin` is reserved for bootstrap and
break-glass recovery; its comments are never evidence of Joe's decisions.
Dispatched agents have no itsaplan access; their issues come from the connector.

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
- **Done when:** create one checklist with this exact title. Each item states one check a reviewer can verify.
  Do not add an approval, the human gate or the merge as an item. The goal check
  cannot see an approval in the diff, and the human-gate hold covers it
  ([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-759#comment-10159)).
  An issue with a Done-when list must not contain a fenced code block, HTML or
  a thematic rule line anywhere. If it does, the goal check counts no criteria
  ([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-436#comment-10910)).
- **Long design or reference text:** put the full record in an itsaplan document. Summarize required design details in the description and link the document.
- **Logs and screenshots:** add attachments. State the relevant errors, reproduction steps and visible results in **Problem**.
- **Joe's decisions:** record each in a comment by `joe` or `joesessions`. State the decision under **Decisions** and link the comment.

Dispatched agents cannot read itsaplan documents, comments or attachment contents.
The connector sends attachment names only. Before delegation, put all required
context in the description and use **Done when** for the checks. Links preserve
the source records for human readers. If the required context exceeds the ticket
limits, split the work into smaller sub-tasks before delegation.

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

Use `blocked_by` for prerequisites so the connector can enforce run order.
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
  `role: "user"` and `isAgent: false` before writing. After the first rollout,
  post a comment on HOME-59 mentioning `@joe` and confirm its author is
  "Joe (sessions)". Do not fall back to `factoryadmin` if this sign-in fails.
- Read the board with `GET /projects/HOME/issues/board`; user IDs are under
  `assignees` in `GET /projects/HOME`.
- Write with `POST /projects/HOME/issues` (`title`, `description`,
  `columnId`, `priority`, `assigneeUserId`, `delegateUserId`, `initiativeId`,
  `parentId`),
  `PATCH /issues/<id>`, `POST /issues/<id>/comments` (`body`) and
  `POST /issues/<id>/links` (`targetIssueId`, `kind`: `blocks`,
  `blocked_by`, `relates`, `duplicates`).

Setting `delegateUserId` to the coding agent (`task-agent`) starts a run
with the ticket's current content. Complete the ticket before delegation. The connector holds
the run, without using an agent slot, until each `blocked_by` issue is in a
completed column (HOME-55). A canceled blocker or a cycle keeps the hold and
gets a comment; complete the blocker or change the link. Never predict a new issue's
key: other sessions create issues concurrently, so read it from the response.

To schedule factory work for later, put the issue in Backlog, set its start
date, add the project label `deferred`, and leave its delegate empty. The
bootstrap creates this label in each bound project. On the first poll on
or after that UTC date, the connector comments with the date, moves the
issue to Todo, then delegates it to the binding's coding agent. Archived
issues are skipped. Removing the label before the start cancels the
schedule. A stored operator stop still holds the issue. Open blockers do
not delay a scheduled start (HOME-55).

For a full observation window, calculate its end from verified rollout.
If the end falls after midnight UTC, set the deferred start date to the
following UTC date. To run earlier on the day the window ends, delegate after
its end time.

### Private goal reasons

A `factory review` goal finding, such as `HOME-N: stated problem not
addressed` or `HOME-N criterion 3: not met`, gives no reason on GitHub. The
reasons come from the private issue, so they stay off GitHub. The reviewer
keeps them in its goal audit bucket, which only the reviewer can read.

- **Factory PR:** the connector sends the reasons to the coder with its
  revision task.
- **Maintainer PR** (author `jomcgi`): request them on the HOME issue
  that the finding names. The connector replies there with a comment.

```mermaid
sequenceDiagram
  participant S as Session (joesessions)
  participant I as itsaplan HOME issue
  participant C as Connector
  participant R as Reviewer
  S->>I: Request goal feedback for repo#PR@head
  C->>I: Read the request (every 120 s, 4 PRs a poll)
  C->>R: Read the reasons for that head and check
  C->>I: Reply comment with the reasons
  S->>I: Read the reply
```

1. Wait until `factory review` completes on the current head of the PR.
   The PR must be open, not a draft, on a branch in `jomcgi-org/homelab`,
   with base `main`.
2. Sign in as `joesessions` ([API access](#api-access)). Get the issue ID
   from `GET /projects/HOME/issues/<N>`.
3. Post a comment with `POST /issues/<id>/comments`. Put the full head SHA
   on one line:

   ```text
   Request goal feedback for jomcgi-org/homelab#9098@<full head SHA>
   ```

4. Read the reply with
   `GET /issues/<id>/feed?filter=comments&order=desc&limit=20`. It starts
   with "The reviewer's goal check gave these reasons for PR #N". Each
   120 s poll visits 4 open maintainer PRs in turn. With 12 open PRs, the
   connector finds the request in up to 6 minutes, then sends the reply.

The connector checks the maintainer, the current head, the completed review
check and the issue before it replies, and again before it posts. Each
request gets one reply. A new head needs a new request. Do not edit the
request: the connector reads only unedited comments. No reply comes in these
cases:

- The head moved, or the review check is incomplete, cancelled or overflowed.
- The goal check gave no reasons.
- The request is not in the issue's newest 100 comments.
- An account other than `joe` or `joesessions` posted the request.

The reply is private. Use it to change the diff or the issue. Keep its text
off GitHub: PR text, comments and commits. Keep it out of issue titles and
descriptions, because the storyboard publishes those. Keep it out of factory
agent tasks. The storyboard does not publish issue comments. Web sign-in to
itsaplan admits only `factory-operators` and authentik admins, with a second
factor. Dispatched agents have no itsaplan access. The connector also keeps
the reply in its `outbox` table, which the `factory_sql` readers can read
([HOME-1366](https://factory-plan.jomcgi.dev/factory/issue/HOME-1366)).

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

To take delegated work from the factory, stop it with
`connector cancel <ISSUE> --by joe`, or move the issue to Canceled and leave
it there, and close its PR: a closed PR cannot merge, and reopening it is the
new owner's choice. Changing the assignee or removing the delegate stops nothing. Wait
for the stop to settle before anyone else touches the work. The connector's
database covers itsaplan runs and its own review rounds, which itsaplan has no
record of. Set `FACTORY_OPERATOR_KUBECONFIG` to the path of the operator’s existing factory OIDC kubeconfig. Use the `factory` context from the [factory kubectl setup](../../projects/home-cluster/README.md#kubectl-through-authentik) and an account authorized for database exec.

```sh
kubectl --kubeconfig="${FACTORY_OPERATOR_KUBECONFIG:?Set the operator kubeconfig path}" --context=factory -n factory-db exec factory-db-1 \
  -c postgres -- psql -At -d factory_connector -c "
  SELECT w.state,
    (SELECT count(*) FROM run r WHERE r.work_item_id = w.id
       AND r.state <> 'closed') AS open_runs,
    (SELECT count(*) FROM cancellation c JOIN run r ON r.id = c.run_id
       WHERE r.work_item_id = w.id AND c.state = 'pending') AS pending,
    (w.pr_create_check_at IS NOT NULL) AS pending_pr_create,
    (SELECT p.number FROM pull_request p WHERE p.work_item_id = w.id) AS pr
  FROM work_item w WHERE w.issue_key = 'HOME-N'"
```

The stop has settled when the state is `stopped`, `open_runs` and `pending`
are 0, `pending_pr_create` is false (a cancellation is confirmed only after kagent confirms the task
stopped), and GitHub shows the PR closed or merged
(`gh pr view <pr> --json state`). The connector's own PR fields are its last
poll and can be stale. When the query shows no PR, look on GitHub for one
from the issue's branch, which the connector may have opened after its last
write: `gh pr list --head factory/HOME-N --state all`. Close any open one.
If GitHub is still processing a factory PR create when delivery stops, the
connector keeps the stop pending across empty lookups. When the PR appears,
the connector comments with the stop reason and closes it. A definitive
create rejection also settles the request. If GitHub never reports an outcome,
leave the old issue stopped and its branch reserved. To continue the work,
use a new HOME issue and a different branch. The connector continues watching
the old branch and closes a late factory PR there. The connector publishes the stop reason as a
review comment. If GitHub loses the response, the connector resumes with
the same draft review. If
`factory-db-1` is not the primary, take the name from
`KUBECONFIG=~/.kube/factory-sessions.yaml kubectl -n factory-db get cluster
factory-db`.

Then file a new HOME issue, assigned to Joe with no delegate, that links the
canceled one and names what remains. To hand the work back, delegate that
new issue.

On a PR, `human` means a person owns it and `needs-human` asks for a decision.
Both hold the PR at the connector and the reviewer, and agents must not add or
remove them without an explicit handoff instruction.

When the connector records an event as `round_limit`, check both the event
lookup and the dispatch budget. On its next poll, the connector can reconsider
a recorded `conflicting` event if `rebase_rounds < maxRebaseRounds`. For any
other recorded `round_limit` event, including a split-required check failure,
lookup requires `review_rounds < maxReviewRounds`. The event must still match
the current PR head and pass the duplicate checks for event ID and for event
kind and source already acted on for that head.

At dispatch, an eligible conflict makes the whole batch use the rebase budget.
If the sole eligible event is a split-required check failure, dispatch requires
`split_rounds < maxSplitRounds`. All other batches use the review budget.
For recovery, raise each exhausted bound needed for lookup and dispatch through
a reviewed values change. The next poll can then act without a new review.

A `jomcgi` changes-requested review restarts a PR only when two things hold:
its work item has review rounds left (`review_rounds < maxReviewRounds`, for
example after the bound was raised), and no earlier `jomcgi` changes-requested
review acted on the same head. A second one on that head counts as a
duplicate. When a fresh review is needed:

1. Check that its head is unchanged and no run is open (the query above).
2. Post the review on that exact head. Give it the reviewer's blocking
   findings and the failing CI targets, because the coding agent can't read
   BuildBuddy. The round prompt keeps 4000 characters. On a conflicting PR,
   the round also tells the agent to rebase.
3. Once `review_event` shows the review as `acted`, dismiss it, because
   a trusted changes-requested decision keeps the PR out of the queue. If it
   shows `round_limit` or `duplicate`, nothing started: use the paths below.

On a PR whose only blocker is the reviewer's hold
(`factory-review:human-gate-only`), a changes-requested review reinstates the
hold, and the connector ignores every event while it stands. There, approve
after the changes-requested review instead of dismissing it, and only when
Joe has cleared that hold.

In any other state, a review can't restart the PR:
- **Review rounds are spent:** raise the bound through a reviewed values
  change first.
- **The head has already been used:** a new head gives the connector new
  events to act on.

Otherwise, stop the work as above and file what remains as a new HOME issue.

The retiring hub factory reads the same labels on GitHub issues:

Label an issue `human` when Joe or another person takes ownership, including
implementation, coordination or observation acceptance. This label excludes
both delivery and advisory refinement even when `agent-ready` is present.
Add it before removing `agent-ready`; leave a comment naming the owner, why
work is handed off and what remains. Assignment is useful but not required.
`needs-human` means the factory needs a decision; `human` means a person owns
the work. Agents must not add or remove `human` without an explicit handoff
instruction, relabel owned work `agent-ready`, or start competing work.

The factory fences new starts after observing `human`, reconciles existing
attempts and their costs, then records cancellation with `human_handoff`
evidence. This is neither a delivery success nor an escalation. Unknown
invocations and reservations remain fenced until normal reconciliation proves
their outcome. A handoff is sticky for an admitted receipt: removing the label
does not resume it. Return work through explicit factory re-admission after
the old task settles; removing `human` only restores intake eligibility.
Issues and existing PRs stay open for the human owner.

## Knowledge and production evidence

Use the Hindsight `memory` recall, when bound, for recurring failures; confirm
results against current code and live state. Report durable findings with
evidence and dispute facts shown wrong. Unavailable MCP tools are not a
blocker; briefs for other agents must include the evidence they need.

Follow `docs/runbooks/argocd-outofsync.md` for rollout failures.

## Where to look next

Files under `docs/agents/` are procedures for specific jobs. Open one only
when its row applies.

| When | Read |
|------|------|
| Working under `projects/jomcgi-site/web/` or `projects/factory-landing/web/` | that directory's `AGENTS.md` |
| Factory: connector, broker, reviewer, agents, chart | [factory architecture](../../projects/factory/ARCHITECTURE.md); `projects/factory/REVIEW.md` for its review rules |
| Factory home cluster request path, authentication and storage | [Platform §1, Clusters](../../projects/home-cluster/platform/ARCHITECTURE.md#1-clusters) · [Factory cluster architecture](../../projects/home-cluster/ARCHITECTURE.md) |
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
| ArgoCD OutOfSync, stuck rollout, "is my change live?" | `docs/runbooks/argocd-outofsync.md` |
| Adding a service | "New service" in Gotchas above, `projects/home-cluster/platform/ARCHITECTURE.md` section 4, `projects/home-cluster/platform/kustomization.yaml` (the live workload list) |
| Observability or alerting | `docs/observability.md` |
| Frontend or design: tokens, palette, motion, a11y | `.impeccable.md` |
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

Register each state machine in [the registry](../../projects/state-machines.json) with its implementation paths, specification and simulation; CI and the daily TLA check validate it.
Link a HOME modeling ticket for any missing artifact.
When a PR changes a covered path without changing its specification, the reviewer asks whether the model needs updating and treats the question as advisory.
