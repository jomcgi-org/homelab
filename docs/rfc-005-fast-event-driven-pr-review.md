# RFC 5: Event-Driven PR Review, Hot Resident Reviewers, and Trusted CI Attestation

Status: Draft v1.0
Builds on: [RFC 1: Live Session Mesh](rfc-001-live-session-mesh.md), [RFC 2: Wakeable Self-Parking Agents](rfc-002-wakeable-agents.md), [RFC 3: Value Delivery Orchestration](rfc-003-value-delivery-orchestration.md), [Factory v2 architecture](../projects/factory/v2-architecture.md)

## 1. Problem and goals

Pull request iteration is slow for both factory coders and local T3 threads. Four bottlenecks in the current design add minutes of non-LLM wait time and waste tokens on every round:

1. **Duplicate and serial CI:** `PRReviewWorkflow` waits for `pr-checks` to pass before starting a review turn (`waitsForChecks` in [`pr_review.go`](../projects/factory/v2/worker/workflows/pr_review.go)). GitHub then runs `pr-checks` a second time on `merge_group`. The v2 reviewer reads no output from `pr-checks` (`RegressionEvidence` is unset).
2. **Cold reviewer turns on every head:** `reviewer-v2` runs ephemeral KVM fork actors that cannot suspend or resume. Every follow-up head boots a fresh Claude session with a cold prompt cache and forces `FACT-10` to re-read every non-removed file in the PR.
3. **No lightweight feedback path:** Neither a factory coder nor a local T3 thread can check a proposed fix or clarify intent with the reviewer without pushing a commit and waiting on CI.
4. **Hot-path polling:** `WorkItemWorkflow` polls GitHub delivery state every 30 seconds ([`work_item.go`](../projects/factory/v2/worker/workflows/work_item.go)), `AwaitTurnCommit` polls every 2 seconds ([`activities.go`](../projects/factory/v2/worker/activities/activities.go)), and `AcquireReviewSlot` polls every 2 seconds ([`review_admission.go`](../projects/factory/v2/worker/activities/review_admission.go)).

This RFC defines a minimal, event-driven review loop built from three primitives: a trusted CI attestation (`candidate_ci_v1`), a hot resident reviewer per PR on `session-mesh`, and event wakeups across Temporal and `factory-artifacts`.

### Goals

- Keep the mental model simple: two symmetric trusted caches (`candidate_ci_v1` and `candidate_review_v1`), one hot parked reviewer per PR, event-driven wakeups, and one merge gate.
- Short-circuit `pr-checks` on `pull_request` when the trusted in-cluster ATE runner already verified the exact commit, while keeping `merge_group` `pr-checks` authoritative.
- Keep `reviewer-v2-systrap` warm (`minReplicas >= 1`) with an in-memory suspend grace window (`grace_ms`), and retire the non-suspendable KVM `reviewer-v2` pool.
- Preserve full `FACT-10` guarantees on follow-up heads through resumed reviewer sessions and delta file coverage.
- Let authors and reviewers use free-form `session-mesh` `ask` and `reply` messages to clarify intent or sanity-check proposed diffs without rigid choreography. Better models naturally spend fewer rounds and need no custom workflow protocol.
- Replace the three hot-path polling loops with event wakeups, keeping slow timers only as a recovery net.

### Non-goals

- Allowing an untrusted coder, reviewer, or local prompt to self-attest CI results (`FACT-1`, `FACT-2`).
- Allowing `session-mesh` chat messages to clear `factory review` or weaken `FACT-11` human gates (`VAL-6`).
- Skipping full `pr-checks` on `merge_group` before code merges to `main`.
- Prescribing multi-tier model routing or rigid round-by-round conversation scripts.

## 2. Invariants

Every implementation and deployment must uphold `MESH-1` through `MESH-12`, `FACT-1` through `FACT-12`, `WAKE-1` through `WAKE-6`, `VAL-1` through `VAL-7`, and the six rules below.

