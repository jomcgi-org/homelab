# RFC 6: Generalized Experiment Orchestration for Perf, Fuzz, and Fault Loops

Status: Draft v1.0 (decisions recorded in [HOME-2935](https://factory-plan.jomcgi.dev/factory/issue/HOME-2935#comment-42954) and [section 9](#9-decisions-and-open-questions))
Builds on: [RFC 1: Live Session Mesh](rfc-001-live-session-mesh.md), [RFC 2: Wakeable Self-Parking Agents](rfc-002-wakeable-agents.md), [RFC 3: Value Delivery Orchestration](rfc-003-value-delivery-orchestration.md), [RFC 4: Verification-Guided Optimization Loops](rfc-004-verification-guided-optimization.md), [Factory v2 architecture](../projects/factory/v2-architecture.md), [Upstream forks](forks.md)

## 1. Problem and goals

RFC 4 shipped `ExperimentWorkflow` and `PerfOrchestratorWorkflow` for verification-guided performance optimization ([perf-experimentation-loop.md](../projects/factory/perf-experimentation-loop.md)). Four gaps limit how much risk that loop catches and which work it can run:

1. **Performance-only contract assumptions:** `PerfOrchestratorWorkflow` and `ExperimentWorkflow` assume every contract edits production code to reduce a performance metric and discards any Gate 1 failure.
2. **Untested branches inside `editable_paths`:** Checked-in `experiment.yaml` contracts have no mutation audit on their editable files. An explorer can cut Cachegrind cycles by breaking an untested branch while Gate 1 passes.
3. **Static replay coverage on state machines:** More than half of the entries in [`projects/state-machines.json`](../projects/state-machines.json) have `simulation: null`, and the rest replay fixed TLA+ counterexample traces. Fixed traces miss fault interleavings that seeded random schedules reach.
4. **Duplicated orchestration if split by type:** Building separate standing orchestrators for performance, fuzzing, and fault simulation would duplicate Temporal scheduling, elastic `broker-meter` pacing, busy-area locking, plateau backoff, and `ate-mesh` peer coordination.

Two external designs complete this loop without adding new runtime dependencies:

- **Turbofan (`jrogers/turbofan`):** diff-scoped mutation checks (`cargo-mutants`), single-threaded seeded deterministic simulation (`SIM_SEED`) with swarm fault toggles, and golden compatibility fixtures across releases.
- **Ephyra (`datadog-labs/ephyra`):** inductive agentic property-based testing. Production code and properties stay immutable while coding agents rewrite structured input generators from coverage feedback to reach deep code paths, shrinking any failure to a replay seed (`fuzz`, `target`, `perf_fuzz`).

This RFC generalizes `PerfOrchestratorWorkflow`, `ExperimentWorkflow`, and `experiment_contract_v1` into one config-driven experiment loop supporting `perf`, `fuzz`, and `fault` modes, backed by a Rust verification toolkit that works across every language and project in the homelab.

### Goals

- Run `perf`, `fuzz` (Ephyra-style inductive property testing and `perf_fuzz`), and `fault` (Turbofan-style seeded fault simulation) through one standing orchestrator and one contract schema.
- Audit `editable_paths` of `experiment.yaml` contracts with mutation checks so Gate 1 blind spots surface during review and before live runs (`HOME-2933`).
- Support a two-outcome evaluator for `fuzz` and `fault` contracts: ratchet stronger generators and simulators into a PR when invariants hold, or file a keyed `HOME` bug issue with a deterministic replay seed when a valid harness breaks an invariant on unmodified `main`.
- Build or adopt reusable verification engines in Rust while keeping the target boundary language-agnostic (CLI, loopback network proxy, JSON histories, and coverage profiles).
- Apply the same loop to existing Go, Python, Rust, and TypeScript services, third-party upstream-first forks, and greenfield Rust services inside offline gVisor Systrap sandboxes.

### Non-goals

- Adopting Turbofan as a cluster runtime dependency (it is pre-1.0, untested in production, and targets microsecond in-memory Raft workloads).
- Running live multi-node cluster chaos inside the tight inner experiment loop.
- Letting explorers file issues directly, edit production code during `fuzz` or `fault` runs, or bypass `PRReviewWorkflow` (`FACT-1`, `FACT-11`, `OPT-6`).
- Relying on `ptrace`-heavy deterministic containers (such as `Hermit` or `rr`) or hardware PMU counters inside gVisor Systrap.

## 2. Invariants

Every implementation and deployment must uphold `MESH-1` through `MESH-12`, `FACT-1` through `FACT-12`, `WAKE-1` through `WAKE-6`, `VAL-1` through `VAL-7`, `OPT-1` through `OPT-6`, and the six rules below.

| ID | Rule |
| --- | --- |
| `HOME-2935-1` | **Mode-enforced immutable oracle (`OPT-1`, `OPT-2`):** Explorers, orchestrators, and offline evaluators hold zero GitHub, tracker, push, or meter mutation credentials. In `fuzz` and `fault` modes, `author-apply` rejects any candidate touching production code, properties, TLA+ specs, `INVARIANTS.yaml`, shrinkers, or the allowed fault-injector interface. |
| `HOME-2935-2` | **Verified fault model and deterministic reproduction:** A `fuzz` or `fault` failure enters `bug_found` only after the isolated evaluator verifies that the candidate compiles against unmodified `main`, uses only the declared fault interface or input grammar, and reproduces the exact invariant violation twice from the reported `SIM_SEED` or replay seed. Flaky or invalid harnesses are discarded. |
| `HOME-2935-3` | **Controller-owned keyed bug filing:** Explorers never write to `itsaplan`. On a verified `bug_found` outcome, `author-apply` derives an idempotency key from `(repository, target_area, property_id, failure_digest)` and upserts at most one `HOME` issue containing the minimal reproducer and replay seed. Fixes run through `WorkItemWorkflow`. |
| `HOME-2935-4` | **Editable-path mutation hygiene (`HOME-2933`):** Every offline code `perf` contract declares or runs a repeatable mutation audit over `editable_paths`, and a synthetic regression injected into `editable_paths` must fail Gate 1 before the contract runs live. Live `broker_replay` prompt contracts (such as `reviewer/eval`, which edit `skills/*.md` and call a model in Gate 1) are exempt from AST code mutation and rely on their public and private holdout defect rubrics (`HOME-2849`). |
| `HOME-2935-5` | **Post-win deep verification before PR creation (`OPT-6`):** When a contract sets `post_win_sweep`, the isolated evaluator runs that deep seed or flake sweep on `best_sha` before `ExperimentWorkflow` opens a PR. A sweep failure blocks PR creation and records the failing seed in the experiment ledger. In `fuzz` and `fault` modes, a deterministic sweep failure against unmodified `main` runs through the same twice-replay check and keyed `bug_found` filing as Gate 1 (`HOME-2935-2`, `HOME-2935-3`). |
| `HOME-2935-6` | **Userspace gVisor Systrap execution:** Every offline verification engine in `evaluator-v2` runs in userspace inside the isolated namespaces of [`isolate.go`](../projects/factory/v2/turn-agent/isolate.go) with loopback networking only, no hardware PMUs, and no `ptrace` container dependency. |

## 3. Architecture and mode matrix

One standing orchestrator scans `experiment.yaml` contracts on `main`, reserves elastic budget from `broker-meter`, checks busy areas against `FactoryOrchestratorWorkflow`, and starts one `ExperimentWorkflow` at a time. The evaluator and feedback channel stay identical across modes; contract config selects what explorers edit, how Gate 1 failures resolve, and what profile returns to the coordinator.

```mermaid
flowchart LR
  SO["Standing Experiment Orchestrator<br/>(generalized PerfOrchestrator)"] -->|budget and area check| EW["ExperimentWorkflow"]
  EW -->|fan out K| EX["Parallel Explorers (0 creds)"]
  EX <-->|soft notes on ate-mesh| EX
  EX -->|patch.bundle| EV["Isolated evaluator-v2<br/>(Rust polyglot toolkit)"]
  EV -->|perf: Gate 1 fail| DRP["Discard trial"]
  EV -->|fuzz/fault: verified main violation| BUG["author-apply: file keyed HOME bug + seed"]
  EV -->|Gate 2 win + profile| RAT["Update best_sha / Pareto archive"]
  RAT -->|uncovered lines, mutants, or hotspots| EX
  RAT -->|optional post_win_sweep pass| PR["PRReviewWorkflow and Merge Queue"]
```

### Mode comparison

| Dimension | `perf` | `fuzz` (Ephyra-style PBT and `perf_fuzz`) | `fault` (Turbofan-style sim) |
| --- | --- | --- | --- |
| **Editable** | Production code | Input, API, or command generators | Fault-schedule and swarm-toggle generators |
| **Immutable** | Tests, benchmarks, corpus, TLA+ specs | Production code, properties, shrinker, oracles | Production code, invariants, TLA+ specs, fault interface |
| **Gate 1 (validity)** | Unit, conformance, corpus, and TLA+ checks pass | Compiles, obeys input grammar, deterministic within time budget | Compiles, obeys allowed fault model, deterministic across reruns |
| **Gate 1 invariant fail** | Discard candidate | Shrink, verify twice against `main`, then `bug_found` (file `HOME` issue) | Shrink, verify `SIM_SEED` twice against `main`, then `bug_found` (file `HOME` issue) |
| **Gate 2 (hill-climb)** | Estimated cycles, tokens, or cost (`min`) | Branch or state coverage (`max`), or worst-case cycles for `perf_fuzz` (`max`) | Surviving mutants (`min`) and fault-path coverage (`max`) |
| **Profile feedback (`PROFILE_JSON`)** | Cachegrind hot functions and Amdahl ceiling | Uncovered branches and functions (`go tool cover`, `llvm-cov`) | Surviving mutants and uncovered fault transitions |
| **Post-win sweep** | Deep `SIM_SEED` or holdout sweep on `best_sha` | Multi-minute fuzz and flake sweep on `best_sha` | 500 to 1,000 `SIM_SEED` swarm-fault sweep on `best_sha` |

### Component ownership and trust boundaries

| Component | Role | Untrusted input | Credentials held |
| --- | --- | --- | --- |
| Standing Experiment Orchestrator | Discovers `experiment.yaml` contracts across modes, checks area locks and plateau cooldowns, requests elastic budget | Contract files on `main`, trial summaries | Temporal pod certificate (via `author-runner`); actor holds none |
| `ExperimentWorkflow` | Owns `best_sha`, Pareto archive, trial ledger, post-win sweep dispatch, and stop conditions | Compact trial outcomes and profile summaries | Temporal pod certificate |
| Explorers (`coder-v2-systrap`) | Edit allowed code or generators from `PROFILE_JSON` and trial history | Target repo, peer mesh notes, sanitized profiles | None (`FACT-1`, `OPT-1`) |
| `evaluator-v2` (offline actor) | Runs Gate 1, Gate 2, mutation checks, Rust fault proxy, and `post_win_sweep` in isolated namespaces | Candidate `patch.bundle`, target test output | `factory-artifacts` actor JWT only; candidate subprocesses hold none (`HOME-2806-7`) |
| `author-apply` | Enforces `editable_paths` and mode rules, verifies digests (`FACT-10`), files keyed `HOME` bug issues on `bug_found`, pushes winning PRs | Committed bundles, shrunk failure payloads | Author App token, `factory-coordinator` tracker key, `broker-meter` token, pod certificate |

## 4. Contract schema extensions

Existing `experiment_contract_v1` files omit `mode` and default to `mode: perf`, `on_invariant_failure: discard`, and `profile_kind: cachegrind`. All checked-in contracts (`discord/render`, `egress-scan`, `v2/worker/review`, `reviewer/eval`) remain valid without edits.

Additive fields for `experiment_contract_v1` (added in Slice 3, [`HOME-2935`](https://factory-plan.jomcgi.dev/factory/issue/HOME-2935); `ParseContract` uses `KnownFields(true)`, so Slice 2 uses existing v1 fields only until Slice 3 lands):

```yaml
schema: experiment_contract_v1
issue_key: HOME-2935
target_area: projects/factory/v2/artifacts
mode: fault                     # perf (default) | fuzz | fault
on_invariant_failure: file_issue # discard (perf default) | file_issue (fuzz/fault default)
profile_kind: mutants           # cachegrind (perf default) | coverage | mutants

editable_paths:
  - projects/factory/v2/artifacts/store/grants_sim_test.go
immutable_paths:
  - projects/factory/v2/artifacts/experiment.yaml
  - projects/factory/v2/artifacts/evaluator/**
  - projects/factory/v2/artifacts/store/store.go
  - projects/factory/v2/artifacts/server/**
  - projects/factory/v2/artifacts/migrations/**

correctness_gate:
  timeout_s: 300
  checks:
    - name: sim_validity
      cmd: "/opt/factory-fault-oracle/gate validate"
    - name: sim_invariants
      cmd: "/opt/factory-fault-oracle/gate sim --seeds 32 --swarm"

benchmark_gate:
  timeout_s: 600
  cmd: "/opt/factory-fault-oracle/gate score"
  metric: surviving_mutants
  direction: min
  min_delta_pct: 5.0
  confirm_runs: 1
  guard_metrics:
    - metric: sim_duration_ms
      direction: min
      max_regression_pct: 25.0
    - metric: flake_count
      direction: min
      max_regression_pct: 0.0

post_win_sweep:
  timeout_s: 900
  cmd: "/opt/factory-fault-oracle/gate sim --seeds 1000 --swarm"

execution:
  max_parallel_explorers: 2
  max_trials: 12
  plateau_limit: 4
  max_wall_clock_h: 4
  budget_microdollars: 15000000
```

### Contract validation rules

- **`mode: perf`:** requires `on_invariant_failure: discard` and forbids editing any `*_test.go`, `*_test.rs`, `specs/**`, or `INVARIANTS.yaml` file.
- **`mode: fuzz` and `mode: fault`:** `editable_paths` may match only generator, simulator, or fuzz harness files declared in the contract. `author-apply` enforces that no file outside those paths changes (`HOME-2935-1`).
- **`bug_found` payload:** when a `fuzz` or `fault` Gate 1 invariant check or `post_win_sweep` fails with a structured `BUG_REPORT_JSON` record, the evaluator re-runs the reported command and seed twice in a fresh namespace against unmodified `main` before returning `bug_found` (`HOME-2935-2`).
- **`confirm_runs`:** deterministic metrics (such as `surviving_mutants` or exact coverage counts) allow `confirm_runs: 1`; noisy timing metrics keep paired A/B `confirm_runs >= 3`.

## 5. Rust polyglot verification toolkit

The verification engines are written in Rust for fast startup, static single-binary packaging into `evaluator-v2`, and zero JVM or interpreter overhead. Every engine talks to targets over a language-agnostic boundary so Go, Rust, Python, TypeScript, C, and unmodified binaries use the same tooling.

```mermaid
flowchart LR
  subgraph Rust["Rust toolkit in evaluator-v2"]
    M["Polyglot AST mutator<br/>(tree-sitter + cargo-mutants)"]
    P["Seeded loopback fault proxy<br/>(TCP / HTTP / gRPC / SQL)"]
    G["Inductive generator runner<br/>(Ephyra / LibAFL)"]
    C["Oracles and profile bridge<br/>(linearizability, differential, cover/mutants JSON)"]
  end
  subgraph Target["Target binary in any language"]
    T["Go, Rust, Python, TS, C, or 3rd-party binary"]
  end
  M -->|mutated source + gate unit| T
  P -->|faulted loopback deps| T
  G -->|generated inputs / commands| T
  T -->|exit code, stdout, cover, history JSON| C
```

### Tools to adopt and build

| Component | Implementation | Languages covered | Status |
| --- | --- | --- | --- |
| **Rust mutation engine** | Adopt [`cargo-mutants`](https://mutants.rs/) | Rust | Off-the-shelf (`HOME-2933`) |
| **Polyglot AST mutator** | Build small Rust CLI on `tree-sitter` (operators, comparisons, boolean flips, boundary +/-1, dropped early returns) invoking `/opt/.../gate unit` | Go, Python, TypeScript, Rust, C | Designed (`HOME-2933`) |
| **Seeded loopback fault proxy** | Build small Rust proxy combining Toxiproxy fault primitives with Turbofan `sim.rs` swarm fault toggles (drops, resets, partial writes, 500s, latency, duplicate deliveries) driven by `SIM_SEED` | Any language or binary over TCP, HTTP, gRPC, Postgres, or S3 | Designed (Slice 4) |
| **Inductive PBT and fuzzing** | Adopt [`datadog-labs/ephyra`](https://github.com/datadog-labs/ephyra) and [`LibAFL`](https://github.com/AFLplusplus/LibAFL) | Rust natively; any CLI, HTTP service, or FFI library via a thin Rust harness; LibAFL instruments C, C++, Rust, Go, and binaries | Designed (Slice 4) |
| **Unified profile bridge** | Build small Rust formatter emitting `PROFILE_JSON` from `go tool cover`, `llvm-cov`, and surviving-mutant JSON | Go, Rust, Python, C | Designed (Slice 3) |
| **Consistency and differential oracles** | Adopt Rust linearizability checker (Porcupine algorithm) and differential runners (comparing candidate vs reference binary on generated inputs) | Any language emitting JSON call histories or deterministic stdout | Designed (Slice 4) |
| **Model checking and Rust DST** | Keep [`everystate`](https://github.com/mattzcarey/everystate) (live in CI); consider [`Quint`](https://github.com/informalsystems/quint) for executable trace generation, and [`turmoil`](https://github.com/tokio-rs/turmoil), [`stateright`](https://github.com/stateright/stateright), [`bolero`](https://github.com/camshaft/bolero), and [`kani`](https://github.com/model-checking/kani) for new Rust services | `everystate` and `Quint` target any language via trace replay; `turmoil`, `stateright`, `bolero`, and `kani` target Rust | `everystate` live; others designed |
| **Resource profiling** | Keep Valgrind Cachegrind (live in `evaluator-v2-r7`) and add DHAT for heap/peak-memory profiling | Any Linux binary in gVisor Systrap | Cachegrind live; DHAT designed |

### Why no `ptrace` containers in the inner loop

`evaluator-v2` runs offline inside gVisor Systrap namespaces (`isolate.go`). Tools that rely on host `ptrace` interception (such as Meta's `Hermit` or `rr`) or hardware PMU counters (`perf_event_open`) either fail or degrade sharply in Systrap. Keeping every engine in userspace avoids host privileges and keeps gVisor parity across BuildBuddy CI and the cluster evaluator pool (`HOME-2935-6`).

## 6. Applying the loop to existing, third-party, and new services

### Existing homelab services (Go, Python, Rust, TypeScript)

Wrap existing services at the process and loopback boundary so they benefit without a sans-IO rewrite:

| Target class | Homelab examples | Best experiment modes | Boundary |
| --- | --- | --- | --- |
| **Stateful control planes** | `factory-artifacts` grants, `v2/worker` delivery/stop, `broker-meter` (already has [`bridge_stateful_test.go`](../projects/session-mesh/homelab/broker-meter/bridge_stateful_test.go)), `broker/meshmeter` ([`meter_fuzz_test.go`](../projects/factory/broker/meshmeter/meter_fuzz_test.go)), `t3-ate`, `factory-github-receiver` | `fault` + `fuzz` | Seeded Go simulator or Rust loopback fault proxy + linearizability and TLA+ invariants |
| **Parsers, scanners, renderers** | `egress-scan`, `discord/render`, `clinical-calc` ([`fuzz_test.rs`](../projects/clinical-calc/rust/tests/fuzz_test.rs)), `push-guard`, `trips/ingest` | `perf` + `fuzz` + `perf_fuzz` | CLI or in-process harness + Cachegrind/DHAT + coverage feedback |
| **Checked-in `perf` contracts** | `discord/render`, `egress-scan`, `v2/worker/review`, `reviewer/eval` | `perf` + mutation audit | `cargo-mutants` or Rust `tree-sitter` mutator on `editable_paths` |

### Third-party services and upstream-first forks

This fits the upstream-first policy in [`docs/forks.md`](forks.md) for `everystate`, `ate-mesh`, `gvisor`, `substrate`, and external dependencies:

- **Differential fuzzing (`fuzz`):** generate structured inputs with Ephyra and compare two implementations (for example `everystate` vs Java TLC, `ate-mesh` Envoy module vs control-plane reference, or current release vs upgrade candidate). Any divergence shrinks to a minimal upstream bug report with a replay seed.
- **Fault-proxy qualification (`fault`):** place an unmodified third-party service (tracker, database client, queue, or S3 backend) behind the Rust loopback fault proxy during upgrade evaluation to test retry, idempotency, and partial-write handling before rollout.
- **Worst-case input hunting (`perf_fuzz`):** hill-climb a Rust input generator to maximize Cachegrind cycles or heap allocations on an upstream parser, then submit the fix upstream.

### New products and services (greenfield, ideal in Rust)

Build new services so the experiment orchestrator works from PR 1:

1. **Sans-IO core:** keep state transitions in a pure `Step(now, event) -> Vec<Effect>` module with a thin I/O driver (`turmoil` for async Rust network simulation).
2. **One harness, multiple engines:** write properties in `ephyra` or `bolero` so the same suite runs fast seeded tests in `pr-checks`, inductive generator optimization in `ExperimentWorkflow`, and `kani` bounded proofs on critical helpers.
3. **Contract from PR 1:** check in an `experiment.yaml` (starting with `fuzz` or `fault`, then `perf`) alongside the service so idle elastic budget continuously hardens it.

## 7. Required changes in Factory v2

| Path | Change |
| --- | --- |
| [`projects/factory/v2/worker/experiment/contract.go`](../projects/factory/v2/worker/experiment/contract.go) | Add optional `Mode` (`perf`, `fuzz`, `fault`), `OnInvariantFailure`, `ProfileKind`, `MutationAudit`, and `PostWinSweep` fields with strict validation and backward-compatible defaults (`perf`). |
| [`projects/factory/v2/worker/experiment/trial.go`](../projects/factory/v2/worker/experiment/trial.go) and `turn-agent/evaluate.go` | Support `bug_found` outcome with deterministic twice-replay verification on unmodified `main`, shrunk `BUG_REPORT_JSON` capture, and `post_win_sweep` execution on `best_sha` before PR creation. |
| [`projects/factory/v2/worker/experiment/profile.go`](../projects/factory/v2/worker/experiment/profile.go) and `skills/` | Accept `coverage_profile_v1` and `mutant_profile_v1` alongside `cachegrind_profile_v1`, and add embedded explorer skills for generator fuzzing and fault simulation. |
| [`projects/factory/v2/worker/author/perf_orchestrator.go`](../projects/factory/v2/worker/author/perf_orchestrator.go) and [`workflows/perf_orchestrator.go`](../projects/factory/v2/worker/workflows/perf_orchestrator.go) | Generalize contract discovery, status reporting, and `author-apply` bug-filing intents so one standing orchestrator schedules `perf`, `fuzz`, and `fault` contracts under shared elastic budget and busy-area locks (keeping Temporal replay version gates). |
| [`projects/factory/v2/worker/review/skills/evaluation_integrity.md`](../projects/factory/v2/worker/review/skills/evaluation_integrity.md) | Require `editable_paths` mutation coverage checks for `perf` contracts and immutable fault-interface boundaries for `fuzz` and `fault` contracts. |
| [`projects/factory/v2/seeds/evaluator/BUILD`](../projects/factory/v2/seeds/evaluator/BUILD) | Package `cargo-mutants`, the Rust `tree-sitter` mutator, the seeded loopback fault proxy, and the profile bridge into `evaluator-v2`. |

## 8. Phased rollout

Rollout validates the mutation audit and one fault-simulation pilot before changing `PerfOrchestratorWorkflow`.

| Slice | Tracking | Depends on | Scope | Exit gate |
| --- | --- | --- | --- | --- |
| **1. Editable-path mutation audit** | [HOME-2933](https://factory-plan.jomcgi.dev/factory/issue/HOME-2933) | None | Add `cargo-mutants` (Rust) and a small Rust `tree-sitter` mutator (Go) auditing `editable_paths` of checked-in `experiment.yaml` contracts; update `evaluation_integrity.md`. | Audit runs reproducibly on `discord/render`, `egress-scan`, and `v2/worker/review`, reports surviving mutants per file, and fails when a synthetic bug survives Gate 1. |
| **2. Seeded fault-simulation pilot** | [HOME-2934](https://factory-plan.jomcgi.dev/factory/issue/HOME-2934) | None | Build one `SIM_SEED` swarm-fault simulator and a current-schema `experiment_contract_v1` contract (using existing fields only, with `mode` and `post_win_sweep` deferred to Slice 3; held from autonomous perf scheduling via its issue label until Slice 3 lands) on a Go state machine (`factory-artifacts` grants or `v2/worker` delivery/stop) ratcheting `surviving_mutants` or fault-path coverage; update `state-machines.json`. | Deterministic simulator reproduces failures from `SIM_SEED`, runs zero-flake in `evaluator-v2` via manual `worker experiment start`, and beats baseline on a synthetic missing-branch test. |
| **3. Generalized config-driven orchestrator** | [HOME-2935](https://factory-plan.jomcgi.dev/factory/issue/HOME-2935) | `HOME-2933`, `HOME-2934`, `HOME-2822` | Extend `experiment_contract_v1`, `ExperimentWorkflow`, and `PerfOrchestratorWorkflow` for `perf`, `fuzz`, and `fault` modes, keyed `bug_found` issue filing, coverage/mutant `PROFILE_JSON`, and `post_win_sweep`. | Replay tests and TLA+ specs verify `perf` backward compatibility, deterministic `bug_found` deduplication, `post_win_sweep` PR gating, and shared budget and area locks. |
| **4. Rust fault proxy and Ephyra/LibAFL bridge** | Follow-on | `HOME-2935` | Package the Rust loopback fault proxy, linearizability checker, and Ephyra/LibAFL coverage bridge in `evaluator-v2`; add one existing-service fault contract and one third-party differential fuzz contract (`everystate` or `ate-mesh`). | Unmodified service fails cleanly under injected proxy fault with a deterministic seed, and differential fuzzing runs offline in Systrap. |
| **5. New-service Rust template** | Follow-on | Slice 4 | Provide a starter template with a sans-IO core, `turmoil`, `ephyra`/`bolero`, `everystate`, and a PR-1 `experiment.yaml`. | Template passes `pr-checks` and completes a baseline `ExperimentWorkflow` run without custom glue. |

## 9. Decisions and open questions

### Decisions recorded

Recorded on [HOME-2935#comment-42954](https://factory-plan.jomcgi.dev/factory/issue/HOME-2935#comment-42954) (2027-01-01):

1. **Borrow patterns, do not adopt Turbofan as a runtime:** Keep Temporal and CloudNativePG for orchestration and state; adopt Turbofan's mutation checks, `SIM_SEED` swarm-fault simulation, and two-tier seed sweeps.
2. **Pilot before generalizing:** Ship `HOME-2933` (editable-path mutation audit) and `HOME-2934` (single-target Go fault-simulation pilot) before generalizing `PerfOrchestratorWorkflow`.
3. **One generic experiment orchestrator:** Evolve `PerfOrchestratorWorkflow` and `ExperimentWorkflow` into one config-driven loop supporting `perf` and `fault` modes under shared scheduling, budget, and area locks.

Recorded on [HOME-2935#comment-42966](https://factory-plan.jomcgi.dev/factory/issue/HOME-2935#comment-42966) (2027-01-01):

4. **Unify Ephyra-style inductive fuzzing with `fault`:** Treat `fuzz` (generator hill-climbing against immutable properties) and `fault` (fault-schedule hill-climbing against immutable invariants) as two configurations of the same two-outcome evaluator and `PROFILE_JSON` feedback loop.

### Open questions for Slice 3 (`HOME-2935`)

1. **Contract schema version:** Add optional fields to `experiment_contract_v1` (zero migration for existing contracts, recommended) or introduce `experiment_contract_v2`.
2. **Bug issue routing on `bug_found`:** Land filed bug issues in `Todo` for `FactoryOrchestratorWorkflow` to prioritize (recommended) or auto-start `WorkItemWorkflow` immediately.
3. **Budget pool naming:** Keep `tenant=homelab/factory-pool/perf` for backwards compatibility with live `broker-meter` accounts (recommended until Slice 3 cutover) or migrate to `tenant=homelab/factory-pool/experiments`.
