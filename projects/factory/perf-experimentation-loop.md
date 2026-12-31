# Performance experimentation loop

Take a slow or expensive piece of code and put a strict correctness check in front of a benchmark.
Several agents test competing ideas in parallel.
Only changes that pass both gates advance the branch, and independent wins stack onto one commit.
The run opens a normal pull request only when the final branch improves on where it started.

This follows the AWS Doppio pattern: verify first, measure second, and never let the proposer grade its own patch.
Every winning branch still goes through normal code review, CI, and the merge queue.

## How the loop turns ideas into one winning PR

```mermaid
flowchart LR
  C[Contract] --> E[Parallel explorers]
  E <-->|clues and dead ends| E
  E -->|patch| G1["1. Correctness oracle"]
  G1 -->|fail| D[Discard and log]
  G1 -->|pass| G2["2. Paired benchmark"]
  G2 -->|confirmed gain| R[Advance best commit]
  R -->|next wave builds on winner| E
  R -->|if improved| PR[Pull request]
```

1. **Bound the problem.** Each target checks in an `experiment.yaml` listing the editable files, locked checks, and benchmark. The contract sets one metric to improve and guard metrics that cannot regress. Tests listed as immutable, TLA+ specs, and evaluator code stay outside the editable surface.
2. **Branch across competing approaches.** Multiple agents explore in parallel from the current best commit. Each gets the contract and a summary of what earlier trials tried and why they passed or failed.
3. **Share clues and reset on breakthroughs.** Explorers post short notes on a shared `ate-mesh` topic when they hit a dead end or find a hotspot. A coordinator wakes on large verified gains or repeated Gate 1 stalls. It steers peers or resets them onto the new best commit.
4. **Filter on correctness before speed.** Every patch runs Gate 1 inside an isolated sandbox with no external network. A patch that fails any check is discarded before benchmarking. Passing patches run Gate 2, and any candidate that beats the improvement threshold must survive alternating paired A/B runs so host noise cannot move the baseline.
5. **Combine independent wins.** One evaluator grades candidates in order. If another explorer moved the best commit while a patch was in flight, the system reapplies the patch onto the new best commit before grading it. Independent speedups compound on one branch; conflicting edits are rejected and retried on the updated tip.
6. **Ship only real improvements.** When a run meets its target, plateaus, or hits its trial, time, or budget limit, it stops remaining explorers. If the best commit improved on the baseline, it opens one pull request with the trial summary attached; otherwise it opens nothing.

## Example: the Envoy module

