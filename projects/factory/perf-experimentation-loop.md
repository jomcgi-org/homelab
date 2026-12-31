# Performance experimentation loop

`PerfOrchestratorWorkflow` and `ExperimentWorkflow` optimize bounded code surfaces against a binary correctness oracle and a continuous benchmark ratchet.
The design adapts the AWS Doppio pattern to Temporal and `ate-mesh`: formal specs, conformance suites, and unit tests run before measurement, so a faster patch that violates an invariant never enters the ratchet.
Winning commits still go through `PRReviewWorkflow`, `pr-checks`, and the merge queue.

For full invariants and v1.2 design decisions, see [RFC 4](../../docs/rfc-004-verification-guided-optimization.md).
For Temporal topology, turn grants, and worker pools, see [v2-architecture.md](v2-architecture.md).

## Topology and trust boundaries

```mermaid
flowchart LR
  FO[FactoryOrchestratorWorkflow] -->|transfer_budget| PP[(perf-pool)]
  PO[PerfOrchestratorWorkflow] -->|start_experiment| EW[ExperimentWorkflow]
  EW -->|fan out| EX["Explorers (0 creds)"]
  EX <-->|soft notify| M["ate-mesh exp topic"]
  EX -->|patch.bundle| AA[author-apply]
  AA -->|path check| G1["Gate 1: TLA+ and tests"]
  G1 -->|pass| G2["Gate 2: paired bench"]
  G2 -->|median delta| EW
  EW -->|wake| EO["ExperimentOrchestrator (0 creds)"]
  EO -->|abort_turn or hard_stop| AA
  EW -->|best_sha only| PR["PRReviewWorkflow and queue"]
```

| Layer | Owns | Credentials held |
| --- | --- | --- |
| `FactoryOrchestratorWorkflow` | Moves microdollars into `perf-pool` after feature demand | Temporal pod cert |
| `PerfOrchestratorWorkflow` | Picks unsaturated `experiment.yaml` contracts on `main` | Temporal pod cert |
| `ExperimentWorkflow` | Owns `best_sha`, `best_metrics`, `log.jsonl`, stop bounds, and PR handoff | Temporal pod cert |
| `ExperimentOrchestrator` | Parked coordinator on `claude-opus-5-6` that steers or cancels explorers | None |
| Explorers | Parallel resident Systrap actors on `coder-v2-systrap-r4` (`gpt-6.3-astra` default) | None |
| `author-apply` | Validates paths, manifest digests, cancel ownership, and push via `factory-push-guard` | Author App token, tracker key, pod cert |
| `evaluator-v2` | Runs offline Gate 1 and Gate 2 in isolated namespaces (0 or 1 worker) | `factory-artifacts` token only |
| `replay-evaluator-v2` | Runs two-compartment live model replays (0 or 1 worker) | `factory-artifacts` and `factory-broker` tokens |

Three rules hold across every experiment:

- **Zero credentials in actors (`OPT-1`).** Explorers, orchestrators, and offline evaluators hold no GitHub, tracker, push, or meter mutation credentials.
- **Immutable oracle (`OPT-2`).** `author-apply` inspects every candidate `patch.bundle` in a hook-free bare repository before evaluation starts ([`ValidatePatchPaths`](v2/worker/experiment/paths.go)). Any edit outside `editable_paths` or matching `immutable_paths` fails immediately with `RejectedImmutableEdit`. Every contract implicitly protects `**/INVARIANTS.yaml`, `**/specs/**`, `**/*.tla`, `projects/factory/v2/evaluation/**`, `projects/factory/v2/turn-agent/**`, `projects/factory/v2/worker/experiment/**`, and the contract file itself.
- **Controller-owned ratchet (`OPT-4`).** `ExperimentWorkflow` owns `best_sha`, `best_metrics`, and the append-only ledger at `experiments/{exp_id}/log.jsonl` in `factory-artifacts`. No actor has a route to the ledger, and explorers never grade their own patches.

## Trial lifecycle

```mermaid
sequenceDiagram
  participant EW as ExperimentWorkflow
  participant E1 as Explorer 1
  participant SM as ate-mesh (exp topic)
  participant E2 as Explorer 2
  participant EO as ExperimentOrchestrator
  participant EV as evaluator-v2

  EW->>EV: Gate 1 + confirm_runs on baseline_sha
  EW->>E1: stage contract, best_sha, log.jsonl (32 KiB)
  EW->>E2: stage contract, best_sha, log.jsonl (32 KiB)
  E1->>SM: notify dead_end or profile_hint
  SM->>E2: PostToolUse inbox poll (5 s)
  E1->>EW: commit patch.bundle
  EW->>EV: Gate 1 (isolated namespaces, no network)
  EV-->>EW: coverage.json (pass)
  EW->>EV: Gate 2 initial run, then confirm_runs A/B pairs
  EV-->>EW: metric.json (kept, new best_sha)
  EW->>EO: wake on breakthrough (>= 2 * min_delta_pct)
  EO->>EW: cancel_work_item (E2, abort_turn)
  EW->>E2: bump abort_generation, reset onto best_sha
```