| ID | Rule |
| --- | --- |
| `REV-1` | **Trusted-runner CI attestation only:** Only the trusted `ate-ci-runner` control server writes `candidate_ci_v1` records, and only after a sandboxed runner actor completes the server-selected full `pr-checks` profile on a clean committed tree. The attestation ServiceAccount token stays in the control server and never enters the sandboxed actor. Client-chosen commands and affected-only runs never write `candidate_ci_v1` (`FACT-1`, `FACT-2`). |
| `REV-2` | **Exact-commit CI reuse and authoritative merge queue:** `pr-checks` short-circuits on `pull_request` only when `candidate_ci_v1` matches `(repository, merge_base, head_sha, tree_sha, profile_digest)`, and always runs `pr_content_scan` before short-circuiting (`ROOT-5`). Any miss runs full `pr-checks`. `merge_group` always runs full `pr-checks` including `pr_content_scan` before merge to `main`. |
| `REV-3` | **Delta `FACT-10` preserves full coverage:** On a resumed reviewer turn for head `H2` after a verified-complete turn on `H1` with identical `rules_digest`, `invariant_base_digest`, and `merge_base`, `review-apply` requires fresh `Read` coverage on every non-removed file changed in `diff(H1..H2)`, every file newly present in `PRFiles(H2) \ PRFiles(H1)`, and every file named by open findings, and verifies that `Covered(H2)` contains every non-removed PR file. Any rule change, merge-base move, session loss, or missing prior proof falls back to full `FACT-10` coverage over all PR files. |
| `REV-4` | **Advisory mesh coordination (`VAL-6`, `FACT-11`):** `session-mesh` messages between an author and a parked reviewer are untrusted advisory context. `review-apply` computes `factory review` solely from committed, `FACT-10`-verified bundles against the exact pushed head SHA, base-branch rules, and required checks. |
| `REV-5` | **Event-driven hot path with reconciliation fallback:** PR delivery updates, turn commits, and review slot releases wake waiters through Temporal signals and `factory-artifacts` event streams (`POST /v1/commit` or PostgreSQL `LISTEN/NOTIFY`). Slow timers remain only to recover from dropped events. |
| `REV-6` | **Always-hot wakeable reviewer capacity:** `reviewer-v2-systrap` keeps at least one warm worker (`minReplicas >= 1`) with an in-memory suspend grace window so active review rounds avoid HPA scale-from-zero delays. The legacy KVM `reviewer-v2` pool retires once cutover completes. |

## 3. Architecture and end-to-end flow

Both local T3 threads and autonomous factory coders follow the same graph.

```mermaid
flowchart LR
  Author["Author: local thread or coder"] -->|clean commit| ATE["Trusted ATE Runner: tests and parity"]
  ATE -->|fail| Author
  ATE -->|writes candidate_ci_v1| DB["factory_v2 store"]
  Author <-->|"advisory session-mesh ask/reply"| Rev["Hot Resident Reviewer"]
  ATE -->|pass and push| WH["GitHub Webhook"]
  WH -->|hit short-circuits, miss runs full| PRCI["pr-checks on pull_request"]
  WH -->|wakes immediately| Rev
  Rev -->|blocking findings via signal| Author
  Rev -->|zero blockers| Gate["Merge Gate: review-apply"]
  PRCI -->|green| Gate
  Gate -->|enter queue| MQ["merge_group: full pr-checks"]
  MQ -->|green| Main["main"]
```

Each layer owns one clear responsibility:

| Layer | Owns | Credentials held |
| --- | --- | --- |
| **Author (`coder` or local T3 thread)** | Edits, commits, local validation calls to the shared ATE runner, and optional advisory questions to the parked reviewer | Factory coders hold none (`FACT-1`). Local threads use operator session access |
| **Trusted ATE Runner control server (`ate-ci-runner`)** | Selects the fixed full `pr-checks` profile, dispatches runs to isolated sandbox actors, verifies clean `(head_sha, tree_sha)` exit status, and writes `candidate_ci_v1` | Projected ServiceAccount token for `factory-artifacts` (never mounted into runner actors) |
| **Sandboxed ATE Runner actor** | Executes candidate build, tests, ratchets, and parity scripts inside an isolated gVisor sandbox against NativeLink RBE | NativeLink endpoint only; zero `factory-artifacts` write credentials (`FACT-1`, `REV-1`) |
| **`factory-artifacts` (`factory_v2`)** | Stores `candidate_ci_v1`, `candidate_review_v1`, turn grants, review admission slots, and event-driven commit and slot-release notifications | Bucket keys, `factory_v2_artifacts` DB login |
| **Hot Resident Reviewer (`reviewer-v2-systrap`)** | One parked Claude actor per PR with warm prompt cache, `grace_ms` RAM retention, and `session-mesh` peer presence | None (`FACT-1`, `FACT-2`) |
| **`factory-github-receiver` and Temporal** | Delivers GitHub webhooks immediately to both `PRReviewWorkflow` and `WorkItemWorkflow` | Webhook HMAC secret, Temporal pod certificate |
| **`review-apply`** | Verifies `FACT-10` (full or delta), exact-head `FACT-11` gates, `candidate_ci_v1`, and `candidate_review_v1`; publishes `factory review` | Reviewer App token via `factory-review-broker`, pod certificate |

