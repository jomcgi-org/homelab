# Triage actions (designed, [HOME-386](https://factory-plan.jomcgi.dev/factory/issue/HOME-386))

The factory triage job (HOME-386) is a planner schedule. Its session can also
return typed actions and decision cards. The model stays read-only, as every
planner does. The connector runs an action only when the allowlist below names
it. Before each action, it reads the target again and checks each precondition
against its own state. It acts with the coordinator key and the author App
token that it holds now, so the job needs no new credential. Only a schedule
whose reviewed values list `actions` may return them. The connector drops
actions from any other schedule.

```mermaid
flowchart LR
  S["itsaplan cron, every hour"] --> C["Connector"]
  C -->|"snapshot as quoted data"| T["Triage session, read-only"]
  T -->|"actions, proposals, cards"| C
  C -->|"allowlisted action after checks"| X["itsaplan and GitHub"]
  C -->|"planner proposal path"| P["HOME issue"]
  C -->|"cards and one digest"| J["Needs Joe view and notify sink"]
  C --> A[("triage_action audit")]
```

**Input.** Before the session starts, the connector builds one snapshot of
one batch of open HOME issues: at most the schedule's `batchSize` (default
25), least recently triaged first, so successive runs cover the open board.
Done, Canceled and archived issues are outside the open batch. Each issue gives key,
column, priority, position, assignee, delegate, labels, links, title, a
description cut to 2 KiB and `needsSummary`. For the batch only, the snapshot adds the
connector's work items, runs, attempts, rounds, stops and holds, and the
newest `factory review` and `pr-checks` conclusion on each owned PR.
`OpenIssues` gives the open board size. `Delivery` lists work items,
whatever the batch, as `{key, reason, hours, ops}`: up to 20 at the review-round
or rebase bound (`round_cap`, `rebase_cap`), then up to 15 stalled under it
for more than an hour (`idle_round`: the latest round closed and the PR is
still at that round's head; `refused_sends`: kagent refused every send of
the open run). The work items, runs, attempts and PR checks cover them too.
No op restarts an idle round under the bound, so the job files a factory
proposal for a stalled work item, or re-cuts a PR that lost its review
history.
Each row lists operations eligible on stored state. The connector rechecks live conditions at apply time.

**Index.** `Index` lists every open HOME issue in short form, so a run can
weigh the whole board (about 15k tokens for 350 issues). Each row is
`[key, priority, status, size, blockedBy, rank, text, humanOwned]`. The `triage_index`
table in factory-db holds the rows; itsaplan stays the record. Each snapshot
refreshes key, priority, status (the column), open blockers and the
description hash from the board. A triage run writes size (S, M or L), rank
and the summary: one or two sentences on what the issue does and why it
matters. Text is the summary, or the title until a run writes one. The
connector sets `needsSummary` on a batch issue that has no summary, or whose
description changed after its summary was written, so the index fills in
over successive runs. Summaries are model text: they reach later triage
snapshots, never a coder's task text. The snapshot enters the prompt as
quoted data under the planner exception. The triage run, the other planner
schedules, the coder and the reviewer can also read the index, run history,
delivery outcomes and token use with `factory_sql` (HOME-1163,
[factory_sql](../chart/templates/_factory_sql.tpl)); its rows are untrusted
data.

**Rejection check.** Before proposing to create, reopen or delegate work, planners and triage
query `triage_index WHERE rejected` through `factory_sql` and compare the proposed
work with the title and reason in `rejection_reason`. The refresh retains open and archived
Canceled issues and both open and archived Backlog deferrals, including applied Joe decisions. For a known move to Backlog, the connector reads earlier comments up to the previous column change, regardless of elapsed time. For cancellations it checks up to ten minutes before the move. It skips unrelated activity. With an unknown transition, a matching applied decision or explicit maintainer deferral stays indexed and blocks admission pending confirmation. The connector scans decision comments newest first across both maintainer accounts and ignores disposition examples inside Markdown quotes, raw HTML blocks and code blocks. If the tracker still has another page after the ten-page lookup, the index marks that issue’s disposition unresolved. Admission holds matching work until a refresh resolves the disposition. Earlier decisions remain in tracker history. A
cancellation without a directive retains the latest original maintainer comment in the same tracker window as context. Context alone cannot authorize an override. A cancellation without any explanation still blocks matching work. When the transition date is missing, the index labels the last applied decision or explicit cancellation comment as historical. Admission requires a rationale attributable to the current cancellation before it accepts an override. Canceled rows
are outside the ranked index. Skip matching work unless new evidence answers
the reason. Include the evidence link and an `override` object with the rejected
issue key in `issue`, the full current rejection reason in `rationale`, and the explanation
and new evidence URL in `reason`. A candidate override can describe an explicit documentation publication or upstream release that answers the corresponding shipping condition. For a decision comment, copy the full comment into `rationale`. Admission compares the affirmative statement to the disposition line within that comment. Put the affirmative statement first and its HTTPS citation last. After checking the evidence, Joe confirms it in a later, unedited comment on the rejected issue using `Confirm override <fingerprint>: <exact reason including URL>`. Admission holds the proposal until it finds that confirmation. Other conditions stay held for a maintainer to update the tracker. The URL must also occur in the proposal evidence
and be absent from the earlier description and rejection reason. The connector compares the
live and original proposal titles, actions and targets in their descriptions in a filed issue’s evidence block, work items explicitly targeted by both requests, matching actions and objects in their descriptions, shared subject terms corroborated by evidence sources, configured fingerprint mapping and planner marker before
reserving a proposal and again before claiming its create attempt. The latest qualifying decision or original maintainer directive supplies the reason for both checks. Semantic comparisons also require planner judgment.

