# Performance experimentation loop

The experimentation loop takes a bounded performance or cost problem, fans out parallel agents across competing hypotheses, and compounds verified wins into one pull request.
Every candidate passes two filters in order.
Gate 1 checks correctness (formal specs, conformance suites, unit tests, or defect rubrics).
Gate 2 measures performance gain and confirms it with paired A/B runs.
Ideas that break an invariant never enter the benchmark, and noisy spikes never advance the baseline.

The design adapts the AWS Doppio pattern to Temporal and `ate-mesh`, and routes only the final verified commit through `PRReviewWorkflow`, `pr-checks`, and the merge queue.
For grant mechanics, `broker-meter` accounting, and full invariants (`OPT-1` through `OPT-6`), see [RFC 4](../../docs/rfc-004-verification-guided-optimization.md) and [v2-architecture.md](v2-architecture.md).

## How parallel search compounds wins

A single agent working serially gets stuck in local optima or wastes turns retrying dead ends.
A naive parallel swarm wastes work when two agents chase the same idea or build on an outdated commit after a peer lands a speedup.

`ExperimentWorkflow` solves both by separating **exploration**, **grading**, and **ratchet state**:

```mermaid
flowchart LR
  P["Problem contract (experiment.yaml)"] --> EW[ExperimentWorkflow]
  EW -->|branch K explorers| E1["Explorer 1: hypothesis A"]
  EW -->|branch K explorers| E2["Explorer 2: hypothesis B"]
  E1 <-->|dead ends and clues| SM["ate-mesh topic"]
  E1 -->|patch| AA["author-apply (path check and rebase)"]
  E2 -->|patch| AA
  AA -->|on best_sha| G1["1. Correctness oracle (TLA+ and tests)"]
  G1 -->|fail: discard and log| EW
  G1 -->|pass| G2["2. Performance gate (paired A/B)"]
  G2 -->|measurements| EW
  EW -->|wake on breakthrough| EO[ExperimentOrchestrator]
  EW -->|best_sha if improved| PR["PRReviewWorkflow and merge queue"]
```

1. **Frame the problem as a contract.** Each target checks in an `experiment.yaml` listing the editable files and locked oracle (specs, tests, benchmarks). The contract also sets one primary metric, guard metrics, and stop bounds (max trials, plateau limit, wall clock, budget cap).
2. **Fan out across hypotheses.** Up to `max_parallel_explorers` resident actors start from `best_sha` with the contract and a bounded summary of prior trials (up to 32 KiB) in `prompt.md`. Default explorers run Codex `gpt-6.3-astra`; contracts can select Claude instead.
3. **Share clues mid-turn, steer on breakthroughs.**
   - **Peer messages:** Explorers publish JSON hints (`dead_end`, `profile_hint`, `invariant_failure`, `hypothesis_claim`) on the experiment's `ate-mesh` topic. A background poller checks the inbox every 5 seconds by default and `PostToolUse` surfaces new messages after tool calls so peers avoid repeating dead ends.
   - **Coordinator steering:** `ExperimentOrchestrator` (`claude-opus-5-6`) wakes when two explorers fail the same Gate 1 check or one explorer hits `max(1, plateau_limit / 2)` consecutive Gate 1 failures. It also wakes on escalations, low explorer budget, or confirmed gains of at least `2 * min_delta_pct`. The coordinator can message siblings to pivot or issue `abort_turn` so a warm actor resets onto `best_sha` in seconds.
4. **Grade through an immutable two-stage oracle.**
   - **Path boundary:** `author-apply` checks every patch in a hook-free bare repository before evaluation starts ([`ValidatePatchPaths`](v2/worker/experiment/paths.go)). Any edit outside `editable_paths` or touching tests listed in `immutable_paths`, `**/*.tla`, `**/specs/**`, `**/INVARIANTS.yaml`, or evaluator code fails with `RejectedImmutableEdit`.
   - **Gate 1 (correctness):** Contract checks run inside isolated namespaces with loopback-only networking ([`isolate.go`](v2/turn-agent/isolate.go)). Every check must pass with complete coverage before Gate 2 starts.
   - **Gate 2 (performance):** A candidate first runs once against `best_metrics`. If it beats `min_delta_pct` without tripping any guard, the controller runs `confirm_runs` alternating pairs (`AB`, `BA`, `AB`, ...) ([`ratchet.go`](v2/worker/experiment/ratchet.go)). The median pair delta and median guards decide whether `best_sha` advances.