## 4. Trusted CI attestation (`candidate_ci_v1`)

As built, the control server of `REV-1` is `factory-ci-attester` in this repository. It selects the profile, holds the write token and drives a stock `ate-ci-runner` session server, which holds none. [Factory v2 architecture](../projects/factory/v2-architecture.md#candidate_ci_v1) describes it.

`candidate_ci_v1` mirrors [`candidate_review_v1`](../projects/factory/v2-architecture.md#prreviewworkflow-and-candidate_review_v1) for CI verification.

### Schema and key

The in-cluster `ate-ci-runner` server writes one immutable row to `factory_v2.candidate_ci` when a clean committed revision passes the complete `pr-checks` profile:

```json
{
  "schema": "candidate_ci_v1",
  "repository": "jomcgi-org/homelab",
  "merge_base": "<40-char sha>",
  "head_sha": "<40-char sha>",
  "tree_sha": "<40-char sha>",
  "profile_digest": "<sha256 of pr-checks profile and flags>",
  "runner_image_digest": "<seed image digest>",
  "passed_at": "2026-12-30T09:00:00Z",
  "expires_at": "2026-12-31T09:00:00Z"
}
```

- **Profile parity and server-owned selection (`REV-1`):** `profile_digest` hashes the Bazel test flags, tag filters, excluded target list, parity gate script digests, and `ratchets.sh` digest. Any change to `.github/workflows/pr-checks.yml` or a ratchet script changes `profile_digest` and forces a fresh run. The `ate-ci-runner` control server selects the fixed full `pr-checks` profile itself; client-chosen commands (`ate-ci-runner exec`) and affected-only runs validate locally and never write `candidate_ci_v1`.
- **Clean commit requirement:** Dirty worktree runs verify changes locally for the author and never write a `candidate_ci_v1` row. Only a run against a clean commit whose `HEAD` and tree match `(head_sha, tree_sha)` writes an attestation.
- **Credential isolation (`REV-1`):** The ServiceAccount token for `POST /internal/v1/ci-attestations` stays in the `ate-ci-runner` control server and never enters the sandboxed runner actor that executes candidate code. `factory-artifacts` rejects actor JWTs with `403`.

### How `pr-checks` and `PRReviewWorkflow` consume it

1. **On `pull_request` (`pr-checks.yml`):** Before starting Bazel, the in-cluster `homelab-bazel-fork` runner always runs `pr_content_scan` (Git and Python only, roughly 1 second, preserving `ROOT-5`) and queries `factory-artifacts` (using a scoped read-only lookup route wired in Slice 3) for `(repository, merge_base, head_sha, tree_sha, profile_digest)`.
   - **Hit:** The job logs the attestation ID and exits `0` in roughly 2 seconds.
   - **Miss:** The job runs full `pr-checks` normally. Renovate PRs, GitHub UI edits, and unverified pushes fall back to full CI with zero special cases.
2. **In `PRReviewWorkflow` (`PrepareReview`):** `review-apply` checks `candidate_ci_v1` directly in `factory_v2`. If a valid attestation exists for the pushed head, `PRReviewWorkflow` starts the review turn immediately without waiting for GitHub Actions to schedule the `pull_request` job.
3. **On `merge_group`:** `merge_group` always runs full `pr-checks`, including `pr_content_scan` (`REV-2`, `ROOT-5`), on the temporary queue commit. Because `ate-ci-runner` uses the exact same test flags and in-cluster NativeLink RBE ([`bazel/ARCHITECTURE.md`](../bazel/ARCHITECTURE.md)), almost every Bazel action hits the warm Action Cache.
4. **Factory coders (`HOME-2512`):** `author-apply` submits the coder's verified `patch.bundle` to the same shared `ate-ci-runner` before pre-push review. This eliminates `ci-format-bot` head-SHA drift and stops autonomous factory PRs from spending review tokens on broken code.

## 5. Hot resident reviewer, suspend grace, and delta `FACT-10`

### Pool consolidation (`REV-6`)

[The Systrap pool](../projects/home-cluster/platform/substrate/gvisor-fork/reviewer-v2-systrap-pool.yaml) keeps one warm worker and scales to four. After the resident review on [PR #11292](https://github.com/jomcgi-org/homelab/pull/11292), pre-push reviews and Codex fallback share this pool with resident reviewers. The provision Job retires the KVM templates.

The reviewer `turn-agent` requests `grace_ms: 120000` (2 minutes, the ceiling enforced by [`config.ex`](../projects/session-mesh/control/lib/mesh/config.ex)) on `park`. The mesh keeps `parkedTtlS: 86400` (24 hours) for the `reviewer` zone in [`projects/session-mesh/deploy/application.yaml`](../projects/session-mesh/deploy/application.yaml).

### Resident reviewer lifecycle

One parked reviewer actor serves a PR across rounds, reusing the resident actor protocol from [`resident_actor.go`](../projects/factory/v2/worker/workflows/resident_actor.go):

```mermaid
stateDiagram-v2
  [*] --> Active: round 1 full FACT-10
  Active --> WarmGrace: turn committed, stays in RAM 2 min
  WarmGrace --> Active: session-mesh ask or new head in under 1 s
  WarmGrace --> Suspended: grace_ms elapsed, snapshot to S3
  Suspended --> Active: ResumeActor wake in 2 to 5 s
  WarmGrace --> [*]: PR closed or merged
  Suspended --> [*]: PR closed, merged, or 24 h TTL
```

- **In-grace wake path (required in Slice 2):** Today `awaitWake` in [`resident.go`](../projects/factory/v2/turn-agent/resident.go) sleeps until `grace_ms` plus `parkMargin` (15 s) before checking for new work, and `AwaitTurnCommit` calls `ResumeActor` only after the actor reaches `SUSPENDED`. Raising `grace_ms` to `120000` without an in-grace wake path would stall arrivals by up to 135 s. Slice 2 therefore updates `awaitWake` to listen on both the `session-mesh` inbox and the `factory-artifacts` request wait stream during `WarmGrace`, handling incoming asks or new heads immediately and cancelling the pending suspend timer, while `AwaitTurnCommit` delivers requests without waiting for `SUSPENDED`.
- **Free-form `session-mesh` Q&A (`REV-4`):** While in `WarmGrace` or `Suspended`, the reviewer stays discoverable on `{kind: "pr", key: "<owner>/<repo>#<num>"}` and `{kind: "task", key: "HOME-N"}`. A factory coder or local T3 thread (`ate_message_actor`) can send an `ask` with a clarifying question or a short unified diff to check whether a proposed fix resolves an open finding. No custom `propose_fix` RPC is needed. The prompt cache stays warm, the exchange takes seconds with zero CI runs, and `review-apply` ignores chat when computing verdicts.
- **Better models scale naturally:** Capable models skip unnecessary chat on straightforward fixes and use `session-mesh` only when an edge case or intent question actually saves a full round.

### Delta `FACT-10` coverage (`REV-3`)

On head `H2` following a verified-complete review on `H1`:

1. `review-apply` checks four preconditions:
   - `H1` has a verified `complete` coverage record stored in `factory_v2`.
   - `rules_digest(H2) == rules_digest(H1)` and `invariant_base_digest(H2) == invariant_base_digest(H1)`.
   - `merge_base(H2) == merge_base(H1)` (a rebase onto a newer `main` can change a file's PR diff without changing its bytes between `H1` and `H2`, so a moved merge base always falls back to full `FACT-10`).
   - The reviewer turn resumes the `H1` resident actor (or its archived `cli_state.jsonl.gz` session).
2. When all four hold, `StageReviewInputs` stages `diff(H1..H2)` alongside any files newly present in `PRFiles(H2) \ PRFiles(H1)` and prior open findings. `review-apply` computes the required `Read` set as:

   `RequiredReads(H2) = NonRemovedChangedFiles(diff(H1..H2)) union NonRemoved(PRFiles(H2) \ PRFiles(H1)) union FilesNamedByOpenFindings(H1)`

   The resulting coverage set is:

   `Covered(H2) = (Covered(H1) \ Changed(H1..H2)) union Read(H2)`

   `review-apply` accepts delta coverage only when `NonRemoved(PRFiles(H2)) subseteq Covered(H2)` holds.

3. If any precondition fails (base rules moved, merge base moved, actor crashed and session was not archived, or GitHub cannot compare `H1..H2`), `review-apply` falls back automatically to full `FACT-10` coverage over all PR files.

## 6. Event-driven wakeups (`REV-5`)

Three polling loops sit on the review and delivery hot path today. Replacing them with event wakeups removes idle wait time while keeping slow fallback timers so a dropped event never stalls a workflow.

```mermaid
sequenceDiagram
  participant GH as GitHub
  participant RCV as github-receiver
  participant PRW as PRReviewWorkflow
  participant WIW as WorkItemWorkflow
  participant ART as factory-artifacts
  participant REV as Resident Reviewer

  GH->>RCV: pull_request or merge_group webhook
  RCV->>PRW: SignalPRHeadUpdated
  RCV->>WIW: SignalWorkItemDeliveryEvent
  PRW->>ART: AcquireReviewSlot wait stream
  ART-->>PRW: instant wakeup on slot release
  PRW->>REV: stage delta and ResumeActor
  REV->>ART: POST /v1/commit
  ART-->>PRW: instant wakeup on commit event
  PRW->>GH: publish factory review check
  PRW->>WIW: SignalWorkItemDeliveryEvent
```

| Current poller | Current interval | Event-driven wakeup | Fallback timer |
| --- | --- | --- | --- |
| `WorkItemWorkflow` delivery loop ([`work_item.go:37`](../projects/factory/v2/worker/workflows/work_item.go)) | 30 s | `factory-github-receiver` forwards PR, check, and `merge_group` webhooks to `SignalWorkItemDeliveryEvent` for active `factory/home-*` branches; `PRReviewWorkflow` signals `WorkItemWorkflow` immediately after publishing a verdict | 5 min |
| `AwaitTurnCommit` ([`activities.go:41`](../projects/factory/v2/worker/activities/activities.go)) | 2 s | `factory-artifacts` serves `GET /internal/v1/grants/{turn_id}/wait` (SSE or long-poll) woken immediately by `POST /v1/commit` via PostgreSQL `LISTEN/NOTIFY` | 15 s actor liveness check |
| `AcquireReviewSlot` ([`review_admission.go:19`](../projects/factory/v2/worker/activities/review_admission.go)) | 2 s | `factory-artifacts` wakes the next queued waiter on `ReleaseReviewSlot` via PostgreSQL `LISTEN/NOTIFY` | 15 s lease-expiry sweep |

## 7. Expected non-LLM latency budget

Excluding LLM inference time, the changes reduce per-iteration wait time from minutes to seconds:

| Loop | Today | Target | Main driver |
| --- | --- | --- | --- |
| Advisory fix check or Q&A (`session-mesh`) | Unavailable | Under 1 s in `WarmGrace`, 2 to 5 s from `Suspended` | Hot resident reviewer on `reviewer-v2-systrap` |
| Shared ATE runner check (`CI_TEST_BACKEND=ate ci`) | 6 to 25 s (local only) | 6 to 25 s (local and factory coders) | Warm Bazel JVM and NativeLink RBE |
| Push to verdict (round 1, attested commit) | 2 to 5 min (up to 33 min cold) | 4 to 10 s | `candidate_ci_v1` hit, event wakeups, hot reviewer |
| Follow-up push to verdict (round 2+) | 2 to 5 min | 3 to 8 s | Parked reviewer wake and delta `FACT-10` |
| Pre-push `candidate_review_v1` hit after push | 2 to 5 min | 2 to 4 s (0 LLM time) | `candidate_ci_v1` plus `candidate_review_v1` |
| Final `merge_group` `pr-checks` | Runs twice (PR and queue) | Runs once, 30 to 90 s warm | NativeLink Action Cache pre-warmed by ATE runner |

## 8. Phased rollout

Each slice is independently deployable and reversible.

| Slice | Depends on | Scope | Exit gate |
| --- | --- | --- | --- |
| **1. Event-driven wakeups (`REV-5`)** | None | Add PostgreSQL `LISTEN/NOTIFY` wait endpoints in `factory-artifacts` for turn commits and review slot release; update `AwaitTurnCommit` and `AcquireReviewSlot`; wire `factory-github-receiver` and `PRReviewWorkflow` to signal `WorkItemWorkflow` (`SignalWorkItemDeliveryEvent`). | Integration tests prove under-100 ms wakeup on commit and slot release, fallback timer recovery when notifications drop, and zero regression in `WorkItemWorkflow` replay tests. |
| **2. Hot resident reviewer and delta `FACT-10` (`REV-3`, `REV-4`, `REV-6`)** | Slice 1 | Set `reviewer-v2-systrap` to `minReplicas: 1` and pass `grace_ms: 120000` on reviewer `park`; add an in-grace wake path to `turn-agent` (`resident.go`) and `AwaitTurnCommit` so asks and new heads wake immediately during `WarmGrace`; wire resident actor lifecycle and `cli_state.jsonl.gz` fallback in `PRReviewWorkflow`; implement delta `FACT-10` verification in `review-apply`; retire KVM `reviewer-v2` pool after live burn-in. | Live PR proves round 1 full coverage, under-1 s `session-mesh` Q&A during `WarmGrace`, round 2 delta `FACT-10` verification, and automatic fallback to full `FACT-10` when base rules or merge base change. |
| **3. Trusted CI attestation (`REV-1`, `REV-2`)** | Slice 1 | Add `factory_v2.candidate_ci` table and ServiceAccount-fenced write/read routes in `factory-artifacts`; keep the write token in the `ate-ci-runner` control server (outside runner actors) and write `candidate_ci_v1` only on server-selected full-profile runs of clean commits; enable `pr_content_scan` on `merge_group` and before `pull_request` short-circuit in `.github/workflows/pr-checks.yml`; add `candidate_ci_v1` lookup in `pr-checks.yml` and `PrepareReview`. | Tests prove actor JWTs get `403` on write, client-chosen commands and affected-only runs never write `candidate_ci_v1`, `profile_digest` changes invalidate hits, Renovate misses fall back to full `pr-checks`, and `pr_content_scan` always runs on both `pull_request` and `merge_group`. |
| **4. Shared ATE runner for factory coders (`HOME-2512`)** | Slice 2, Slice 3 | Have `author-apply` run the shared `ate-ci-runner` (format, ratchets, tests, parity) before pre-push review; pass `PriorFindings` and `TrustedComments` into round 2+ pre-push review so `candidate_review_v1` hits on every round. | Factory work item runs format and tests before pre-push review, populates both `candidate_ci_v1` and `candidate_review_v1`, and lands with zero `ci-format-bot` invalidation. |

## 9. Risks and rollback

| Risk | Mitigation | Rollback lever |
| --- | --- | --- |
| Stale `profile_digest` lets a mismatched `candidate_ci_v1` short-circuit `pull_request` | Hash `.github/workflows/pr-checks.yml` flags, ratchets, and parity script digests into `profile_digest`; run `pr_content_scan` unconditionally on `pull_request` before short-circuit and on `merge_group`; `merge_group` always runs full `pr-checks` | Set `CANDIDATE_CI_ENABLED=false` in `pr-checks.yml` or chart values to run full `pr-checks` on every `pull_request` |
| Resident reviewer session accumulates stale context across many rounds | `review-apply` enforces delta `FACT-10` and prior-finding accounting on every head; reset actor on base-rule changes, after two failed turns, or at the request cap (matching [`resident_actor.go`](../projects/factory/v2/worker/workflows/resident_actor.go)) | Set `v2.review.residentEnabled=false` in `projects/factory/deploy/values.yaml` to revert to single-turn actors |
| Dropped webhook or PostgreSQL `NOTIFY` leaves a workflow idle | Keep 5-minute delivery fallback timer, 15-second commit/slot liveness fallback, and 10-minute `github-reconcile` pass | Revert worker chart pin; fallback timers already preserve liveness |
| High concurrent PR burst exceeds warm Systrap capacity | `reviewer-v2-systrap` HPA scales from `minReplicas: 1` up to `maxReplicas: 4` with `stabilizationWindowSeconds: 0` on scale-up | Raise `minReplicas` or `maxReplicas` in [`reviewer-v2-systrap-pool.yaml`](../projects/home-cluster/platform/substrate/gvisor-fork/reviewer-v2-systrap-pool.yaml) |

<!-- live smoke test: RFC 5 trusted CI attestation verification (throwaway commit) -->
