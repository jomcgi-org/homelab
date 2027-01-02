# Performance experimentation loop

If you hand an agent a benchmark and tell it to make the code faster, it will break edge cases, weaken tests, or chase noise.
I wanted a way to take a real perf problem, fan out a bunch of agents to try different ideas in parallel, keep only the changes that are both correct and actually faster, and combine them into one PR.

The loop borrows the AWS Doppio idea: put a strict correctness check in front of the benchmark, run both in a separate sandbox the agent cannot edit, and only open a PR when the result beats where we started.

## How it works

```mermaid
flowchart LR
  C[experiment.yaml] --> B[Measure baseline]
  B --> P[Rank ideas for parallel explorers]
  P --> E[Parallel explorers]
  E -->|patch| G1["1. Correctness gate"]
  G1 -->|fail| D[Drop]
  G1 -->|pass| G2["2. Paired benchmark"]
  G2 -->|real win| R[Update best commit]
  R -->|rebase next wave| E
  R -->|if faster| PR[PR]
```

Each target has an `experiment.yaml` checked into the repo.
It lists the exact files agents are allowed to touch, the checks that must pass, the metric we care about, and the guard metrics that cannot get worse.
Tests listed as immutable, TLA+ specs, and the evaluator code sit outside the editable paths, so an agent never grades its own patch.

The evaluator measures the starting commit first.
If two or more explorers are about to start, the coordinator reads the code and any baseline profile.
It ranks ideas by how much they might save and what might get worse. Each explorer gets a different idea to try.
That first turn can only assign work. It gets up to ten minutes within the experiment's time limit.
If it fails or times out and there's still time left, the explorers pick their own ideas.

The explorers branch off the current best commit at the same time.
Each gets the contract and a short summary of earlier trials so they do not keep repeating failed ideas.
While they work, they drop notes into a shared `ate-mesh` topic when they hit a dead end or spot something hot.
When one explorer lands a big win or a few get stuck on the same failure, the coordinator wakes up again.
It can give an explorer a new idea without losing the feedback from its last trial.
If a turn crashes before it submits a patch, the explorer still has its assignment when it tries again.

Patches get graded one at a time in an offline sandbox.
Gate 1 runs first: unit tests, conformance suites, TLA+ checks, or defect rubrics depending on the target.
Anything that fails Gate 1 gets dropped without running the benchmark.
Anything that passes runs Gate 2, and if it beats the threshold it still has to win alternating paired A/B runs against the current best commit so noisy machines do not fool the ratchet.

When Explorer A lands a win, in-flight patches from Explorer B get rebased onto that new commit before they are graded.
Independent wins stack onto the same branch; conflicting patches get dropped and retried on the new tip.
When the run hits its goal, plateaus, or runs out of trials or time, it stops the explorers and opens one normal PR if the final commit beat the baseline.
Normal code review, CI, and the merge queue still apply.

## Envoy module example