5. **Combine independent wins.** One evaluator worker grades candidates in submission order. When Explorer 1 advances `best_sha`, `author-apply` reapplies Explorer 2's in-flight patch onto that new `best_sha` before grading it. Orthogonal wins stack automatically onto one branch; conflicting patches record `rejected_patch` and the explorer retries on the updated tip.
6. **Land one reviewed PR.** A run ends on `target_met`, `plateau`, `max_trials`, `budget`, `wall_clock`, or an operator stop. `ExperimentWorkflow` stops remaining explorers and skips publication if `best_sha` equals `baseline_sha`. When `best_sha` improves on `baseline_sha`, it opens one PR with a bounded summary of `log.jsonl` (up to 32 KiB) in the PR body.

Today the ratchet tracks one `best_sha` at a time.
Planned v1.2 work replaces single-SHA ratcheting with a bounded Pareto frontier (`HOME-2848`) and stages read-only prior trial diffs and failure traces for explorers (`HOME-2847`).

```mermaid
sequenceDiagram
  participant EW as ExperimentWorkflow
  participant E1 as Explorer 1
  participant E2 as Explorer 2
  participant EO as ExperimentOrchestrator
  participant EV as Evaluator (isolated)

  EW->>EV: baseline Gate 1 and confirm_runs
  EW->>E1: base.bundle and prompt.md (log summary)
  EW->>E2: base.bundle and prompt.md (log summary)
  E1->>E2: ate-mesh notify (dead end or profile clue)
  E1->>EW: commit patch (hypothesis A)
  EW->>EV: Gate 1, then Gate 2 paired confirmation
  EV-->>EW: metric.json (measurements)
  EW->>EW: confirm gain, advance best_sha to A
  EW->>EO: wake on breakthrough (>= 2 * min_delta_pct)
  EO->>EW: abort_turn on E2 (reset to A)
  E2->>EW: commit patch (hypothesis B on top of A)
  EW->>EV: Gate 1 and Gate 2 on A + B
  EV-->>EW: metric.json (measurements)
  EW->>EW: confirm gain, advance best_sha to A + B
```

## Worked example: the Envoy module pilot

