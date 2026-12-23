# Factory v2 blocks or repeats a work item after its run ends early

Reviewed `main` at `cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1` and the live cluster on 2026-12-23, from 06:00Z to 09:58Z. An independent review after the merge corrected this page. The audit covered the Factory v2 workflows, the turn sandbox, the broker, the apply workers and the artifacts store. It did not read stored turn files, database rows or substrate logs before 2026-12-23.

This page holds no security finding. [security.md](../security.md#findings-and-threat-model) sends each security finding to the private record.

## Findings

| ID | Severity | Finding | Seen | Ticket |
| --- | --- | --- | --- | --- |
| A-01 | High | A run without a patch blocks its item for 168 hours | Live | [HOME-2548](https://factory-plan.jomcgi.dev/factory/issue/HOME-2548) |
| A-02 | High | A seed update deletes the templates in use first | Live | [HOME-2549](https://factory-plan.jomcgi.dev/factory/issue/HOME-2549) |
| A-03 | High | A failed tracker read starts an item that must wait | Live | [HOME-2550](https://factory-plan.jomcgi.dev/factory/issue/HOME-2550) |
| A-04 | Medium | The coder never gets the checklist of its ticket | Each turn | [HOME-2551](https://factory-plan.jomcgi.dev/factory/issue/HOME-2551) |
| A-05 | Medium | A factory merge closes an issue before its activation step | No case yet | [HOME-2552](https://factory-plan.jomcgi.dev/factory/issue/HOME-2552) |
| A-06 | Medium | A nested worktree or a stray file loses a finished turn | No case yet | [HOME-2553](https://factory-plan.jomcgi.dev/factory/issue/HOME-2553) |
| A-07 | Medium | The pre-push review is never used again | Live | [HOME-2554](https://factory-plan.jomcgi.dev/factory/issue/HOME-2554) |
| A-08 | Medium | A worker that is not Ready for 16 seconds can lose its turns | Live | [HOME-2567](https://factory-plan.jomcgi.dev/factory/issue/HOME-2567) |

All eight were still open on `main` at `f85a8896ad` (11:53Z). At 09:15Z [#10557](https://github.com/jomcgi-org/homelab/pull/10557) added three alerts on v2 runs. None of them reports a completed run without a patch (HOME-2513).

The dispatcher is the scheduled pass `itsaplan-reconcile`, which runs every 10 minutes. Each coder or review turn is a fork of a seed, a sandbox that a worker pod keeps ready. A template describes a seed, and each seed update makes a new generation of templates.

The end of a run decides what the dispatcher can do next:

```mermaid
flowchart LR
  tracker["tracker read"] -- "fails and opens the gate (A-03)" --> run["WorkItemWorkflow"]
  pass["itsaplan-reconcile"] -- "starts" --> run
  run -- "makes no patch (A-01)" --> completed["Completed"]
  run -- "loses its template or seed (A-02, A-08)" --> failed["Failed"]
  completed -- "blocks the item for 168 hours" --> pass
  failed -- "permits a new run, without a limit" --> pass
```

### A-01 A run without a patch blocks its item for 168 hours

**What happens.** A coder turn without a patch ends the run without an error ([work_item.go:677-700](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/v2/worker/workflows/work_item.go#L677-L700)), so Temporal stores it as Completed. The dispatcher starts an item again only after a failed run ([live_wiring.go:727-739](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/v2/worker/live_wiring.go#L727-L739)). Temporal keeps the completed run for 168 hours ([bootstrap.go:39](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/v2/temporal-server/bootstrap/bootstrap.go#L39)), so the item waits that long. Each pass still reports `completed`.

A failed run starts again in a later pass, from its first turn and without a limit. The new run does not look for an open pull request of its branch. It pushes over that branch, and then GitHub refuses a second pull request ([activities.go:654-710](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/v2/worker/author/activities.go#L654-L710)). [#10485](https://github.com/jomcgi-org/homelab/pull/10485) added the search for an open pull request on `main` at 10:24Z.

**Evidence.**

- `sum(increase(workflow_success{workflowType="WorkItemWorkflow"}[7d]))` was 6 at 09:45Z. None of these runs made a pull request.
- HOME-1207 ended at 06:48Z, and the pass at 06:50Z logged `skipped_already_started=2`, one more than before.
- HOME-2493 failed 18 times in a row from 2026-12-18 22:10Z to 2026-12-19 02:20Z.
- HOME-2081 opened [#10560](https://github.com/jomcgi-org/homelab/pull/10560) at 07:49Z, and its run failed at 09:12Z. The run of 09:30Z made a new patch in 11 minutes and replaced the two commits of [#10560](https://github.com/jomcgi-org/homelab/pull/10560). Then it failed with `A pull request already exists`. An operator session removed the item from dispatch at 09:46Z.

**Fix.** Start an item again only after a failed run or a run without a patch, at most three times. Wait longer each time. A stop, a closed pull request and a hold for a person also end as Completed ([work_item.go:476-490](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/v2/worker/workflows/work_item.go#L476-L490)). Do not start the item again after one of these. After the third run, post the last result and add `needs-human`. Rollback: revert the change. Check: an item without a patch starts again, a stopped item does not, and no item has more than three runs.

### A-02 A seed update deletes the templates in use first

**What happens.** The provision script deletes the old templates before it creates the new ones ([provision.py:968-991](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/platform/substrate/gvisor-fork/factory-v2-provision/provision.py#L968-L991)). A comment gives the reason: the old seeds use slots that the new ones need ([provision.py:364-365](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/platform/substrate/gvisor-fork/factory-v2-provision/provision.py#L364-L365)). The workers use the old names until their own rollout. If the script stops after the delete, no turn can start. The Job has no retry, and Argo CD ignores its health ([job.yaml:28-34](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/platform/substrate/gvisor-fork/factory-v2-provision/job.yaml#L28-L34)).

**Evidence.**

- `actor template not found` occurs in the log of 154 runs from 2026-12-18 22:16Z to 2026-12-19 02:21Z.
- `sum(increase(activity_success{activityType="CreateActor"}[20m]))` shows no success from 00:00Z to 02:20Z on 2026-12-19.
- The update of 2026-12-23 had the same order: first delete at 06:23:09Z, new seeds ready at 06:25:00Z, new workers at 06:25:47Z.

**Fix.** Create the new templates, wait for their seeds, and delete a generation one update later. One more generation books 2 CPU and 2 GiB in each pool. The coder pool has that room beside one turn. First raise the reviewer pool from 4 CPU and 6 GiB ([reviewer-v2-pool.yaml:90-93](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/platform/substrate/gvisor-fork/reviewer-v2-pool.yaml#L90-L93)) to 6 CPU and 8 GiB. Rollback: revert the script and give the Job a new run suffix, because a Job is immutable. Check: the next log shows `step=seed result=ready` before the first `step=retire_template`.

### A-03 A failed tracker read starts an item that must wait

**What happens.** A run checks its blockers each minute and waits while one is not Done. The check ignores an error of the tracker ([activities.go:43-62](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/v2/worker/author/activities.go#L43-L62)). The input of the run names no blocker, so a failed read gives an empty list and the run starts. The next step ignores the same error ([activities.go:77-84](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/v2/worker/author/activities.go#L77-L84)), so the coder can start with an issue key and no task. The dispatcher also reads an error as "no blocker" ([live_wiring.go:778-782](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/v2/worker/live_wiring.go#L778-L782)). The invariant `HOME-1741-1` forbids this start, but it names only files of factory v1 ([INVARIANTS.yaml:442-448](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/INVARIANTS.yaml#L442-L448)).

**Evidence.**

- HOME-1867 waited from 06:30Z with about 120 checks, because its blocker HOME-1629 is canceled. The invariant holds an item in that case.
- After the check at 08:30Z it started a coder turn. The blocker did not change.
- Inferred: that read failed. The only pod of the tracker API runs on the server whose k3s restarted at 08:29Z.

**Fix.** Return the read error from both steps, and repeat the read until the tracker answers. Today a step ends the run after three attempts ([work_item.go:252-261](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/v2/worker/workflows/work_item.go#L252-L261)). Skip the item in that pass of the dispatcher. Rollback: revert the change. Check: a test with one failed read keeps the item on hold.

### A-04 The coder never gets the checklist of its ticket

**What happens.** A ticket holds its acceptance checks in a checklist with the title `Done when` ([reference.md:168](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/docs/agents/reference.md#L168)). The tracker client does not decode it ([itsaplan.go:158-207](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/v2/worker/author/itsaplan.go#L158-L207)), so the prompt gets only the title and the description ([activities.go:111-167](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/v2/worker/author/activities.go#L111-L167)). The block for comments stays empty too, because the tracker does not return them (HOME-2530). The v1 brief had the checklist ([issue_brief.go:162-176](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/connector/dispatch/issue_brief.go#L162-L176)).

**Evidence.** The word `checklist` does not occur in `projects/factory/v2`. The live tracker returns `checklists` on the same route. At 06:01Z, 14 of 76 work items in Todo had no acceptance text in the description.

**Fix.** Render the checklist, sub-tasks, parent and links. Rollback: revert the change. Check: a test finds each checklist line of a recorded tracker answer in the prompt.

### A-05 A factory merge closes an issue before its activation step

**What happens.** A pull request can name an issue with `Closes HOME-N` and a remaining step with `Activation:`. The issue must close after a follow-up for that step ([reference.md:86-93](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/docs/agents/reference.md#L86-L93)). The body of a factory pull request is fixed ([activities.go:287-290](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/v2/worker/author/activities.go#L287-L290)), so a coder has no place to name that step. The merge moves the issue to Done at once ([activities.go:927-933](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/v2/worker/author/activities.go#L927-L933)). A session pull request can hold both lines. The session merge pass then files the follow-up, but no code closes the issue later (HOME-2523).

**Evidence.** Factory v2 opened one pull request until 09:50Z, and none merged. Of the 263 pull requests that merged from 2026-12-15 until then, one had an `Activation:` line.

**Fix.** Let the coder put an `Activation:` line in its commit message. Read that line at a factory merge, file the follow-up, and move the issue when the follow-up is Done. Rollback: revert the change. Check: a test merges a factory pull request with that line in its head commit.

### A-06 A nested worktree or a stray file loses a finished turn

**What happens.** `turn-agent` archives the untracked files after a turn. A directory, an absolute symlink or an archive over 8 MiB ends the capture with an error ([workspace.go:295-312](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/v2/turn-agent/workspace.go#L295-L312), [387-417](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/v2/turn-agent/workspace.go#L387-L417)). The process exits before it stores the finished patch ([main.go:258-261](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/v2/turn-agent/main.go#L258-L261)), and the workflow deletes the sandbox.

**Evidence.** In a scratch repository, `git ls-files --others --exclude-standard` printed a nested worktree as a directory. From 06:14Z the coder prompt forbids a worktree. No live turn ended this way in seven days.

**Fix.** Store the patch, and record each skipped entry in the manifest. Rollback: add a seed generation with the previous image, because the script refuses a changed image in an existing template ([provision.py:990-999](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/platform/substrate/gvisor-fork/factory-v2-provision/provision.py#L990-L999)). Check: a test with a nested worktree still stores `patch.bundle`.

### A-07 The pre-push review is never used again

**What happens.** The design uses the findings of a pre-push review again after the push ([v2-architecture.md:190-197](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/v2-architecture.md#L190-L197)). The store finds a review by a hash of its inputs. One input is the binding name, which says which project setup started the review. A work item sets `homelab` ([live_wiring.go:705-706](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/v2/worker/live_wiring.go#L705-L706)). The two starts of a pull request review leave it empty ([live_wiring.go:308-313](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/v2/worker/live_wiring.go#L308-L313), [temporal_bridge.go:283-289](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/connector/cmd/github-receiver/temporal_bridge.go#L283-L289)). So the hash before the push ([activities.go:339-355](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/v2/worker/author/activities.go#L339-L355)) never equals the hash after it ([activities.go:310-326](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/v2/worker/review/activities.go#L310-L326)). No log line shows the miss.

**Evidence.** The pre-push review of [#10560](https://github.com/jomcgi-org/homelab/pull/10560), the first pull request of v2, passed at 07:49:17Z. The same head got two more full reviews, at 07:49:38Z and 07:50:14Z. The hash also holds the pull request body, and an app added a badge to it. Inferred: that edit caused the last review.

Two more inputs differ for some patches. A deleted file has no SHA before the push ([bundle.go:367-372](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/v2/worker/author/bundle.go#L367-L372)), and GitHub returns one after it. A changed nested `INVARIANTS.yaml` counts only after the push ([activities.go:1076-1117](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/v2/worker/review/activities.go#L1076-L1117)).

**Fix.** Leave the binding out of the hash. Cut the badge and the empty lines before it from the body. Give a deleted file the same SHA on both sides, and read the same `INVARIANTS.yaml` files at the merge base. Rollback: revert the change. Check: a test compares both hashes for a badge, a deleted file and a changed nested `INVARIANTS.yaml`.

### A-08 A worker that is not Ready for 16 seconds can lose its turns

**What happens.** The controller marks a worker unavailable when its pod is not Ready ([syncer.go:350-357](https://github.com/jomcgi-org/substrate/blob/78f4530f5f4bbfd27ec0fe747c2490d10a2e7b69/cmd/atecontroller/internal/workersync/syncer.go#L350-L357)). Each 20 seconds the seed reconciler deletes every seed of a worker that is not active ([seed_reconciler.go:202-213](https://github.com/jomcgi-org/substrate/blob/78f4530f5f4bbfd27ec0fe747c2490d10a2e7b69/cmd/ateapi/internal/controlapi/seed_reconciler.go#L202-L213), [256-258](https://github.com/jomcgi-org/substrate/blob/78f4530f5f4bbfd27ec0fe747c2490d10a2e7b69/cmd/ateapi/internal/controlapi/seed_reconciler.go#L256-L258)). A deleted seed takes its forks with it, although the worker pod still runs. The factory does not repeat a turn after a crash ([activities.go:655-661](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/v2/worker/activities/activities.go#L655-L661)), so the run fails.

**Evidence.**

- k3s on the second server restarted at 09:24:17Z. Its workers were unavailable from 09:24:06Z to 09:24:22Z.
- `atelet` logged 14 `DropSeed` calls at 09:24:18Z. The turn of HOME-2081 ended with `seed_gone: the seed was deleted`, three minutes after its start.
- The worker pod had no restart.
- In seven days, `kube_node_status_condition` shows 11 periods without Ready, and eight of them are shorter than one minute.

**Fix.** Keep a running seed while its worker is only unavailable. The seeds of a deleted pod still go, because that worker is draining. Rollback: pin the previous fork image. Check: a k3s restart leaves a running turn alive.

## Known defects that the audit saw again

- An archived blocker holds a run without an end, and two held runs stop all dispatch (HOME-2530).
- The broker stored the cost of a turn 1,000 times too low (HOME-2534). [#10580](https://github.com/jomcgi-org/homelab/pull/10580) corrected this on `main` at 10:21Z.
- The architecture page names two causes since 07:57Z: the binding name in A-07 ([v2-architecture.md:221](https://github.com/jomcgi-org/homelab/blob/6f7a1448450bff0373c14a8d8d95e1349669483f/projects/factory/v2-architecture.md#L221)), and the wait of seven days in A-01 ([line 299](https://github.com/jomcgi-org/homelab/blob/6f7a1448450bff0373c14a8d8d95e1349669483f/projects/factory/v2-architecture.md#L299), HOME-2522).

## What failed in seven days

`sum by (workflowType) (increase(workflow_failed[7d]))` at 07:30Z was at least 624 for reviews, 693 for scheduled passes and 14 for work items. One run can have two causes.

| Failure | Runs | State |
| --- | --- | --- |
| Orphan sweep got no answer | 742 | Node outage, 12-19 to 12-23 |
| Review input upload got a 502 | 405 | Storage outage, 12-19 to 12-22 |
| Review slot refused with a 409 | 196 | Fixed on 12-18 |
| Agent pass refused with a 400 | 88 | Fixed in `1508239f95` |

## Controls that held

Each row is a rule for new work.

| Rule | Enforced by |
| --- | --- |
| A workflow change keeps open runs valid (no nondeterminism error in seven days). | [work_item.go:236](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/v2/worker/workflows/work_item.go#L236), [replay_test.go:14-39](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/v2/worker/workflows/replay_test.go#L14-L39) |
| The broker checks signature, issuer, audience, lifetime and subject of each actor. | [verifier.go:319-337](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/broker/actorjwt/verifier.go#L319-L337) |
| A turn has one result. A second one with other content gets a conflict. | [store.go:757-790](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/v2/artifacts/store/store.go#L757-L790) |
| `author-apply` derives commit, tree, ancestry and ref again, with hooks off. | [bundle.go:72-224](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/v2/worker/author/bundle.go#L72-L224) |
| `review-apply` reads the head again before it publishes a verdict. | [activities.go:884-892](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/v2/worker/review/activities.go#L884-L892) |
| Temporal refuses an unlisted identity, namespace or scope. | [auth.go:270-317](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/v2/temporal-server/auth/auth.go#L270-L317) |

## Method and limits

- The audit read the pinned source, live objects, pod logs, Prometheus and Honeycomb. It changed nothing.
- Runs are distinct run IDs in `ERROR Activity error` lines from 2026-12-16 07:00Z to 2026-12-23 07:00Z.
- Prometheus totals are lower bounds, because a restart resets a counter.
- [#10465](https://github.com/jomcgi-org/homelab/pull/10465) (`41c66a47d9`), [#10485](https://github.com/jomcgi-org/homelab/pull/10485) (`9ec67156f0`) and the open [#10522](https://github.com/jomcgi-org/homelab/pull/10522) (`7780b7a712`) do not change these findings, except as A-01 states.
- This page gives no all-clear for a part that it does not name.