The first thing I ran this on was the Rust Envoy module (`libmesh_envoy.so`, now in [`jomcgi-org/ate-mesh`](https://github.com/jomcgi-org/ate-mesh/tree/main/envoy-module)).
We wanted lower fast-path CPU without breaking auth, headers, concurrency, or stream-cut behavior.

Gate 1 ran conformance tests, unit tests, `loom` concurrency checks, and `stream_cut` TLA+ specs with `everystate`.
On the first live run, all four patches passed Gate 1.
Gate 2 measured full Envoy loopback `p99` (~4.9 ms baseline, 7% to 18% jitter).
One patch looked 18.6% faster on its first run, then came back `+9.0%` slower across three paired A/B runs.
The loop dropped it, hit plateau, and opened no PR.

Loopback jitter was drowning out microsecond Rust wins, so we switched Gate 2 to Valgrind Cachegrind cycle counts, guarded by wall time and allocations.
Cachegrind runs in userspace inside gVisor without hardware counters and gave identical baselines six runs in a row:

| Change | Estimated cycles | Wall time (ns) | Allocations |
| --- | --- | --- | --- |
| Baseline (6 runs) | `152189.1` (identical) | `9126` to `9454` | `85.89` (identical) |
| Unused function added | `152330.4` (`+0.09%`) | `9146` | `85.89` |
| Remove per-byte `format!` in `hex()` | `139753.0` (`-8.2%`) | `8534` | `60.89` |
| Batch `getrandom` across 85 requests | `142552.1` (`-6.3%`) | `9252` | `85.89` |

Cachegrind hides CPU SHA extensions (so SHA-256 looks heavier than on bare metal), and candidate code runs inside the benchmark binary, so PR review and CI still watch for anyone gaming the benchmark.

## Targets

Offline targets run with no network and run all A/B pairs in one turn on the same host:

| Target | Gate 1 | Gate 2 |
| --- | --- | --- |
| [`discord/render`](discord/render/experiment.yaml) | Rust tests, golden layouts, `oracle` and `kani` | Lower estimated cycles; guard time and allocations |
| [`egress-scan`](../home-cluster/platform/substrate/egress-scan/experiment.yaml) | Unit tests and Betterleaks corpus | Lower estimated cycles on a 512 KiB request; guard time and allocations |
| [`v2/worker/review`](v2/worker/review/experiment.yaml) | Unit tests and 20-PR prompt checks | Lower prompt tokens per PR; guard bytes and allocations |

For Discord, `oracle` compares the candidate with the renderer in the evaluator image.
It checks every Unicode width, seeded strings and layout examples.
`kani` proves equal widths and escaping for the inputs in its harnesses.
With both checks active, explorers may rewrite algorithms or use `unsafe` fast paths.
A token guard blocks common gate-detection patterns before compile, and PR review still checks safety outside those bounds and any subtle build-mode differences.

We also plan to run this on upstream forks like [`everystate`](https://github.com/jomcgi-org/everystate) (no contract or image in this repo yet): check candidate verdicts, state counts, and counterexamples against Java TLC in Gate 1, then cut Cachegrind instructions in Gate 2.

For prompts where static checks are not enough ([`reviewer/eval`](reviewer/eval/experiment.yaml)), evaluation splits into two sandboxes:

```mermaid
flowchart LR
  C["Candidate code (offline)"] -->|prompts only| R["Image runner"]
  R -->|per-PR sandboxes| M["Live model via broker"]
  M -->|findings| S["Defect rubric (0 misses)"]
  M -->|spend| G["Cost per PR (guard: false blocks)"]
```

Candidate code runs offline, never sees the rubric or answers, and only writes out rendered prompts.
The image runner feeds those prompts to the model in isolated per-PR sandboxes across 14 scored PRs, fails the patch if it misses any known bug, and reads the real cost per PR from the broker while guarding false blocks at zero.
Each A/B arm runs in its own turn so we know what each arm cost, and missing a bug in Gate 2 gives no decision.

A standing perf orchestrator scans `experiment.yaml` files on `main` and runs one experiment at a time.
It skips areas with open feature work, backs off after a plateau until the code changes, and pauses if an evaluator image goes stale.
Explorers, coordinators, and offline evaluators hold no GitHub, tracker, or push credentials.

## Where did the cycles go?

A single cycle count tells you whether you won. It doesn't tell you what to try next.
We borrowed a few ideas from Brendan Gregg's SREcon26 Europe talk ([Performance Prompts](https://www.brendangregg.com/blog/2026-12-29/performance-prompts.html), [slides](https://www.brendangregg.com/Slides/SREcon2026EU_PerformancePrompts.pdf)).

The `egress-scan` and `discord/render` gates now pull the hottest functions and lines out of the same Cachegrind run that gives us the score.
The coordinator, the explorers and the winning PR get a breakdown of where the estimated cycles went.
It splits out editable code, the rest of the project, dependencies and the runtime, and shows how much the short list leaves out.

Say the editable functions in the profile account for 8% of the cycles.
Even removing all that work saves at most 8% if everything else stays the same. That's the Amdahl ceiling.
Cutting the work in half saves about 4%.
An editable caller might also be able to skip an expensive library call altogether.
If we can't get a usable profile, we still grade the patch on the contract metrics.

Each explorer also gets a short [performance guide](v2/worker/experiment/skills) picked from the contract.
For Go, it suggests checking escape analysis with `go build -gcflags=-m`.
For Rust, it shows how to check the optimized assembly for a copy you thought you removed.
Prompt experiments get a guide to cutting cost without losing coverage. Other targets get a general guide.

## What's next

- Keep a small Pareto frontier and read-only diffs and traces from past trials instead of throwing away everything that does not beat one single commit.
- Test winning prompt changes on private holdout PRs so they cannot overfit the public rubric.

## References

- [RFC 4](../../docs/rfc-004-verification-guided-optimization.md): full spec, invariants, external forks, and follow-on slices.
- [v2-architecture.md](v2-architecture.md): Temporal workflows, worker pools, budgets, known gaps, and cluster CLI commands.
- [bazel/tla/README.md](../../bazel/tla/README.md): TLA+ checking with TLC and `everystate`, plus code-anchor drift tests.