1. **Baseline.** Before any explorer starts, the evaluator runs Gate 1 and `confirm_runs` benchmarks on `baseline_sha`. The medians become `baseline_metrics` and the initial `best_metrics`.
2. **Parallel exploration and coordination.** Up to `max_parallel_explorers` resident actors join `{kind: "exp", key: "<HOME-N>"}` on `ate-mesh`.
   - *Horizontal plane (soft hints):* Explorers send compact JSON `notify` payloads (`dead_end`, `profile_hint`, `invariant_failure`, `hypothesis_claim`). `turn-agent` polls the inbox every `explorer_inbox_poll_s` seconds (default `5`) via its `PostToolUse` hook. Peer messages are untrusted data, so one explorer can never cancel another.
   - *Vertical plane (eager cancel):* `ExperimentWorkflow` wakes `ExperimentOrchestrator` on shared-assumption escalations, two consecutive identical Gate 1 failures, confirmed gains of at least `2 * min_delta_pct`, or explorer budget exhaustion. After `author-apply` checks ownership, the parent can emit `cancel_work_item`: `abort_turn` increments `abort_generation` on the grant so the resident `turn-agent` aborts its CLI call and resets onto the new `best_sha` in seconds; `hard_stop` revokes the grant (`403 v2_grant_denied`), deletes the actor, and calls `broker-meter` `Reclaim`.
3. **Stale-base rebasing.** One evaluator worker grades candidates in submission order. If a peer advanced `best_sha` while a candidate was in flight, `author-apply` reapplies the patch onto the new `best_sha`. A conflict ends the trial as `rejected_patch`.
4. **Gate 1 (correctness).** Each command runs in its own process, network (loopback only), mount, and IPC namespaces with zero capabilities ([`isolate.go`](v2/turn-agent/isolate.go)). Every check must exit `0` with complete `coverage.json`. Any failure discards the patch and skips Gate 2. Exit code `70` signals an image-to-tree mismatch (`ExperimentEvaluatorStale`): on baseline it halts the run until `evaluator_template` updates, and on a candidate it records an evaluator fault without blaming the patch.
5. **Gate 2 (ratchet and paired confirmation).** Benchmarks print each metric once as `METRIC name=value`. A candidate first runs once against `best_metrics`. If it improves the primary metric by at least `min_delta_pct` and violates no guard, the controller runs `confirm_runs` alternating pairs (`AB`, `BA`, `AB`, ...) inside one actor turn on the same node ([`ratchet.go`](v2/worker/experiment/ratchet.go)). The median pair delta and median guards decide whether `best_sha` advances. Any crash, timeout, or bad digest gives no decision (`FACT-10`).
6. **Exit and landing.** The loop ends on `target_met`, `plateau`, `max_trials`, `budget` (remaining envelope under `$0.50` default), `wall_clock`, or `operator_stop` (`experiment-stop` signal). Remaining explorers stop, unspent microdollars return to `perf-pool`, and if `best_sha != baseline_sha`, one PR opens with the experiment log summary (up to 32 KiB) attached.

## Worked example: the Envoy module pilot

