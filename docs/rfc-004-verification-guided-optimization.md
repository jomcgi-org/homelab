# RFC 4: Verification-Guided Optimization Loops on Temporal and ate-mesh

Status: Draft v1.2 (decisions locked in [HOME-2806](https://factory-plan.jomcgi.dev/factory/issue/HOME-2806#comment-40974) and [section 9](#9-decisions))
Builds on: [RFC 1: Live Session Mesh](rfc-001-live-session-mesh.md), [RFC 2: Wakeable Self-Parking Agents](rfc-002-wakeable-agents.md), [RFC 3: Value Delivery Orchestration](rfc-003-value-delivery-orchestration.md), [Factory evolution](agents/evolution.md)
Shipped overview: [perf-experimentation-loop.md](../projects/factory/perf-experimentation-loop.md)

## 1. Problem and goals

Factory v2 delivers single-PR work items (`WorkItemWorkflow`) and multi-PR features (`FeatureWorkflow`).
Neither workflow runs open-ended optimization against a measurable objective.

Single-metric optimization loops (the Karpathy `autoresearch` pattern) hill-climb fast through a fixed-budget edit, measure, and Git ratchet cycle.
On infrastructure code, a single performance metric carries a hazard: an agent can beat the benchmark while breaking concurrency, auth, or protocol invariants on edge cases.

Verification-guided optimization (the AWS Doppio pattern) removes that trade-off by putting a binary correctness oracle in front of the performance ratchet.
This repository already maintains both sides of that oracle: TLA+ specs (`projects/factory/v2/worker/specs/`, and [`specs/`](https://github.com/jomcgi-org/ate-mesh/tree/main/specs) of `ate-mesh`), `INVARIANTS.yaml`, shared conformance suites, and isolated benchmark harnesses.

This RFC defines `ExperimentWorkflow`, a Temporal and `ate-mesh` loop that coordinates parallel untrusted explorers under a parent orchestrator, grades every candidate through an isolated two-stage oracle, and hands only verified winning branches to `PRReviewWorkflow`.

### Goals

- Combine a binary correctness gate (formal specs, invariants, conformance, unit tests) with a continuous benchmark ratchet under one Temporal workflow (`ExperimentWorkflow`).
- Run parallel explorer actors on shared `exp:<HOME-N>` topics so peers exchange soft informs mid-turn without repeating dead ends.
- Route failure escalations and breakthroughs to a parent orchestrator that can softly steer siblings or emit `cancel_work_item` to stop obsolete explorers and reclaim budget (`VAL-7`).
- Cap total experiment spend in `broker-meter` under `tenant=homelab/factory-pool/exp=<HOME-N>` (`VAL-3`).
- Isolate the evaluator from the proposer so an explorer can never edit benchmarks, specs, or conformance fixtures, and never grades its own patch.
- Pilot on the Rust Envoy module of `ate-mesh` (`libmesh_envoy.so`), where both the correctness oracle and latency benchmarks exist today.

### Non-goals

- Allowing an optimization loop to push directly to `main` or bypass `PRReviewWorkflow` (`FACT-11`).
- Granting GitHub, tracker, push, or meter mutation credentials to explorer or evaluator actors (`FACT-1`, `FACT-2`, `VAL-2`).
- Replacing `WorkItemWorkflow` or `FeatureWorkflow` for convergent feature delivery.
- Running noisy multi-node cluster soaks inside the tight inner iteration loop (those stay post-merge or scheduled acceptance runs).

## 2. Invariants

Every implementation and deployment must uphold `MESH-1` through `MESH-12`, `FACT-1` through `FACT-12`, `WAKE-1` through `WAKE-6`, `VAL-1` through `VAL-7`, and the six rules below.

| ID | Rule |
| --- | --- |
| `OPT-1` | **Zero credentials in explorers and evaluators:** Explorer, orchestrator, and evaluator actors hold no GitHub, tracker, push, or meter mutation credentials (`FACT-1`, `FACT-2`, `VAL-2`). |
| `OPT-2` | **Immutable oracle boundary:** The evaluator runs in a separate actor from the explorer. `author-apply` checks every candidate `patch.bundle` against the contract's `editable_paths` and rejects any diff touching evaluator code, TLA+ specs, invariants, or conformance fixtures before evaluation starts. |
| `OPT-3` | **Correctness before performance:** Gate 1 (formal verification, invariants, conformance, unit tests) must finish with complete coverage and zero failures before Gate 2 (benchmark measurement) runs. A candidate that fails Gate 1 is discarded and logged. |
| `OPT-4` | **Controller-owned ratchet:** `ExperimentWorkflow` owns `best_sha`, `best_metric`, `baseline_metric`, and the append-only `experiment_log.jsonl` in `factory-artifacts`. Explorers never grade themselves or advance `best_sha`. |
| `OPT-5` | **Asymmetric coordination and eager cancel (`VAL-7`):** Explorers on `exp:<HOME-N>` send only soft `notify` and `ask` messages to peers. Only the parent `ExperimentOrchestrator` may emit `cancel_work_item` (`abort_turn` or `hard_stop`), and `author-apply` verifies experiment ownership before stopping any child or calling `Reclaim`. |
| `OPT-6` | **Standard landing path:** When an experiment finishes with a verified improvement above `min_delta_pct`, `ExperimentWorkflow` hands the single winning commit to the standard PR creation, `PRReviewWorkflow`, `pr-checks`, and merge queue path (`FACT-11`). |

## 3. Architecture and ownership

```mermaid
flowchart LR
  FO["FactoryOrchestrator (budget)"] -->|allocate exp| EW["ExperimentWorkflow (best SHA and ratchet)"]
  EW -->|fan out K| P1["Explorer 1 (0 creds)"]
  EW -->|fan out K| P2["Explorer 2 (0 creds)"]
  P1 <-->|soft inform via ate-mesh exp topic| P2
  P1 -->|patch bundle| GATE["1. Correctness Gate (TLA+ and conformance)"]
  P2 -->|patch bundle| GATE
  GATE -->|fail - discard and log| EW
  GATE -->|pass| BENCH["2. Benchmark Eval (fixed budget)"]
  BENCH -->|metric delta| EW
  EW -->|wake on failure or jump| EO["ExperimentOrchestrator (PurposeCoordinate)"]
  EO -->|cancel_work_item or soft pivot| EW
  EW -->|winning branch only| PR["PRReview and Merge Queue"]
```

Each layer owns one responsibility:

| Layer | Owns | Credentials held |
| --- | --- | --- |
| **itsaplan (`HOME`)** | Experiment issue, `experiment.yaml` link, goal, stop bounds, and operator choices | Tracker DB, S3, OIDC |
| **`ExperimentWorkflow` (Temporal)** | Durable loop state (`best_sha`, `best_metric`, trial counter, plateau breaker), child dispatch, and final PR handoff | Temporal pod certificate |
| **`ExperimentOrchestrator` (`orchestrator` zone)** | Parked manager on `exp:<HOME-N>` that allocates hypotheses, reacts to child failure escalations or breakthroughs, sends soft pivots, and emits `cancel_work_item` or `transfer_budget` intents | None (`VAL-2`, `OPT-1`) |
| **`Explorer` actors (`coder` zone, resident)** | Untrusted Systrap actors (`TURN_AGENT_RESIDENT=true`) that profile, edit `editable_paths`, and submit candidate `patch.bundle` commits | None (`FACT-1`, `OPT-1`) |
| **Immutable Evaluator (isolated actor)** | Runs Gate 1 and Gate 2 against `base.bundle` plus verified `patch.bundle`, emitting `coverage.json` and `metric.json` | None (`OPT-1`, `OPT-2`) |
| **`ate-mesh` and `broker-meter`** | Live peer discovery on `exp:<HOME-N>`, mid-turn `PostToolUse` inbox delivery, wake/park (`RFC 2`), and conserved `exp=` microdollar envelopes (`VAL-3`) | Mesh signing keys, `factory_mesh_meter` DB role |
| **`author-apply`** | Validates `editable_paths`, manifest digests (`FACT-10`), `cancel_work_item` ownership (`VAL-7`), `broker-meter` RPCs, and final push through `factory-push-guard` | Author App token, `factory-coordinator` key, pod certificate |

## 4. Experiment contract

Each optimization run binds a versioned contract file checked into `main` (referenced by path and commit SHA in the parent `HOME` issue).
The explorer reads the contract as read-only input and cannot modify it (`OPT-2`).

```yaml
schema: experiment_contract_v1
issue_key: HOME-XXXX
target_area: projects/session-mesh/envoy-module

editable_paths:
  - projects/session-mesh/envoy-module/src/**
immutable_paths:
  - projects/session-mesh/envoy-module/src/conformance_test.rs
  - projects/session-mesh/control/test/support/fast_path_conformance.json
  - projects/session-mesh/specs/**
  - projects/session-mesh/benchmarks/**

correctness_gate:
  timeout_s: 300
  checks:
    - name: rust_unit_and_conformance
      cmd: "/opt/envoy-oracle/gate unit"
    - name: tla_stream_cut
      cmd: "/opt/envoy-oracle/gate spec"

benchmark_gate:
  timeout_s: 180
  cmd: "/opt/envoy-oracle/gate bench"
  metric: warm_fast_path_p99_us
  direction: min
  min_delta_pct: 5.0
  confirm_runs: 3
  guard_metrics:
    - metric: revocation_cut_p99_ms
      max_regression_pct: 5.0

execution:
  max_parallel_explorers: 3
  max_trials: 24
  plateau_limit: 6
  max_wall_clock_h: 8
  explorer_inbox_poll_s: 5
  budget_microdollars: 25000000
```

### Contract enforcement rules

- **Path allowlist (`OPT-2`):** Before starting Gate 1, `author-apply` inspects `patch.bundle` in a hook-free bare repository. Any path outside `editable_paths` or matching `immutable_paths` fails immediately with `RejectedImmutableEdit` and never starts an evaluator actor.
- **No self-grading (`OPT-3`, `OPT-4`):** The evaluator stages `base.bundle` at `best_sha`, applies the verified diff, runs `correctness_gate` first, and runs `benchmark_gate` only when every Gate 1 check exits 0 with complete `coverage.json`.
- **Statistical hygiene:** Gate 2 runs on a dedicated pinned agent-node evaluator pool with one active benchmark per node to eliminate noisy-neighbor variance. Any candidate that beats `best_metric` by at least `min_delta_pct` on its initial run triggers `confirm_runs` paired A/B checks (alternating baseline and candidate on the same runner) before `ExperimentWorkflow` advances `best_sha`. A candidate that violates any `guard_metrics` bound is discarded.

### Evaluator rules

- **Always immutable:** `INVARIANTS.yaml` files, `specs/` directories, `.tla` files, the evaluator code and the contract file, also when the contract does not list them.
- **Timeouts:** `correctness_gate.timeout_s` bounds all checks together. `benchmark_gate.timeout_s` bounds each run. All pairs of `confirm_runs` run in one actor of at most 55 minutes.
- **Metric output.** The benchmark prints each metric once to stdout, at the end of a line, as `METRIC name=value`. A missing or repeated metric fails the run.
- **Profile.** A benchmark can print one `PROFILE_JSON` line with a `cachegrind_profile_v1` sample. The gate logs a summary failure and the turn agent logs and skips an invalid profile. Only the contract metrics decide the result.
- **Optional fields:** `benchmark_gate.target_value`, `direction` for a guard metric (default `min`), and `evaluator` for a [live replay](#broker-mediated-reviewer-replay).
- **Confirmation:** The median change of the pairs decides. Each guard must also hold in the median.
- **Errors:** A crash, a timeout or a bad digest of an evaluator turn gives no decision, so it never advances `best_sha` (`FACT-10`).
- **Baseline:** The evaluator runs Gate 1 and then `confirm_runs` benchmarks on `baseline_sha` before the first explorer starts. The medians are the first `best_metrics` (`OPT-4`).
- **One queue:** The evaluator pool has one worker, so the workflow evaluates one candidate at a time, in the order of the submissions.
- **Stale candidates:** When a peer moved `best_sha` in the meantime, `author-apply` puts the change on the new `best_sha` and evaluates it there. A change that does not apply gets the decision `rejected_patch`.
- **Environment:** The commands of the gates get a fixed list of variables, without the address or a token of a service. Each command also gets its own process, network, mount and IPC namespaces, without a capability ([`isolate.go`](../projects/factory/v2/turn-agent/isolate.go)). It sees the exported tree at `/src`, an empty `/tmp` and read-only system directories. It reaches neither the runner, the report, the other arm nor the network of the actor.
- **Residual risk:** Candidate code runs inside the test binary and inside the Envoy of the benchmark, so it can fake the result of its own gate. It reaches nothing else. The review of the final pull request and `pr-checks` must catch it (`OPT-6`).
- **Offline judges.** Gate commands have only loopback. The actor can reach `factory-artifacts`. The [evaluator seed](../projects/factory/v2/seeds/evaluator/BUILD) carries the compilers, toolchains, and locked oracle layers (Discord renderer, review, and egress-scan oracles). Pin the image to the baseline. `gate` rejects a tree if its immutable files differ from the image.

## 5. Dual-plane coordination and eager cancellation

For two or more explorers, `ExperimentWorkflow` requests one diagnosis after it measures the baseline.
The orchestrator reads the editable code and any profile, then ranks changes by expected gain and guard risk.
Only `assign_hypothesis` takes effect during diagnosis. The turn has at most ten minutes within the experiment's wall clock limit.
If it fails or times out, the explorers start without assignments while time remains.
`ContinueAsNew` carries `planned`. A run with previous turns also skips diagnosis, even if it predates that field.

```mermaid
sequenceDiagram
  participant E1 as Explorer 1 (coder)
  participant SM as ate-mesh (exp topic)
  participant E2 as Explorer 2 (coder)
  participant EO as ExperimentOrchestrator
  participant AA as author-apply and Temporal

  AA->>EO: Stage the baseline, contract and available profile
  EO->>AA: Assign disjoint hypotheses with assign_hypothesis
  AA->>E1: Start with the first hypothesis
  AA->>E2: Start with the second hypothesis
  E1->>SM: Report a dead end
  SM->>E2: Deliver the hint in the current turn
  E1->>AA: Submit a candidate
  AA->>EO: Report a confirmed gain above the step threshold
  EO->>AA: Assign a new hypothesis and request abort_turn for E2
  AA->>AA: Verify experiment ownership (VAL-7)
  AA->>E2: Abort the turn and stage the new best commit and hypothesis
```

### Horizontal plane (Explorer to Explorer): soft informs only

- Explorers join `{kind: "exp", key: "<HOME-N>"}` alongside `{kind: "area", key: "<target_area>"}`.
- Setting `TURN_AGENT_INBOX_POLL_SEC=5` in the experiment assignment delivers peer `notify` messages through `turn-agent`'s `PostToolUse` hook (`projects/factory/v2/turn-agent/inbox.go`) before the peer's next tool call.
- The turn IDs of an experiment end with `.exp.<HOME-N>` or `.exp.<HOME-N>.explorer.eK`. `broker-meter` reads the envelope from this end: `exp=<HOME-N>` for the orchestrator, and `exp=<HOME-N>/explorer=eK` for an explorer. With `.perf.exp.` in this place, the envelope is in the perf pool.
- Peer messages use compact JSON payloads (`kind: "dead_end" | "profile_hint" | "invariant_failure" | "hypothesis_claim"`).
- `inbox.go` treats peer messages as untrusted data (`messageRules`). A peer can inform another peer to pivot, and can never force a stop or alter its task limits (`VAL-7`, `OPT-5`).

### Vertical plane (Child to Parent to Temporal): informed eager cancellation

- **Wake triggers:** `ExperimentWorkflow` wakes the parked `ExperimentOrchestrator` on three events:
  1. A child commits an `escalation` in its result that names a shared-assumption failure, or two children fail the same Gate 1 check in sequence.
  2. `ExperimentWorkflow` confirms a new `best_sha` whose improvement exceeds a configurable step threshold (default `2 * min_delta_pct`).
  3. A child exhausts its trial budget or hits consecutive Gate 1 failures (`plateau_limit / 2`).
- **Proof of ownership:** The orchestrator commits `experiment_intents_v1`. `author-apply` reads the commit again for each cancel. The grant of the turn must have the `orchestrator` zone and the workflow ID of this experiment, and no person may hold the issue.
- **Parent choices in `PurposeCoordinate`:**
  - **Next turn.** Use `assign_hypothesis` once per explorer per turn. Its `reason` names the target, expected gain and guard risk. An assignment can accompany `abort_turn`. It survives turns without a candidate until the explorer submits one or the orchestrator replaces the assignment.
  - **Current turn.** Send a hint with `ate-mesh` `notify`.
  - **Fast turn reset (`cancel_work_item`, `mode: "abort_turn"`):** Abort the obsolete CLI turn on a resident Systrap explorer while keeping the actor alive. `author-apply` increments `abort_generation` on the active grant in `factory_v2`. `turn-agent`'s heartbeat loop detects the generation bump against its active turn, cancels the child CLI context, runs `stopLeftovers`, re-hydrates `best_sha` plus the latest `experiment_log.jsonl`, and starts a fresh hypothesis in seconds. `ate-mesh` remains 100% untrusted data with zero control privilege in mesh message headers.
  - **Hard stop (`cancel_work_item`, `mode: "hard_stop"`):** Raise the child's stop generation, revoke its `turn_grant` (`factory-broker` immediately returns `403 v2_grant_denied`), delete the actor, and call `broker-meter` `Reclaim` so freed microdollars return to `exp=<HOME-N>` for reallocation (`VAL-3`).

## 6. Durable experiment ledger and stop conditions

Only workers can access the ledger in `factory-artifacts` under `experiments/{exp_id}/`.
`ExperimentWorkflow` appends trials to `log.jsonl`. The store rejects changes to earlier entries.
It keeps the contract, baseline and best commit bundles immutable.
When available, `profile-<sha>.json` stores one sample for the baseline and each kept commit.
Profile writes follow the same `factory-artifacts` retry rules as the trial log.

Each decision adds one JSON line.

```json
{
  "trial": 7,
  "explorer": "exp-HOME-2900-e2",
  "base_sha": "a1b2c3d",
  "candidate_sha": "f4e5d6c",
  "hypothesis": "pack active stream lock shard by route hash",
  "gate1_status": "pass",
  "gate1_failed_check": null,
  "gate2_metric": 142.8,
  "baseline_metric": 188.4,
  "delta_pct": -24.2,
  "decision": "kept",
  "microdollars": 1840000
}
```

### What an explorer can read

The two `turn-agent` steps below run only after the [activation](#activation-of-the-history-files).

```mermaid
flowchart LR
  Git["Verified Git bundle"] -->|diff| Trial["RunTrial"]
  Evaluator["Evaluator actor"] -->|reports and turn output| Trial
  Trial -->|writes diff and sanitized trace, then appends decision| Ledger["Worker-only ledger"]
  Ledger -->|reads logged trials| Stage["StageExplorerInputs"]
  Stage -->|copies history.json before prompt.md| Agent["turn-agent"]
  Agent -->|mounts read-only| Explorer["Explorer CLI"]
```

`RunTrial` writes `patch.diff` and `trace.json` under `experiments/{exp_id}/trials/trial-N/` before it appends trial N to the log.
An evaluator fault produces no decision or history entry.
The workflow receives only the compact decision. The files stay out of Temporal history.

Each explorer request pins the log length for retries.
The prompt has the contract, `best_sha` and one [embedded skill](../projects/factory/v2/worker/experiment/skills). The metric, benchmark command, editable paths and evaluator select Go or Rust Cachegrind guidance, prompt evaluation or general performance guidance.
The profile and trial summary share 32 KiB. The worker shortens the log to keep the explorer prompt within 40 KiB. It keeps winning trials first.
`StageExplorerInputs` selects complete entries from the last 32 logged trials, newest first, until the next entry would exceed 1 MiB of JSON.
It skips older entries that predate the history files.
With an activated seed, `HydrateWorkspace` creates the following files outside the checkout.

| File under `/work/history/trial-N/` | Contents |
| --- | --- |
| `patch.diff` | The verified change against the evaluated base, including any rebase. The worker marks a cut at 128 KiB or a missing verified diff. |
| `outcome.json` | The controller's log entry for trial N. |
| `trace.json` | Check results, timing, benchmark arms, declared metrics and any failed guard. A rejected patch has an empty trace. The limit is 128 KiB. |

An offline check failure can include the last 8 KiB from the first 1 MiB of gate output, with terminal controls removed.
For `broker_replay`, the worker copies only contract names, fixed status and arm values, and numeric or boolean results (`OPT-2`).
It excludes transcripts, raw errors, private check traces and oracle answers. The outcome can name a failed holdout check.
Explorers treat every file as untrusted data.

The CLI gets a read-only bind mount in a private mount namespace.
The resident drops the files before it parks. A message-only wake restores the last request's snapshot.
A new request replaces it.

### Activation of the history files

The worker stages `history.json` as soon as this change deploys, but the pinned explorer seeds ignore it.
Codex on `coder-v2-systrap-r4` is the default explorer. `explorer_cli: claude` selects `coder-v2-systrap-claude-r4`.
Both templates pin `f26e559be` seeds, whose `turn-agent` predates `hydrateHistory`. Explorers on them have no `/work/history/` and use only the log summary in the prompt.

**Activation:** A follow-up change must pin Codex and Claude seeds built from a commit with `hydrateHistory` in new template revisions, `coder-v2-systrap-r5` and `coder-v2-systrap-claude-r5`.
It must also select them as the explorer templates in [`experiment.go`](../projects/factory/v2/worker/workflows/experiment.go).

### Stop conditions

- `ExperimentWorkflow` ends cleanly under four deterministic stop conditions:
  1. **Target met:** `best_metric` reaches an explicit `target_value` in the contract.
  2. **Plateau:** `plateau_limit` consecutive trials produce no kept improvement.
  3. **Budget or trial cap:** `max_trials` reached or `broker-meter` balance for `exp=<HOME-N>` falls below one minimum trial cost. `max_wall_clock_h` also ends the loop.
  4. **Operator stop:** Joe sends the signal `experiment-stop` with the command below, T3 Code or Temporal.
- **Operator command:** `worker experiment start|status|stop|put-holdout` is part of the worker binary ([`experimentctl.go`](../projects/factory/v2/worker/experimentctl.go)), so it runs in a worker pod with the certificate and the configuration of that pod. `start` checks the contract first and refuses while another experiment runs.
- On exit, `ExperimentWorkflow` stops remaining explorers, calls `broker-meter` `Reclaim` for unspent funds, and opens one PR from `best_sha` (if `best_sha != baseline_sha`) with the `experiment_log.jsonl` summary (at most 32 KiB) attached to the PR body for `PRReviewWorkflow` (`OPT-6`).

## 7. First pilot: the Envoy module

The module and its gates moved to [`jomcgi-org/ate-mesh`](https://github.com/jomcgi-org/ate-mesh/tree/main/envoy-module) on 2026-12-30.
The pilot is finished, and its contract is no longer in this repository.
The links in this section go to the last commit that had the files.

The Rust Envoy dynamic module (`libmesh_envoy.so`) was the first pilot target because both gates existed in this repository:

| Part | Existing repository asset | Role in pilot |
| --- | --- | --- |
| Editable surface | `projects/session-mesh/envoy-module/src/{fast_path,state,headers,grant,control,protocol,lib}.rs` | Bounded optimization target |
| Gate 1 (correctness) | [`fast_path_conformance.json`](https://github.com/jomcgi-org/homelab/blob/9f8dcae7fe/projects/session-mesh/control/test/support/fast_path_conformance.json), `src/conformance_test.rs`, [`specs/stream_cut/`](https://github.com/jomcgi-org/homelab/tree/9f8dcae7fe/projects/session-mesh/specs/stream_cut) | Hard binary oracle; any mismatch or spec violation discards the patch |
| Gate 2 (benchmark) | [`microbench.rs`](https://github.com/jomcgi-org/homelab/blob/9f8dcae7fe/projects/session-mesh/envoy-module/evaluator/microbench.rs), and before it `//projects/session-mesh/benchmarks:loopback_test` | Counts the instructions of a warm request in `mesh_core`, and guards its time and its allocations |
| Cost envelope | `tenant=homelab/factory-pool/exp=<HOME-N>` in `broker-meter` | Hard microdollar ceiling |

The contract was [`experiment.yaml`](https://github.com/jomcgi-org/homelab/blob/9f8dcae7fe/projects/session-mesh/envoy-module/experiment.yaml). `gate bench` ran `loopback_test`, but no contract used it.

### Live pilot result (`HOME-2806-d710619d8916`)

The first live run started on `b43db2af4aa9` (`2026-12-29`) and stopped cleanly on `plateau` after 4 trials (`$6.86` spent of `$15.00`, `$8.14` reclaimed to `factory-pool`, all 14 turn grants revoked, 0 PRs opened):

- **Baseline (3 runs):** `warm_fast_path_p99_us` = `[5198, 4854, 4505]` us (median `4854` us); `warm_cookie_path_p99_us` = `[5507, 5187, 4998]` us (median `5187` us).
- **Trials 1 to 4:** Every explorer patch compiled and passed all 4 Gate 1 checks (`conformance`, `loom`, `envoy`, `stream_cut` TLA+) in isolated gVisor namespaces (`HOME-2806-7`).
- **Paired A/B hygiene:** Trial 4 dipped to `3951` us (`-18.6%`) on its single Gate 2 run, triggered 3 paired A/B confirmation runs (`5458/5043`, `4842/5279`, `5003/5641`), and was rejected as `discarded_unconfirmed` (`+9.0%` paired median).
- **Lesson:** Full Envoy+gVisor loopback `p99` (`~5 ms`, `+-7%` to `18%` jitter) drowns out single-digit microsecond gains inside `libmesh_envoy.so`. The gate below replaces it.

### Instruction-count gate (Slice 4b)

`gate microbench` builds an immutable benchmark against the `mesh_core` of the candidate. Cachegrind needs no hardware counter, so it works in Systrap, also in the namespaces of `isolate.go`.

| Metric | Role | Source |
| --- | --- | --- |
| `fast_path_est_cycles` | Primary, `min_delta_pct: 2` | Cachegrind: instructions + 10 for each L1 miss + 100 for each LL miss + 10,000 for each `getrandom` |
| `fast_path_ns` | Guard, 5% | Median of 201 batches without Valgrind |
| `fast_path_allocs` | Guard, 0% | The allocator of the benchmark |
| `fast_path_ir`, `fast_path_alloc_bytes` | Information | As above |

Measured on 2026-12-30 with the evaluator image in gVisor `20261207.3`, the release of the evaluator pool, on a BuildBuddy runner. The evaluator pool itself has not run it yet.

| Tree | `fast_path_est_cycles` | `fast_path_ns` | `fast_path_allocs` |
| --- | --- | --- | --- |
| Unchanged, 6 runs | 152189.1 in each run | 9126 to 9454 | 85.8879 in each run |
| One more function that nothing calls | 152330.4 (+0.09%) | 9146 | 85.8879 |
| `hex()` without `format!` for each byte | 139753.0 (-8.2%) | 8534 | 60.8879 |
| `getrandom` for 85 requests together | 142552.1 (-6.3%) | 9252 | 85.8879 |

- **Scope:** The benchmark calls `mesh_core` as `lib.rs` does. A change of `lib.rs` alone does not move a metric. A change that breaks these calls fails the `conformance` check of Gate 1.
- **Limits of the model:** Valgrind shows no SHA extension of the CPU, so SHA-256 weighs too much. `fast_path_ns` does not contain the time of `getrandom`.
- **Slice 4c:** `evaluator-v2-r2` pins the `065bec999` seed with Valgrind 3.28.1 and `gate microbench`. The `gate` binary in `evaluator-v2-r1` had no `microbench` command.

### Second target: review replay (`HOME-2831`, Slice 1)

The contract is [`experiment.yaml`](../projects/factory/v2/worker/review/experiment.yaml) of the review package. Its [evaluator](../projects/factory/v2/worker/review/evaluator/gate) has no network, no broker credential and no model call.

| Part | Asset | Role |
| --- | --- | --- |
| Editable surface | `prompt.go`, `rules.go`, `basis.go`, `feedback.go`, `goal_prompt.go` | What the service stages for a review turn |
| Corpus | `evaluator/corpus/`: 20 public pull requests, three with an added attack | Fixed input, with the verdict, gate and digests that each must give |
| Gate 1 `unit` | The tests of the package | Each test that CI knows must pass |
| Gate 1 `replay` | [`replay_eval.go`](../projects/factory/v2/worker/review/evaluator/replay_eval.go) | 0 false accepts, complete quoting, no name of the pull request, and no lost file, diff line, rule, comment or prior finding |
| Gate 2 `bench` | The same program | `review_prompt_tokens_per_pr` decides. `review_prompt_bytes_per_pr` and `review_stage_allocs` guard it at 5% |

- **Baseline on 2026-12-30:** 10837.05 tokens, 28803.55 bytes and 2661 allocations for each pull request, the same in each run. The tokens come from a fixed rule, not from the tokenizer of a model.
- **Build:** `/opt/factory-eval` has the Go compiler and the archives of all dependencies. A gate compiles the whole package of the candidate in a few seconds.
- **Limit:** Gate 1 shows that a prompt keeps its content and its named instructions. It does not show that a model reviews as well with it, which broker-mediated reviewer replay ([HOME-2829](https://factory-plan.jomcgi.dev/factory/issue/HOME-2829), Slice 2 of [HOME-2831](https://factory-plan.jomcgi.dev/factory/issue/HOME-2831)) measures.
- **Activation:** `evaluator-v2-r7` pins the `53cd6ed8c` seed with `/opt/egress-scan-oracle`, `/opt/factory-eval`, and `/opt/discord-render-oracle` (including Cachegrind profile summaries from `HOME-2894`).

### Follow-on targets after the pilot

Two other homelab contracts use the offline evaluator.

| Target | Gate 1 | Gate 2 |
| --- | --- | --- |
| [`discord/render`](../projects/factory/discord/render/) ([HOME-2827](https://factory-plan.jomcgi.dev/factory/issue/HOME-2827)) | Unit tests and golden layouts | Cachegrind estimated cycles with time and allocation guards |
| [`egress-scan`](../projects/home-cluster/platform/substrate/egress-scan/) ([HOME-2828](https://factory-plan.jomcgi.dev/factory/issue/HOME-2828)) | Unit tests, zero misses on the secret corpus and the verdicts of the Betterleaks library | Cachegrind estimated cycles of a 512 KiB payload with time and allocation guards |

Other candidates remain in scope.

- [gVisor](forks.md) must pass live isolation and `kcmp` checks before we measure private PSS and `Fork()` latency.
- `projects/capacity-forecast` and `projects/stars-forecast` must pass schema and contract tests before we measure holdout error.

#### External forks

[HOME-2830](https://factory-plan.jomcgi.dev/factory/issue/HOME-2830) uses [jomcgi-org/everystate](https://github.com/jomcgi-org/everystate) as the first [upstream-first performance fork](forks.md#upstream-first-performance-forks).
On 2026-12-30, the fork matched [upstream `main`](https://github.com/mattzcarey/everystate/commit/fa358130f6278257a5e29f9367006aecb8e8f2f8).
CI still fetches [upstream `v0.4.14`](../bazel/tla/repositories.bzl).

[`PerfOrchestratorWorkflow`](../projects/factory/v2/worker/workflows/perf_orchestrator.go) manages one repository per run.
[`StartPerfExperiment`](../projects/factory/v2/worker/author/perf_orchestrator.go) passes the repository, base ref and baseline SHA to the runner.
[`ExperimentWorkflow`](../projects/factory/v2/worker/workflows/experiment.go) uses that repository in `open` and `publish`.

| Current limit | Follow-on work |
| --- | --- |
| [`perfStart`](../projects/factory/v2/worker/perfctl.go) fixes the binding to `homelab`, project to `HOME` and source to `jomcgi-org/homelab` on `main`. [`experimentStart`](../projects/factory/v2/worker/perf_wiring.go) keys the workflow by binding. | Keep one active experiment. Let the orchestrator select a reviewed repository, base ref and evaluator template. Key contract history by repository and path. |
| In `author-apply`, [`discoverContracts`](../projects/factory/v2/worker/author/perf_orchestrator.go) reads `experiment.yaml` files from one base tree. [`BuildBaseBundle`](../projects/factory/v2/worker/author/bundle.go) uses `BaseRepoDir` if set, else GitHub. [`ConnectorToken`](../projects/factory/broker/github/minter.go) requires a binding. [Deployment values](../projects/factory/deploy/values.yaml) list only homelab. | Put the contract on a fork branch based on upstream. Bind the fork for publication. For reads, select its mirror or request its own installation token. Keep tokens out of actors. |
| [`DefaultPushGuardURL`](../projects/factory/v2/worker/author/types.go) points to homelab. In `factory-push-guard`, [`servesRoute`](../projects/factory/push-guard/receiver/http.go) accepts only the homelab routes. [`upstream`](../projects/factory/push-guard/receiver/main.go) fixes the GitHub destination. | Allowlist the fork with its own [bare repository](../projects/factory/push-guard/image/seed-repository.sh), route and destination. Reject mismatches. Keep the hook and branch checks. Submit only the reviewed patch upstream, without the pilot contract. |
| [`RunEvaluatorTurn`](../projects/factory/v2/worker/experiment_wiring.go) takes a template but fixes the pool to [`EvaluatorPool`](../projects/factory/v2/worker/experiment/patch.go) (`evaluator-v2`). The [seed](../projects/factory/v2/seeds/evaluator/BUILD) packages the homelab oracles (Discord renderer, review, and egress-scan). | Pin a seed image per fork with the Rust toolchain, vendored crates, conformance tools and fixtures, homelab specs, JRE and `tla2tools.jar`. Build the candidate offline. |

- **Gate 1.** Run the pinned [conformance gates](https://github.com/mattzcarey/everystate/blob/fa358130f6278257a5e29f9367006aecb8e8f2f8/CONFORMANCE.md). The [CI tests](../bazel/tla/defs.bzl) check each verdict separately. Run the candidate `everystate` and Java TLC on identical homelab specs and mutant configs with one worker each. Require identical verdicts, generated and distinct state counts, violated invariants and counterexample state sequences. Reject incomplete runs.
- **Gate 2.** Compare release builds of the baseline and candidate on the fixed [`bench12` models](https://github.com/mattzcarey/everystate/blob/fa358130f6278257a5e29f9367006aecb8e8f2f8/BENCHMARK.md#how-to-reproduce). Minimize Cachegrind instructions with peak RSS as a guard. Confirm each win with paired runs.

#### Broker-mediated reviewer replay

The [live contract](../projects/factory/reviewer/eval/experiment.yaml) selects `broker_replay` ([HOME-2829](https://factory-plan.jomcgi.dev/factory/issue/HOME-2829), [HOME-2849](https://factory-plan.jomcgi.dev/factory/issue/HOME-2849)).
The public [cases](../projects/factory/reviewer/eval/cases.json) are the visible development split. Explorers can read their answers.
Reject a winning patch that encodes those answers.

The live contract opens the five Go prompt files of the [offline contract](../projects/factory/v2/worker/review/experiment.yaml) and two patterns under `projects/factory/v2/worker/review/`.
Use `skills/*.md` for instructions that apply to selected paths. Use `precheck_*.go` for deterministic checks and their registration.
The loaders `skill.go` and `precheck.go`, all `*_test.go` files and both evaluator directories stay immutable.
An immutable match wins.

Only the replay evaluator can receive the private package, and only in Gate 1.

```mermaid
flowchart LR
  Store["Garage via factory-artifacts"] -->|internal read| Controller["author-apply"]
  Controller -->|Gate 1 only| Private["Verified holdout.tar"]
  subgraph A["Candidate sandbox without network or /var"]
    Visible["Visible fixtures"] -->|both gates| Dev["gate stage-live"]
    Hidden["Private fixtures without answers"] -->|last in Gate 1| Test["gate stage-holdout"]
  end
  subgraph B["Evaluator image"]
    Runner["replay_runner.py"] -->|one tree and diff| Reviewer["Claude sandbox without MCP"]
    Reviewer -->|findings| Scorer["score.py"]
  end
  Private -->|copy fixtures| Hidden
  Private -->|private bundle and scoring data| Runner
  Dev -->|prompts.json| Runner
  Test -->|prompts.json| Runner
  Reviewer -->|inference| Broker["factory-broker"]
  Broker -->|charge| Meter["broker-meter"]
  Meter -->|settled visible arm cost| Controller
  Scorer -->|gate result or visible metrics| Controller
  style Private stroke-width:3px
  style Test stroke-width:3px
```

- **Access.** The replay evaluator reaches only `factory-artifacts` and `factory-broker` (`HOME-2829-1`). The offline evaluator stays offline (`HOME-2806-7`).
  [Turn-agent](../projects/factory/v2/turn-agent/holdout.go) verifies the digest and unpacks the package under `/var/lib/review-replay-oracle/holdout`.
  The reviewer sees one workspace without history, other fixtures, answers or reports (`HOME-2829-2`).
- **Pin.** Before funding, `OpenExperiment` reads `/internal/v1/experiments/replay-holdout/NAME.tar` and stores its SHA-256 in the experiment ledger.
  A missing package stops the experiment. Gate 1 alone gets `holdout.tar`, `holdout_sha256` and `holdout_max_prs`.
- **Gate 1.** The baseline and each candidate run the unit tests and `stage-live`. With `evaluator.holdout`, the final check runs `stage-holdout`.
  Each defect needs a blocking finding that matches its rubric (`HOME-2829-4`). The private check also enforces the package's false-block limit.
  A failure discards the candidate before measurement. This applies to the rebased commit and the full branch from an archive parent (`HOME-2849-2`).
  Only the failed check name reaches explorers and the orchestrator (`HOME-2849-1`).
- **Gate 2.** Each arm and each confirmation runs in a separate turn on the 14 visible PRs.
  The controller divides settled spend by 14 for `microdollars_per_pr` (`HOME-2829-3`). False blocks on visible controls must not increase.
- **Incomplete replay.** A timeout, refused call, invalid report, duplicate finding ID or unread changed file gives no decision (`FACT-10`).
  An unsettled charge or a missed defect in Gate 2 also gives no decision.

[Joe chose](https://factory-plan.jomcgi.dev/factory/issue/HOME-2829#comment-42152) to keep the escape key `8973-home-1089` and replay the first commit of #9056 (`8fd5b002c4` on `main`).
It added `--publish` and egress to Garage on port 3900. The reviewer can read the unchanged [Garage ingress policy](../projects/home-cluster/platform/garage/resources/network-policy.yaml). The next commit added the required pod label.
The image timestamp defect `8973-home-1518` stays on #8973.

##### Limits and activation

The live contract names `review-v1` and sets `max_prs: 8`. A package can use at most 64 MiB.
Gate 1 has 2,400 seconds. Each benchmark arm has 900 seconds.
The `replay=eval` account caps all reviews at 10 million of the experiment's 15 million microdollars.
Before a trial, the controller estimates two visible runs plus `max_prs` private reviews at the best visible cost per PR.
The broker enforces the cap during confirmation too. One confirmation pair can still give a noisy result.
Repeated failures can reveal information about a fixed split. Use a new name for each replacement and update the contract.

The private check is staged off until an operator supplies the package and selects a compatible template.

1. In a clone with the private commits, build the package from private cases, rubrics and package metadata.
   Keep both paths outside the checkout. Include a defect and a control, with at most eight distinct PRs and no public heads.

   ```sh
   python3 projects/factory/reviewer/eval/make_holdout.py "$PRIVATE_DIR" "$PRIVATE_DIR/holdout.tar"
   ```

2. Store the package through the `author-apply` pod. Its [service account](../projects/factory/chart/templates/v2-artifacts.yaml) can call `/internal/v1`.
   The command checks the archive and prints only the name, byte count and SHA-256. The object cannot change.

   ```sh
   kubectl -n factory exec -i deployment/author-apply -c worker -- \
     /usr/local/bin/worker experiment put-holdout --name review-v1 --file - \
     < "$PRIVATE_DIR/holdout.tar"
   ```

3. Have CI build the [replay seed](../projects/factory/v2/seeds/replay-evaluator/BUILD) from the baseline with both staging commands and the public bundle.
   Pin its digest in a new [template](../projects/home-cluster/platform/substrate/gvisor-fork/factory-v2-provision/replay-evaluator-v2.yaml) through GitOps.
   Update the matching [provisioner JSON](../projects/home-cluster/platform/substrate/gvisor-fork/factory-v2-provision/replay-evaluator-v2.json). Keep the package out of the image.
4. Set `REPLAY_TEMPLATE` to the new template name and `OPERATOR` to your GitHub login.
   Select the template for the next experiment in `PerfOrchestratorWorkflow`.

   ```sh
   kubectl -n factory exec deployment/author-runner -c worker -- \
     /usr/local/bin/worker perf update --config=/etc/factory-v2-worker/config.yaml \
     --by="$OPERATOR" --replay-evaluator-template="$REPLAY_TEMPLATE"
   ```

## 8. Phased rollout

Slice 1 delivers value directly to RFC 3 (`FeatureWorkflow`) before any experiment code ships.

| Slice | Depends on | Scope | Exit gate |
| --- | --- | --- | --- |
| **1. Eager child cancellation (`VAL-7`)** | RFC 3 Slice 3 (`HOME-2796`), RFC 2 Slice 3 (`HOME-2784`) | Add `cancel_work_item` (`hard_stop` and `abort_turn`) to `projects/factory/v2/worker/author/intents.go` and `FeatureWorkflow`; add `abort_generation` to `factory_v2.turn_grant` and detect it in resident `turn-agent`'s heartbeat loop (`resident.go`) without widening `ate-mesh` trust. | Tests and live pilot prove a parent orchestrator cancels an invalidated child, `factory-broker` denies further calls with `403` on `hard_stop`, `abort_turn` resets a resident actor via `abort_generation`, `broker-meter` reclaims unspent funds, and same-level peers cannot trigger cancellation. |
| **2. Two-stage immutable evaluator** | Slice 1 | Implement `editable_paths` / `immutable_paths` diff validation in `author-apply`, a dedicated pinned single-benchmark evaluator pool on agent nodes, isolated Gate 1 then Gate 2 runner, `metric.json` schema, and paired A/B `confirm_runs`. | Unit and integration tests prove edits to `immutable_paths` fail before evaluation, Gate 1 failure skips Gate 2, and noisy single-run spikes fail confirmation on the pinned pool. |
| **3. `ExperimentWorkflow` and `exp:` mesh wiring** | Slice 2, RFC 3 Slice 4 (`HOME-2797`) | Add `ExperimentWorkflow` in Temporal, `exp:<HOME-N>` topic wiring, `exp=` accounts in `broker-meter`, `experiment_log.jsonl` persistence in `factory-artifacts`, and `ExperimentOrchestrator` wake triggers. | Replay test runs a synthetic optimization fixture with 2 parallel explorers, demonstrates a mid-turn soft pivot, a parent-authorized `abort_turn`, plateau termination, budget `Reclaim`, and PR creation from `best_sha`. |
| **4. `envoy-module` pilot and replay eval suite** | Slice 3 | Run the first live experiment on the Envoy module ([section 7](#7-first-pilot-the-envoy-module)), then add the Factory PR replay suite contract. | Pilot completes within its microdollar cap, passes `PRReviewWorkflow` and `pr-checks` if a winner emerges, and publishes a full `experiment_log.jsonl` audit trail. |

## 9. Decisions

Recorded on [HOME-2806](https://factory-plan.jomcgi.dev/factory/issue/HOME-2806#comment-40974) on 2026-12-29:

1. **`abort_generation` grant signal for `abort_turn`:** `author-apply` increments `abort_generation` on the active grant in `factory_v2`, and resident `turn-agent`'s heartbeat loop detects the mismatch, cancels the active CLI context, and runs `stopLeftovers`. `ate-mesh` stays 100% untrusted data with zero privilege in mesh message headers.
2. **Dedicated pinned evaluator pool for Gate 2:** Gate 2 benchmarks run on a dedicated pinned agent-node evaluator pool (one active benchmark per node) with paired A/B alternation against the baseline to suppress noisy-neighbor variance on microsecond loopback benchmarks.

Recorded on [HOME-2822](https://factory-plan.jomcgi.dev/factory/issue/HOME-2822#comment-41681) on 2026-12-30:

3. **Three-tier orchestrator split (`PerfOrchestrator`):** Keep `FactoryOrchestrator` thin (interface with Joe, priorities, conserved budget split between features and perf), keep `FeatureOrchestrator` focused on functional delivery, and add a standing `PerfOrchestrator` that owns `tenant=homelab/factory-pool/perf`, picks unsaturated `experiment.yaml` targets outside busy feature areas, runs one `ExperimentWorkflow` at a time on `evaluator-v2`, and steers explorers mid-run.
4. **Deterministic instruction-count gates (Doppio pattern):** Use pure-userspace Cachegrind instruction and estimated-cycle counts (paired with wall-clock and allocation guards) as the default reusable evaluator pattern for CPU-bound optimization contracts inside gVisor Systrap.

Recorded on [HOME-2831](https://factory-plan.jomcgi.dev/factory/issue/HOME-2831#comment-42121) on 2026-12-30:

5. **Review replay in two slices:** Slice 1 is an offline deterministic oracle in `evaluator-v2`, without network or `factory-broker` credentials, which keeps `HOME-2806-7`. Slice 2 uses a [live model and two splits](#broker-mediated-reviewer-replay).

Recorded on 2026-12-30 for v1.2 follow-on slices:

6. [Joe chose read-only trial history](https://factory-plan.jomcgi.dev/factory/issue/HOME-2847#comment-42320) for explorers. [Section 6](#what-an-explorer-can-read) defines the files and the replay boundary.
7. **Bounded controller-owned Pareto archive ([HOME-2848](https://factory-plan.jomcgi.dev/factory/issue/HOME-2848#comment-42322)):** Replace single-SHA greedy ratcheting with a bounded Pareto frontier (`K=4`) over primary and guard metrics inside `ExperimentWorkflow` (`OPT-4`). Let `ExperimentOrchestrator` assign frontier parent SHAs to explorers while landing only the best guard-compliant commit (`OPT-6`).
8. [Joe chose modular skills and a hidden split](https://factory-plan.jomcgi.dev/factory/issue/HOME-2849#comment-42324) for `broker_replay`. The [live contract](#broker-mediated-reviewer-replay) keeps the loaders fixed and requires both splits before promotion.

Recorded on 2026-12-31:

9. **[Cachegrind attribution](https://factory-plan.jomcgi.dev/factory/issue/HOME-2894#comment-42602).** Show costs by origin in both actor prompts and the winning PR. Report the Amdahl ceiling for direct savings in editable code if other costs stay fixed.
10. **[Initial diagnosis and explorer skills](https://factory-plan.jomcgi.dev/factory/issue/HOME-2895#comment-42605).** Give parallel explorers distinct hypotheses before launch. Use `assign_hypothesis` to redirect later turns. Embed the performance skills in the worker.