The Rust Envoy dynamic module (`libmesh_envoy.so`, now in [`jomcgi-org/ate-mesh`](https://github.com/jomcgi-org/ate-mesh/tree/main/envoy-module)) shows why both gates matter.

- **Goal:** Cut fast-path CPU cost without breaking auth, header handling, concurrency, or stream-cut behavior.
- **Gate 1 (correctness):** Conformance vectors, unit tests, `loom` concurrency tests, and `stream_cut` TLA+ specs checked with `everystate`. Any protocol or concurrency violation discarded the patch before measurement.
- **Why paired A/B mattered:** In the first live run, all four candidate patches passed every Gate 1 check. Against full Envoy loopback `p99` latency (~4.9 ms baseline, 7% to 18% jitter), one trial dipped `-18.6%` on its first run. Three paired A/B runs then rejected it at `+9.0%` median. The run stopped on plateau and opened no PR.
- **Why deterministic measurement won:** Loopback jitter hid microsecond gains in the Rust code. Switching Gate 2 to userspace Valgrind Cachegrind cycle counts (plus wall-clock and allocation guards) gave repeatable numbers inside gVisor without hardware counters:

| Change | Estimated cycles | Wall time (ns) | Allocations |
| --- | --- | --- | --- |
| Baseline (6 runs) | `152189.1` (identical) | `9126` to `9454` | `85.89` (identical) |
| Unused function added | `152330.4` (`+0.09%`) | `9146` | `85.89` |
| Remove per-byte `format!` in `hex()` | `139753.0` (`-8.2%`) | `8534` | `60.89` |
| Batch `getrandom` across 85 requests | `142552.1` (`-6.3%`) | `9252` | `85.89` |

Two limits stay explicit: Valgrind hides CPU SHA extensions (overweighting SHA-256), and candidate code runs inside the benchmark binary.
Normal PR review and CI still check every winning branch for benchmark gaming.

## Two ways to evaluate a target

### Deterministic code and prompt targets (offline)

These runs have zero network access.
All paired A/B runs execute in one turn on one host to minimize drift.

| Target | Gate 1 (correctness) | Gate 2 (goal and guards) |
| --- | --- | --- |
| [`discord/render`](discord/render/experiment.yaml) | Rust unit tests and golden layout checks | Minimize estimated cycles; guard wall time and allocations |
| [`egress-scan`](../home-cluster/platform/substrate/egress-scan/experiment.yaml) | Unit tests and Betterleaks secret corpus parity | Minimize estimated cycles on a 512 KiB request; guard time and allocations |
| [`v2/worker/review`](v2/worker/review/experiment.yaml) | Unit tests and 20-PR prompt retention checks | Minimize prompt tokens per PR; guard bytes and staging allocations |

Planned upstream fork targets (such as [`everystate`](https://github.com/jomcgi-org/everystate)) follow the same shape.
No fork contract or image exists yet; the planned gate compares candidate verdicts, state counts, and counterexamples against Java TLC, then minimizes Cachegrind instructions.

### Live model replay targets

Static checks cannot tell whether a shorter review prompt still catches real bugs.
For [`reviewer/eval`](reviewer/eval/experiment.yaml), evaluation splits into two compartments:

```mermaid
flowchart LR
  C["Candidate code (offline)"] -->|rendered prompts only| R["Image-owned runner"]
  R -->|isolated PR sandboxes| M["Live model via broker"]
  M -->|findings| S["Defect rubric (0 misses)"]
  M -->|real spend| G["Cost per PR (guard: false blocks)"]
```

Candidate code runs offline without access to the rubric or answers and emits only rendered prompts.
The image-owned runner executes the model in isolated per-PR sandboxes and requires zero missed known defects across 14 scored PRs.
It measures real cost per PR directly from the broker with zero added false blocks.
Each A/B arm runs in its own turn so cost stays attributable, and a missed defect during Gate 2 gives no decision.

## Continuous optimization in the background

A standing perf orchestrator scans `experiment.yaml` contracts on `main` and runs one experiment at a time.
It skips areas with active feature delivery runs and backs off after a plateau until the target code changes.
It also pauses a contract if the evaluator image falls out of sync with the repo.
Explorers, coordinators, and offline evaluators hold no GitHub, tracker, or push credentials.

## Planned improvements

Several upgrades are underway, drawing on Brendan Gregg's SREcon26 Europe talk ([Performance Prompts](https://www.brendangregg.com/blog/2026-12-29/performance-prompts.html), [slides](https://www.brendangregg.com/Slides/SREcon2026EU_PerformancePrompts.pdf)):

- **Profile summaries and origin-layer breakdown.** Cachegrind evaluators currently sum output into one number and discard the profile. Returning a compact top-function and hot-line summary lets explorers optimize real hotspots instead of guessing from source. Bucketing cycles across editable code, immutable dependencies, and runtime exposes the Amdahl ceiling before trials hit a saturated surface.
- **Profile-first diagnosis and disjoint assignments.** A short read-only diagnosis turn on the baseline profile can rank candidate ideas with expected speedups and trade-offs. The coordinator can then assign each parallel explorer a disjoint row from trial 1, cutting duplicate work and merge conflicts.
- **Dedicated performance skills.** Versioned Go and Rust skills can encode the Cachegrind cost model and offline compiler checks (escape analysis, disassembly). Explorers can then verify that an optimization actually took effect.
- **Pareto frontier and trial history.** Tracking a small Pareto frontier across primary and guard metrics keeps promising trade-offs alive instead of discarding every non-dominant stepping stone. Staging read-only diffs and failure traces from prior trials lets explorers learn directly from past attempts.
- **Hidden holdout PRs for live replay.** Gating promotion on private holdout PRs prevents prompt changes from overfitting to public rubric fixtures.

## Deeper references

- [RFC 4](../../docs/rfc-004-verification-guided-optimization.md): full design, security invariants, external fork roadmap, and planned slices.
- [v2-architecture.md](v2-architecture.md): Temporal workflows, worker pools, budget pools, known gaps, and cluster operator commands.
- [bazel/tla/README.md](../../bazel/tla/README.md): TLA+ model checking with TLC and `everystate`, plus code-anchor drift checks.