The Rust Envoy dynamic module (`libmesh_envoy.so`, now in [`jomcgi-org/ate-mesh`](https://github.com/jomcgi-org/ate-mesh/tree/main/envoy-module)) was the first pilot target because it already had both sides of the Doppio oracle.

- **Editable surface:** `src/{fast_path,state,headers,grant,control,protocol,lib}.rs`.
- **Gate 1 (correctness):** `fast_path_conformance.json`, `conformance_test.rs`, `loom` concurrency checks, and `specs/stream_cut/` TLA+ specs verified with `everystate` and TLC. Any stream-cut or protocol mismatch failed Gate 1 immediately.
- **First live run (`HOME-2806-d710619d8916`, 2026-12-29):** Started on `b43db2af4aa9` with full Envoy loopback `warm_fast_path_p99_us` as Gate 2. It ran 4 trials, spent `$6.86` of `$15.00`, reclaimed `$8.14` to `factory-pool`, revoked all 14 turn grants, stopped on `plateau`, and opened 0 PRs.
- **Why paired A/B mattered:** All 4 patches passed every Gate 1 check (`conformance`, `loom`, `envoy`, `stream_cut` TLA+) inside isolated gVisor namespaces. Baseline `warm_fast_path_p99_us` was `[5198, 4854, 4505]` us (median `4854` us). Trial 4 measured `3951` us (`-18.6%`) on its single Gate 2 run, triggered 3 paired confirmation runs (`5458/5043`, `4842/5279`, `5003/5641`), and failed confirmation at `+9.0%` paired median (`discarded_unconfirmed`).

Loopback `p99` inside Envoy and gVisor (`~5 ms`, `7%` to `18%` jitter) hid microsecond gains inside `mesh_core`.
The fix replaced loopback latency with `gate microbench` under Valgrind Cachegrind, which runs in pure userspace inside Systrap without hardware performance counters:

```text
fast_path_est_cycles = Ir + 10 * L1_miss + 100 * LL_miss + 10000 * getrandom
```

Wall-clock `fast_path_ns` (median of 201 uninstrumented batches, 5% guard) and `fast_path_allocs` (0% guard) prevent regressions outside the Cachegrind model.
Measured on 2026-12-30 inside gVisor `20261207.3` on a BuildBuddy runner:

| Candidate change | `fast_path_est_cycles` | `fast_path_ns` | `fast_path_allocs` |
| --- | --- | --- | --- |
| Unchanged tree (6 runs) | `152189.1` (identical) | `9126` to `9454` | `85.8879` (identical) |
| Unused function added | `152330.4` (`+0.09%`) | `9146` | `85.8879` |
| Remove `format!` per byte in `hex()` | `139753.0` (`-8.2%`) | `8534` | `60.8879` |
| Batch `getrandom` across 85 requests | `142552.1` (`-6.3%`) | `9252` | `85.8879` |

Two limits stay visible to reviewers: Valgrind hides CPU SHA extensions (overweighting SHA-256) and `fast_path_ns` excludes `getrandom` wall time.
Because candidate code runs inside the benchmark process, PR review and `pr-checks` catch any gaming of the gate itself (`OPT-6`).

## Evaluator modes and active targets

Two evaluator pools cover deterministic code and live model behavior separately so `evaluator-v2` keeps zero network access.

### Offline deterministic (`evaluator-v2`, seed `evaluator-v2-r6`)

Carries `everystate`, Valgrind 3.28.1, Go/C toolchains, and prebuilt `/opt/*-oracle` layers ([`seeds/evaluator/BUILD`](v2/seeds/evaluator/BUILD)).

| Target | Issue | Gate 1 (correctness) | Gate 2 (metric and guards) |
| --- | --- | --- | --- |
| [`discord/render`](discord/render/experiment.yaml) | `HOME-2827` | Rust unit tests and golden layout verification | `render_est_cycles` (`min`, 2%); guards `render_ns` (5%), `render_allocs` (0%) |
| [`egress-scan`](../home-cluster/platform/substrate/egress-scan/experiment.yaml) | `HOME-2828` | Four-package unit tests and Betterleaks secret corpus parity | `scan_est_cycles` on a 512 KiB LLM request (`min`, 2%); guards `scan_ns` (5%), `scan_allocs` (0%), `scan_alloc_bytes` (0%) |
| [`v2/worker/review`](v2/worker/review/experiment.yaml) | `HOME-2831` | Package tests and 20-PR prompt-retention replay | `review_prompt_tokens_per_pr` (`min`, 2%); guards `review_prompt_bytes_per_pr` (5%), `review_stage_allocs` (5%) |

### Broker-mediated live replay (`replay-evaluator-v2`, seed `replay-evaluator-v2-r2`)

Used by [`reviewer/eval/experiment.yaml`](reviewer/eval/experiment.yaml) (`HOME-2829`, `evaluator.mode: broker_replay`) to optimize review prompts against real model behavior ([`seeds/replay-evaluator/BUILD`](v2/seeds/replay-evaluator/BUILD)).

```mermaid
flowchart LR
  subgraph A["Compartment A: offline, no /var"]
    F["Pinned PR inputs"] --> S["gate stage-live on candidate Go code"]
  end
  subgraph B["Compartment B: image-owned runner"]
    P["prompts.json"] --> R["replay_runner.py"]
    R -->|per-PR sandbox, no MCP| C["claude via factory-broker"]
    C --> SC["score.py and rubrics.json"]
    C -->|settled cost| BM["broker-meter (replay=eval)"]
  end
  S --> P
  BM -->|microdollars_per_pr| CTL[ExperimentWorkflow]
  SC -->|control_false_blocks| CTL
```

- **Compartment split ([`replay.go`](v2/turn-agent/replay.go)).** Candidate code runs offline without access to `/var` (answers and scored Git bundle) and writes only `prompts.json`. Image-owned `replay_runner.py` invokes `claude` in one isolated sandbox per PR with no Git history or MCP servers.
- **Meter-owned metric.** `broker-meter` caps live calls under `replay=eval` (`replay_budget_microdollars`). The controller reads `microdollars_per_pr` directly from settled grant usage; actor output cannot report or alter cost.
- **Gates.** Gate 1 requires zero missed known defects across all 14 scored PRs in [`rubrics.json`](reviewer/eval/rubrics.json). Gate 2 minimizes `microdollars_per_pr` (`min_delta_pct: 5`, `confirm_runs: 1`) with `control_false_blocks` guarded at `0%`. Any timeout, refused call, duplicate finding ID, or unread changed file yields no decision.

### External performance forks (`HOME-2830`)

For upstream tools like [`jomcgi-org/everystate`](https://github.com/jomcgi-org/everystate), Gate 1 compares candidate `everystate` against Java TLC on identical homelab TLA+ specs and mutant configs (requiring identical verdicts, generated and distinct state counts, violated invariants, and counterexample traces), and Gate 2 minimizes Cachegrind instructions on `bench12` with peak RSS as a guard.
Multi-repo selection and fork push-guard routing are follow-on work tracked in [RFC 4](../../docs/rfc-004-verification-guided-optimization.md#external-forks) and [docs/forks.md](../../docs/forks.md).

## Portfolio scheduling (`PerfOrchestratorWorkflow`)

`PerfOrchestratorWorkflow` runs as a singleton (`perf-orchestrator/homelab/HOME`) on the same wait, snapshot, turn, and apply loop as `FactoryOrchestratorWorkflow`:

- **Single active experiment.** Every experiment shares workflow ID `exp/homelab` so two runs never share the single `evaluator-v2` worker.
- **Admission gates (`HOME-2822-1`).** `author-apply` checks every gate in the snapshot and again at start: the issue has no hold, human assignee, or delivery run; no open run or mesh peer works in `target_area`; provider quota has room for the issue priority; `tenant=homelab/factory-pool/perf` holds full `budget_microdollars`.
- **Saturation and backoff.** After `plateau` or `target_met`, a contract waits until `target_area` changes on `main`. Each run also waits 24 hours after the previous run, doubling per consecutive plateau up to 7 days.
- **Explorer selection.** Default explorers run Codex `gpt-6.3-astra` on `coder-v2-systrap-r4`. A contract can set `execution.explorer_cli: claude` (and optional `execution.explorer_model`) for `coder-v2-systrap-claude-r4`. `worker experiment start` flags override contract values.

## Adding a target and operating the loop

To add an optimization target:

1. Check in `<target_area>/experiment.yaml` matching `experiment_contract_v1` ([`contract.go`](v2/worker/experiment/contract.go)). Pin `editable_paths` narrowly and list all tests, specs, build files, and judge assets in `immutable_paths`.
2. Add a unit test in [`checked_in_test.go`](v2/worker/experiment/checked_in_test.go) verifying the contract parses and rejects edits to every judge, test, or new file.
3. Package the offline judge binary and pinned inputs into [`v2/seeds/evaluator/BUILD`](v2/seeds/evaluator/BUILD) (or `v2/seeds/replay-evaluator/BUILD` for `broker_replay`). Return exit code `70` when immutable files in `/src` differ from the pinned image.
4. Roll the new evaluator template pin and update `PerfOrchestratorWorkflow` if already running.

Operator commands live in the `worker` binary inside an `author-runner` pod (`--config=/etc/factory-v2-worker/config.yaml`):

```sh
# Start, inspect, update, steer, or stop the standing perf orchestrator
worker perf start --evaluator-template=evaluator-v2-r6 --replay-evaluator-template=replay-evaluator-v2-r2
worker perf status
worker perf update --by=jomcgi --evaluator-template=evaluator-v2-r7
worker perf steer --by=jomcgi --instructions="Run HOME-2828 next" --wake
worker perf stop --by=jomcgi --reason="maintenance"

# Run or control a single ExperimentWorkflow directly
git show "$SHA:$CONTRACT" | worker experiment start \
  --contract=- --contract-path="$CONTRACT" --baseline-sha="$SHA" \
  --issue-id=<n> --evaluator-template=evaluator-v2-r6
worker experiment status --issue=HOME-2828
worker experiment stop --issue=HOME-2828 --by=jomcgi --reason="manual stop"
```

`worker perf start` carries over target holds, plateaus, and any open experiment from the last closed run; pass `--fresh` to discard them.
`worker experiment stop` ends the loop and still opens a PR if `best_sha` improved on `baseline_sha`.

## Further reading

- [docs/rfc-004-verification-guided-optimization.md](../../docs/rfc-004-verification-guided-optimization.md): formal invariants (`OPT-1` through `OPT-6`) and v1.2 roadmap (read-only trial history `HOME-2847`, bounded Pareto frontier `HOME-2848`, hidden holdout split `HOME-2849`).
- [projects/factory/v2-architecture.md](v2-architecture.md): Temporal namespaces, resident actor park and wake lifecycle, and current known gaps.
- [bazel/tla/README.md](../../bazel/tla/README.md): TLA+ model checking with TLC and `everystate`, plus code-anchor drift tests.