The Rust Envoy dynamic module (`libmesh_envoy.so`, now in [`jomcgi-org/ate-mesh`](https://github.com/jomcgi-org/ate-mesh/tree/main/envoy-module)) tested both halves of the loop on real infrastructure code.

- **Problem:** Cut fast-path CPU cost across `src/{fast_path,state,headers,grant,control,protocol,lib}.rs` without breaking auth, header handling, concurrency, or stream-cut semantics.
- **Gate 1 (correctness):** `fast_path_conformance.json`, `conformance_test.rs`, `loom` concurrency checks, and `specs/stream_cut/` TLA+ checks run with `everystate`. Any protocol or concurrency violation discarded the patch before measurement.
- **Lesson from the first live run (`HOME-2806-d710619d8916`, 2026-12-29):** Four trials ran on `b43db2af4aa9` with full Envoy loopback `warm_fast_path_p99_us` as Gate 2. Every candidate passed all four Gate 1 checks (`conformance`, `loom`, `envoy`, `stream_cut` TLA+). Baseline `p99` was `[5198, 4854, 4505]` us (median `4854` us). Trial 4 dipped to `3951` us (`-18.6%`) on its single run. Three paired confirmation runs (`5458/5043`, `4842/5279`, `5003/5641`) then rejected it at `+9.0%` median (`discarded_unconfirmed`). The run stopped on `plateau` and opened 0 PRs.

Full Envoy and gVisor loopback jitter (`~5 ms`, `7%` to `18%` variance) drowned out microsecond wins inside `mesh_core`.
Replacing loopback latency with `gate microbench` under Valgrind Cachegrind gave exact userspace repeatability inside gVisor Systrap without hardware performance counters:

```text
fast_path_est_cycles = Ir + 10 * L1_miss + 100 * LL_miss + 10000 * getrandom
```

Wall-clock `fast_path_ns` (median of 201 uninstrumented batches, 5% guard) and `fast_path_allocs` (0% guard) catch regressions outside the Cachegrind model.
Measured on 2026-12-30 inside gVisor `20261207.3` on a BuildBuddy runner:

| Candidate change | `fast_path_est_cycles` | `fast_path_ns` | `fast_path_allocs` |
| --- | --- | --- | --- |
| Unchanged tree (6 runs) | `152189.1` (identical) | `9126` to `9454` | `85.8879` (identical) |
| Unused function added | `152330.4` (`+0.09%`) | `9146` | `85.8879` |
| Remove `format!` per byte in `hex()` | `139753.0` (`-8.2%`) | `8534` | `60.8879` |
| Batch `getrandom` across 85 requests | `142552.1` (`-6.3%`) | `9252` | `85.8879` |

Two caveats stay visible during PR review: Valgrind hides CPU SHA extensions (overweighting SHA-256), and `fast_path_ns` excludes `getrandom` wall time.
Because candidate code runs inside the benchmark process, `PRReviewWorkflow` and `pr-checks` still review every winning branch for gate gaming (`OPT-6`).

## Where the pattern applies today

Two isolated evaluator pools handle deterministic code targets and live LLM targets separately so the code evaluator stays offline.

### Deterministic code and prompt-size targets (`evaluator-v2`)

Runs offline with zero network access, carrying `everystate`, Valgrind 3.28.1, Go/C toolchains, and pinned `/opt/*-oracle` judges ([`seeds/evaluator/BUILD`](v2/seeds/evaluator/BUILD)).
Confirmation runs all alternating A/B pairs inside one actor turn on the same node to suppress host drift.

| Target | Issue | Gate 1 (correctness) | Gate 2 (primary metric and guards) |
| --- | --- | --- | --- |
| [`discord/render`](discord/render/experiment.yaml) | `HOME-2827` | Rust unit tests and golden layout verification | `render_est_cycles` (`min`, 2%); guards `render_ns` (5%), `render_allocs` (0%) |
| [`egress-scan`](../home-cluster/platform/substrate/egress-scan/experiment.yaml) | `HOME-2828` | Four-package unit tests and Betterleaks secret corpus parity | `scan_est_cycles` on a 512 KiB LLM request (`min`, 2%); guards `scan_ns` (5%), `scan_allocs` (0%), `scan_alloc_bytes` (0%) |
| [`v2/worker/review`](v2/worker/review/experiment.yaml) | `HOME-2831` | Package tests and 20-PR prompt-retention replay | `review_prompt_tokens_per_pr` (`min`, 2%); guards `review_prompt_bytes_per_pr` (5%), `review_stage_allocs` (5%) |

### Live model replay targets (`replay-evaluator-v2`)

Static checks cannot prove a shorter review prompt still catches real bugs.
[`reviewer/eval/experiment.yaml`](reviewer/eval/experiment.yaml) (`HOME-2829`, `evaluator.mode: broker_replay`) optimizes prompt staging against real model calls across 14 scored PRs ([`seeds/replay-evaluator/BUILD`](v2/seeds/replay-evaluator/BUILD)):

```mermaid
flowchart LR
  subgraph A["Compartment A: offline, no /var"]
    F["Pinned PR inputs"] --> S["gate stage-live on candidate Go code"]
  end
  subgraph B["Compartment B: image-owned runner"]
    P["prompts.json"] --> R["replay_runner.py"]
    R -->|per-PR sandbox, no MCP| C["claude via factory-broker"]
    C --> SC["score.py and rubrics.json"]
    C -->|settled spend| BM["broker-meter"]
  end
  S --> P
  BM -->|microdollars_per_pr| CTL[ExperimentWorkflow]
  SC -->|control_false_blocks| CTL
```

- **Two-compartment isolation ([`replay.go`](v2/turn-agent/replay.go)).** Candidate Go code runs offline without access to `/var` (answers and fixture data) and writes only `prompts.json`. Image-owned `replay_runner.py` then runs `claude` per PR in an isolated sandbox with no Git history or MCP servers.
- **Defect gate and cost ratchet.** Gate 1 requires zero missed known defects in [`rubrics.json`](reviewer/eval/rubrics.json). Gate 2 runs each arm in its own turn ([`replay.go`](v2/worker/experiment/replay.go)), computes `microdollars_per_pr` directly from settled broker usage, and guards `control_false_blocks` at `0%`. Any timeout, incomplete review, or missed defect in Gate 2 gives no decision.
- **Pinned template status.** The deployed `replay-evaluator-v2-r2` template (`5d2bf6a98`) stages changed files from patches. Commit `88074c84b2` added a pinned Git bundle for cross-file replay; using it requires rolling a new template pin.

### Upstream performance forks (`HOME-2830`, planned)

No contract or fork seed image exists in this repository yet.
The designed [`jomcgi-org/everystate`](https://github.com/jomcgi-org/everystate) pilot checks candidate `everystate` against Java TLC on homelab TLA+ specs and mutant configs.
Verdicts, state counts, violated invariants, and counterexample traces must match.
Designed Gate 2 minimizes Cachegrind instructions on `bench12` with peak RSS as a guard.
The contract, fork seed image, multi-repo selection, and fork push-guard routing are tracked in [RFC 4](../../docs/rfc-004-verification-guided-optimization.md#external-forks) and [docs/forks.md](../../docs/forks.md).

## Running continuously across the repo

`PerfOrchestratorWorkflow` runs as a standing loop (`perf-orchestrator/homelab/HOME`) that discovers `experiment.yaml` contracts on `main` and runs one experiment at a time (`exp/homelab`):

- **No collisions with feature work.** Before starting an experiment, `author-apply` verifies that no open delivery run works in `target_area`. Blocking on live mesh peers is not wired yet ([known gap `HOME-2797`](v2-architecture.md#known-gaps)). `author-apply` also checks that the issue has no hold or human owner, provider quota has headroom, and budget covers the contract.
- **Automatic backoff on saturated targets.** After `plateau` or `target_met`, a contract waits until `target_area` changes on `main`. Consecutive plateaus double the 24-hour cooldown up to 7 days.
- **Stale oracle protection.** A judge returns exit code `70` when immutable files in `/src` differ from its pinned image. On baseline that halts the contract until the evaluator template updates, so outdated images never produce false failures.
- **Zero-credential actors.** Explorers, orchestrators, and offline evaluators hold no GitHub, tracker, or push tokens. Unspent budget returns to `perf-pool` (for scheduled runs) or `factory-pool` (for manual runs).

## Adding a target and operating it

To onboard a new optimization target:

1. Check in `<target_area>/experiment.yaml` matching `experiment_contract_v1` ([`contract.go`](v2/worker/experiment/contract.go)), keeping `editable_paths` narrow and locking tests, specs, build files, and judge assets in `immutable_paths`.
2. Add a test in [`checked_in_test.go`](v2/worker/experiment/checked_in_test.go) confirming the contract parses and rejects edits to any judge, test, or new file.
3. Package the offline judge and pinned inputs into [`v2/seeds/evaluator/BUILD`](v2/seeds/evaluator/BUILD) (or `v2/seeds/replay-evaluator/BUILD` for `broker_replay`), returning exit code `70` on immutable-file mismatch.
4. Roll the updated evaluator template pin.

Operator commands run in an `author-runner` pod with `--config` passed explicitly on every invocation:

```sh
CFG=/etc/factory-v2-worker/config.yaml

# Control the standing perf orchestrator
kubectl exec "$POD" -- worker perf start --config="$CFG" \
  --evaluator-template=evaluator-v2-r6 --replay-evaluator-template=replay-evaluator-v2-r2
kubectl exec "$POD" -- worker perf status --config="$CFG"
kubectl exec "$POD" -- worker perf update --config="$CFG" \
  --by=jomcgi --evaluator-template="$NEW_EVALUATOR_TEMPLATE"
kubectl exec "$POD" -- worker perf steer --config="$CFG" \
  --by=jomcgi --instructions="Run HOME-2828 next" --wake
kubectl exec "$POD" -- worker perf stop --config="$CFG" \
  --by=jomcgi --reason="maintenance"

# Start or control one ExperimentWorkflow directly
git show "$SHA:$CONTRACT" | kubectl exec -i "$POD" -- worker experiment start \
  --config="$CFG" --contract=- --contract-path="$CONTRACT" --baseline-sha="$SHA" \
  --issue-id="$ISSUE_ID" --evaluator-template=evaluator-v2-r6
kubectl exec "$POD" -- worker experiment status --config="$CFG" --issue=HOME-2828
kubectl exec "$POD" -- worker experiment stop --config="$CFG" \
  --issue=HOME-2828 --by=jomcgi --reason="manual stop"
```

- `worker perf start` preserves target holds, plateaus, and any open experiment from the last closed run (`--fresh` resets them).
- `worker perf steer` naming an issue makes its contract eligible again immediately, clearing an operator stop, saturation hold, stale-evaluator hold, or cooldown.
- `worker perf stop` stops only the standing orchestrator; an active `ExperimentWorkflow` keeps running.
- `worker experiment start` requires `--replay-evaluator-template` for `broker_replay` contracts.
- `worker experiment stop` stops the loop and still opens a PR if `best_sha` improved on `baseline_sha`.