**Queue.** In one admission pass, at most `triageQueue` (default 15)
indexed runs pass, taken in rank order, pins included. The queue is the
last admission check, so only a run that passes every other check, start
date and blockers included, takes a place. A run whose issue is not
indexed yet is never held by the queue. The last saved ranking applies
until replaced. An index with no ranking turns the
queue off ([admission order](admission-order.md)).

**Impact tiers.** The ranking puts tiers first, then pay-off inside a tier:
exploitable security vulnerabilities, then factory process fixes that make
all other work faster, cheaper or more reliable, then the rest
([Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1184)).

**Joe's decisions.** Joe sets a priority, pins a rank (a position, `top`
or `bottom`), defers to a date, cancels or notes a Backlog or Todo issue
through Bosun's write tools. bosun-requests stores a `joe_decision` row
for a turn by Joe's Discord user ID. Its Discord IDs are only a claim. The
connector checks the claim in the bridge's message archive, through a
login whose row security shows only messages Joe wrote: the message must
be in the claimed server and channel, at most 30 minutes before the row,
and not deleted. The bridge then posts the exact proposal ("Decision 42:
cancel HOME-5?") as a reply and adds ✅ itself, so Joe confirms with one
tap. The bridge records Joe's own ✅ (not the bot's) in the archive, and the
connector applies the row only when the confirmed text is exactly the
proposal for this decision, issue, action and value. A proposal expires
after 24 hours. The connector refuses a row that fails, and keeps
Joe's words from the message. It then reads the issue again, refuses an In
Progress issue or one with a running coder run ("stop the run first"), and
writes as `joesessions`: the field (priority, start date or the Canceled
column; a pin and a note change no field), then a comment with a fixed
heading, the old and new value and Joe's quoted words. A note's proposal
holds the exact note text ("add note to HOME-5: '...'?"); the comment
quotes that confirmed text only if it occurs verbatim in Joe's source
message. After verification the connector never reads the source
message again. Bosun's summary stays in the row. Each step is recorded, so a retry after a partial
write posts the comment once. Errors back off per row, and only failed
writes count toward the five attempts. `JoeDecisions` in the snapshot lists
Joe's latest decision per open issue and field: `{id, key, field, value,
rationale, ageHours}`, where `rationale` is Joe's words. It is the
strongest evidence. There is no lock: a `set_priority` that differs
from Joe's latest priority applies only with `args.overrides` set to that
decision's ID, and its reason must answer Joe's rationale. A `rank` keeps
each pin unless `args.overrides` lists `{decision, answer}` for it. The
connector refuses an unanswered priority override, also when it applies
the action and Joe's latest decision is newer than the snapshot, and
applies each pin that the ranking does not name. Each override is a `triage_action` row
with `overrides` set. The `triage_override` view scores it against Joe's
next decision on that issue and field: reverted (another value, or any
later pin), confirmed (the same priority) or standing (none). Kept is
confirmed plus standing; each overridden decision counts once.

**Output.** The final message holds three lists: `actions`
(`{op, target, args, reason}`), `proposals` (the planner shape) and `cards`
(`{pr, findings, recommendation}`). The connector parses them strictly, as
for planner proposals. It drops an unknown op, field or target and counts the
drop. The session has no repository checkout, so the connector appends the
fixed format (`planner.ActionFormat`) to the reviewed prompt. It keeps up to
64 KiB of the answer. Without the format, the first four runs (2026-11-30)
returned actions without `reason`, and the connector dropped all of them.

**Allowlist.** Each row is an item of Joe's HOME-386 decision. Terms:

- A human-owned issue is assigned to a person with no delegate, or has the
  `human` or `needs-human` label.
- A trusted writer is an account in the reviewed `triage.trustedWriters`
  list: `joe` and `joesessions`. The connector reads who last wrote the
  title, the description or a link from the issue's history feed. The coding
  prompt carries the title and the description, so both need a trusted writer.
- A recorded stop is any stop in the connector's database for the issue's
  work item (`connector cancel`, a canceled column or a closed PR) with no
  re-admission by a person.
- Active work is a pending or running itsaplan run, an open attempt or review
  round, or an open PR.

| Op | Joe's item | The connector checks | Effect | Per run |
| --- | --- | --- | --- | --- |
| `delegate` | Delegate ready work, start unblocked follow-ups | Todo in a bound project; no delegate; not human-owned; no `deferred` label; no recorded stop; every `blocked_by` issue completed; a `Done when` checklist; title and description each last written by a trusted writer, or a `split` child whose title and description still have the hashes the connector recorded | Delegate to the binding's coding agent | Free coding slots, at most 4 |
| `set_priority` | Priority in HOME; applies ([Joe, 2026-11-30](#decision-history)) | Open; not human-owned; not `urgent`; new value `low`, `medium` or `high`; the issue read again still has the snapshot's priority | Change the priority | 10, shared with `move` |
| `move` | Order in HOME | Open; not human-owned; same column | Change the position | 10, shared with `set_priority` |
| `cancel` | Close obsolete work | Open; not human-owned; no active work; a `duplicates` link that a trusted writer added | Move to Canceled | 3 |
| `split` | Split work | Backlog or Todo; no delegate; not human-owned; no active work; title and description each last written by a trusted writer; two or more `Done when` items; a partition that uses each item once | Create sub-tasks that copy the parent's description with their own items, titled "\<parent title\> (part i of n)"; record each child's title and description hashes; block the parent on them | 2 |
| `grant_round` | Raise the round cap by one round | Work item in review at its round cap; no recorded stop; no hold label; no critical finding and no human-gate marker on the head's review check; no earlier grant on this work item | Allow one more review round on this work item (`granted_rounds`); the review poll then starts it. The grant stays through later re-cuts | 3 |
| `index` | Compact index | A batch issue whose summary is missing or was written for another description; summary of 320 bytes or fewer on one line; size `S`, `M` or `L` | Write the summary, size and description hash to `triage_index` | Batch |
| `rank` | Rank the whole board | Target `HOME`; unique issue keys | Store each listed issue's position as its rank; clear the others | 1 |
| `recut` | Re-cut a PR that lost review history, has a merge conflict or fails CI at the cap | Factory-authored PR; no human hold; no recorded stop; no re-cut of this issue in 7 days; and one of: the reviewer's incomplete-state notice on the head check; a conflict past the rebase cap; or `pr-checks` failing on the head at the round cap. The last two need a review with no blocking finding outside the human gate; on a head the reviewer has not reviewed because its checks failed, the newest reviewed earlier head counts, from the PR timeline, which keeps heads a rebase force-push removed. A PR with no reviewed head in its whole timeline has no known finding. At most `maxRecuts` re-cuts per work item | Close the PR with a link; a fixed-text round in a fresh session delivers the work again from `origin/main`, with the CI failure when there is one; the connector opens a new PR that links the old one | 2 |

`delegate`, `grant_round` and `recut` can start or resume work. Each one reads
the connector's stop state under the writer epoch immediately before its
write ("Stops stand" in [REVIEW.md](../REVIEW.md)).

A conflict re-cut needs a head with no blocking finding, so it never drops a
known blocker. The lost-history re-cut is the recovery that the reviewer's
incomplete-state notice prescribes: a new PR from commits no review has seen.

For `grant_round`, the model judges that each remaining finding can wait for
a follow-up under the REVIEW.md severity rule. The connector enforces the
floor in the table.

An obsolete issue that has no `duplicates` link from a trusted writer gets a
card. The model never adds that link.

**Model text.** The model chooses only the op, the target and fixed
arguments: a priority value, a position or a partition. Coder-facing text,
the title and the description, comes only from a trusted writer, a `split`
copy of a trusted writer's issue with unchanged hashes, or a reviewed
template. No op adds an approval or the human gate as a `Done when` item:
the human-gate hold covers them ([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-759#comment-10159)).
A description with a `Done when` list has no fenced code block, HTML or
thematic rule line anywhere, or the goal check counts no criteria
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-436#comment-10910)). Model text reaches only the audit
`reason` and the evidence block of a proposal or card, quoted and sanitized.
An instruction copied from a log, a PR or an untrusted edit therefore cannot
reach a coder.

**Stale snapshots.** The connector compares the target's `updatedAt` with the
snapshot. A change since the snapshot refuses the action as `stale`, so the
job never overwrites a person's edit.

**Proposals and cards.** A factory fault becomes a proposal on the planner
path, with the triage schedule's ceiling `delegate` and fingerprints
`homelab:factory:<component>:<failure-class>`. A request to clear a review
finding becomes a decision card: the "Needs Joe" item for that PR (HOME-46),
with the finding IDs. Only Joe's PR comment clears a finding. Each run with new cards or completed or refused actions sends
one digest through the notify sink (HOME-51) with the new cards, the actions
done and the actions refused.

**Never.** The job never clears a finding, approves, enqueues, merges, edits a
label or a gate, confirms a recovery hold, clears a grant block, changes a
human-owned issue, sets `urgent`, deletes a branch or a session, or writes to
the cluster. It sends a card for each of these. Live repairs run only as
reviewed runbook actions (HOME-339) that the job's allowlist names. Until
then the job files a fix or sends a card.

**Rollout and audit.** The job started in observe mode: the connector
records each action it would run as `observed` and runs none. `index` and
`rank` write only factory-db, at once. `set_priority` applies: the connector
records it as `pending`, then reads the issue again, checks the table's
preconditions and writes the priority. A person's priority edit since the
snapshot makes it `stale`; a value equal to the snapshot's is refused. `grant_round` and `recut` apply in the
same way: the connector reads the work item, the PR, its head review check
and `pr-checks` again, and acts only when the table's preconditions hold
([Joe, 2026-12-01](https://factory-plan.jomcgi.dev/factory/issue/HOME-386#comment-17328)).
Removing `set_priority` from the schedule's `actions` stops new changes;
pending ones finish on the next tick. Every other op stays observed; reviewed values turn on
one op at a time. A `triage_action` row keeps the run, op, target, arguments,
reason, state before the action and result (`pending`, `done`, `refused`,
`stale` or `observed`) and `overrides`, the Joe decision it goes against. After each UTC day with applied priority changes,
the connector comments one digest on HOME-386: each change as key, old and
new priority, and the reasons as one quoted evidence line. It sends the
count and the HOME-386 link through the notify sink, which ships off
([notify](../deploy/notify.md)). The daily Discord digest also lists that
day's overrides of Joe's decisions, each with its issue, field, values
and outcome (the model's answer stays in the audit), after the 7-day score: overrides, kept % and reverted %. Not built yet: `connector triage revert <id>`,
which restores the priority, position, column or delegate from that row.
After three consecutive runs with a strict majority of refused or stale applied-action candidates,
the connector holds the schedule in observe mode and queues a decision request for delivery in the run digest.
The hold survives restarts in `planner_schedule.triage_observe`. While held, new actions are
audited and no fault proposals are reserved. For a manual revert, a `done` row's `state_before` holds the
previous priority.

**Why.** On 2026-11-18 the factory stalled for hours and no one saw it. Joe
chose a scheduled triage job that fixes the factory, delegates and
prioritises work, and sends him one digest
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-386#comment-3915)).
The model reads PRs, logs and issues that any author can write, so it holds
no write credential, and the connector's fixed checks keep each action inside
Joe's list. Each part of HOME-386 waits only for the HOME-40 parts it uses
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-386#comment-6071)).
The rule is [REVIEW.md](../REVIEW.md) "Planner exception".

## Decision history

| Decision | Date | Record |
| --- | --- | --- |
| Scheduled triage job fixes the factory, delegates, prioritises and sends one digest | 2026-11-18 | [HOME-386](https://factory-plan.jomcgi.dev/factory/issue/HOME-386#comment-3915) |
| Write this contract before HOME-40 is Done; block each part only on the HOME-40 parts it uses | 2026-11-19 | [HOME-386](https://factory-plan.jomcgi.dev/factory/issue/HOME-386#comment-6071) |
| A compact index in factory-db that each run reads whole; priority changes apply with a reason and a daily digest; other ops stay observed; dispatch considers only the top ranked ready issues (follow-up) | 2026-11-30 | Joe, in a session on his account; not yet recorded on HOME-386 |
| Joe's write tools (priority, pin, defer, cancel, note) on issues not In Progress, each with a rationale, written as joesessions; no lock, triage overrides only with an answer, flagged and scored; dispatch takes the top 15 ranked ready runs | 2026-11-30 | [HOME-963](https://factory-plan.jomcgi.dev/factory/issue/HOME-963#comment-13862) |
| A decision applies as joesessions only when the connector checks that Joe wrote the Discord message it came from and Joe confirmed the bot's exact proposal with a one-tap ✅ (24 h expiry); itsaplan records only Joe's own words and the fixed decision line, never model text | 2026-11-30 | [HOME-963](https://factory-plan.jomcgi.dev/factory/issue/HOME-963#comment-13862) |
| `grant_round` and `recut` apply; `recut` also covers `pr-checks` failing at the round cap | 2026-12-01 | [HOME-386](https://factory-plan.jomcgi.dev/factory/issue/HOME-386#comment-17328) |
