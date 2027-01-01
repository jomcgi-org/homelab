# RFC 6: Generalized Experiment Orchestration for Perf, Fuzz, Fault, and Security Loops

Status: Draft v1.1 (decisions recorded in [HOME-2935](https://factory-plan.jomcgi.dev/factory/issue/HOME-2935#comment-42954), [#comment-42966](https://factory-plan.jomcgi.dev/factory/issue/HOME-2935#comment-42966), [#comment-43050](https://factory-plan.jomcgi.dev/factory/issue/HOME-2935#comment-43050), and [section 10](#10-decisions))
Builds on: [RFC 1: Live Session Mesh](rfc-001-live-session-mesh.md), [RFC 2: Wakeable Self-Parking Agents](rfc-002-wakeable-agents.md), [RFC 3: Value Delivery Orchestration](rfc-003-value-delivery-orchestration.md), [RFC 4: Verification-Guided Optimization Loops](rfc-004-verification-guided-optimization.md), [Factory v2 architecture](../projects/factory/v2-architecture.md), [Homelab Threat Model](THREAT-MODEL.md), [Security Model](security.md), [Upstream forks](forks.md)

## 1. Problem and goals

RFC 4 shipped `ExperimentWorkflow` and `PerfOrchestratorWorkflow` for verification-guided performance optimization ([perf-experimentation-loop.md](../projects/factory/perf-experimentation-loop.md)). Four gaps limit how much risk that loop catches and which work it can run:

1. **Performance-only contract assumptions:** `PerfOrchestratorWorkflow` and `ExperimentWorkflow` assume every contract edits production code to reduce a performance metric and discards any Gate 1 failure.
2. **Untested branches inside `editable_paths`:** Checked-in `experiment.yaml` contracts need mutation auditing on their editable code files so an explorer cannot cut Cachegrind cycles by breaking an untested branch while Gate 1 passes.
3. **Static replay coverage on state machines and security boundaries:** More than half of the entries in [`projects/state-machines.json`](../projects/state-machines.json) have `simulation: null`, and static security scanners (`Semgrep`) miss protocol, evasion, and authorization bypasses while generating unverified alerts. Meanwhile, `intsec-triage` runs without verified findings (`HOME-2507`).
4. **Duplicated orchestration if split by type:** Building separate standing orchestrators for performance, fuzzing, fault simulation, and security testing would duplicate Temporal scheduling, elastic `broker-meter` pacing, busy-area locking, plateau backoff, and `ate-mesh` peer coordination.

Two external designs complete this loop without adding new runtime dependencies:

- **Turbofan (`jrogers/turbofan`):** diff-scoped mutation checks (`cargo-mutants`), single-threaded seeded deterministic simulation (`SIM_SEED`) with swarm fault toggles, and golden compatibility fixtures across releases.
- **Ephyra (`datadog-labs/ephyra`):** inductive agentic property-based testing. Production code and properties stay immutable while coding agents rewrite structured input generators from coverage feedback to reach deep code paths, shrinking any failure to a replay seed (`fuzz`, `target`, `perf_fuzz`).

This RFC generalizes `PerfOrchestratorWorkflow`, `ExperimentWorkflow`, and `experiment_contract_v1` into one config-driven experiment loop supporting `perf`, `fuzz`, `fault`, and `security` modes, backed by a compact verification toolkit that works across every language and project in the homelab.

### Goals

- Run `perf`, `fuzz` (Ephyra-style inductive property testing and `perf_fuzz`), `fault` (Turbofan-style seeded fault simulation), and `security` (defensive guard audits and isolated adversarial testing) through one orchestrator design and one additive contract schema.
- Audit editable code files of `experiment.yaml` contracts and security guards with mutation checks so Gate 1 blind spots surface during review and before live runs (`HOME-2933`).
- Support a two-outcome evaluator for `fuzz`, `fault`, and `security` contracts: ratchet stronger generators and simulators (`PR` for non-security `fuzz` and `fault`; private archive in `factory-intsec-bundles` for `security`) when invariants hold, or stop and file a keyed bug issue with a deterministic shrunk reproducer when a valid harness breaks an invariant on unmodified `main`.
- Keep adversarial `security` findings strictly isolated inside Temporal namespace `factory-intsec` and `factory-intsec-bundles`, upholding `HOME-230` and feeding `intsec-triage` (`HOME-2507`).
- Apply the same loop to existing Go, Python, Rust, and TypeScript services, third-party upstream-first forks, and greenfield Rust services inside offline gVisor Systrap sandboxes.

### Non-goals

- Adopting Turbofan as a cluster runtime dependency (it is pre-1.0, untested in production, and targets microsecond in-memory Raft workloads).
- Running live multi-node cluster chaos or live attacks against production pods inside the tight inner experiment loop.
- Letting explorers file issues directly, edit production code during `fuzz`, `fault`, or `security` runs, or bypass `PRReviewWorkflow` (`FACT-1`, `FACT-11`, `OPT-6`).
- Publishing unpatched security proof-of-concept inputs to the public repository, shared trace stores, or the public `HOME` storyboard (`HOME-230`).
- Relying on `ptrace`-heavy deterministic containers (such as `Hermit` or `rr`) or hardware PMU counters inside gVisor Systrap.

## 2. Invariants

Every implementation and deployment must uphold `MESH-1` through `MESH-12`, `FACT-1` through `FACT-12`, `WAKE-1` through `WAKE-6`, `VAL-1` through `VAL-7`, `OPT-1` through `OPT-6`, and the seven rules below.

| ID | Rule |
| --- | --- |
| `HOME-2935-1` | **Mode-enforced immutable oracle (`OPT-1`, `OPT-2`):** Explorers, orchestrators, and offline evaluators hold zero GitHub, tracker, push, or meter mutation credentials. In `fuzz`, `fault`, and `security` modes, the apply worker rejects any candidate touching production code, properties, TLA+ specs, `INVARIANTS.yaml`, shrinkers, or the declared fault-injector interface. |
| `HOME-2935-2` | **Verified fault model and deterministic reproduction:** A `fuzz`, `fault`, or `security` failure enters `bug_found` only after the isolated evaluator verifies that the candidate compiles against unmodified `main`, uses only the declared fault interface or input grammar, and reproduces the exact invariant violation twice from the reported `SIM_SEED` or replay seed. Flaky or invalid harnesses are discarded. |
| `HOME-2935-3` | **Controller-owned keyed bug filing and immediate halt:** Explorers never write to `itsaplan`. On a verified `bug_found` outcome, the apply worker derives an idempotency key from `(repository, target_area, property_id, failure_digest)` and upserts at most one bug issue containing the bounded reproducer (command, replay seed, and shrunk step sequence of at most 4 KiB) while storing the full shrunk harness in the experiment artifact store. `ExperimentWorkflow` then stops with outcome `bug_found`, reclaims unused budget, and waits until `target_area` changes on `main`. |
| `HOME-2935-4` | **Editable-code mutation hygiene (`HOME-2933`):** Every checked-in `perf` contract runs a repeatable mutation audit over its Go and Rust files in `editable_paths` against its offline unit Gate 1 before running live, and a synthetic regression injected into those code files must fail Gate 1. Non-code prompt files (such as `skills/*.md` in `reviewer/eval`) are exempt from AST code mutation and rely on their public and private holdout defect rubrics (`HOME-2849`), while Go files in `reviewer/eval` (`basis.go`, `prompt.go`, `precheck_*.go`, and siblings) are still audited against `/opt/factory-eval/gate unit`. |
| `HOME-2935-5` | **Post-win deep verification and mutant holdout before PR creation (`OPT-6`):** When a contract sets `post_win_sweep`, the isolated evaluator runs that deep seed, flake, or held-out mutant sweep on `best_sha` before `ExperimentWorkflow` opens a PR. A sweep failure blocks PR creation and records the failing seed or mutant digest in the ledger. In `fuzz`, `fault`, and `security` modes, a deterministic sweep violation against unmodified `main` runs through the same twice-replay check and keyed `bug_found` handling as Gate 1 (`HOME-2935-2`, `HOME-2935-3`). |
| `HOME-2935-6` | **Userspace gVisor Systrap execution:** Every offline verification engine in `evaluator-v2` runs in userspace inside the isolated namespaces of [`isolate.go`](../projects/factory/v2/turn-agent/isolate.go) with loopback networking only, no hardware PMUs, and no `ptrace` container dependency. |
| `HOME-2935-7` | **INTSEC lane isolation and fail-closed security routing (`HOME-230`):** Contracts targeting security-boundary areas (`egress-scan`, `push-guard`, `bosun-fetch`, `bosun-pdf`, `broker`, `temporal-server`, `factory-artifacts` auth and grants, or other threat-model controls) must run `mode: security` whenever `on_invariant_failure: file_issue` is set; `author-apply` refuses to file public `HOME` reproducers for security-boundary areas. `mode: security` runs only in Temporal namespace `factory-intsec` using `intsec-runner`, `intsec-apply`, `factory-artifacts-intsec`, and `factory-intsec-bundles` (zero trace relay, RLS-isolated DB, no push-guard URL, no `broker-meter` egress), keeping both findings and winning security harnesses private until an operator promotes them after remediation. Defensive security-guard mutation audits (which produce no exploit) may run in the standard `factory` lane. |

## 3. Architecture and mode matrix

One standing orchestrator design scans `experiment.yaml` contracts on `main`, reserves elastic budget from `broker-meter`, checks busy areas against `FactoryOrchestratorWorkflow`, and starts one `ExperimentWorkflow` at a time. Standard `perf`, `fuzz`, and `fault` contracts run in Temporal namespace `factory`; adversarial `security` contracts run the same workflow code in Temporal namespace `factory-intsec`.

```mermaid
flowchart LR
  SO["Standing Experiment Orchestrator<br/>(generalized PerfOrchestrator)"] -->|budget and area check| EW["ExperimentWorkflow"]
  EW -->|fan out K| EX["Parallel Explorers (0 creds)"]
  EX <-->|soft notes on ate-mesh| EX
  EX -->|patch.bundle| EV["Isolated evaluator-v2<br/>(mutation, fuzz, TCP fault proxy)"]
  EV -->|perf: Gate 1 fail| DRP["Discard trial"]
  EV -->|fuzz/fault: verified main violation| BUG["author-apply: file keyed HOME bug + halt"]
  EV -->|Gate 2 win + profile| RAT["Update best_sha / Pareto archive"]
  RAT -->|uncovered lines, mutants, or hotspots| EX
  RAT -->|post_win_sweep pass| PR["PRReviewWorkflow and Merge Queue"]
```

### Mode comparison

| Dimension | `perf` | `fuzz` (Ephyra-style PBT and `perf_fuzz`) | `fault` (Turbofan-style sim) | `security` (adversarial, `factory-intsec` lane) |
| --- | --- | --- | --- | --- |
| **Temporal namespace** | `factory` | `factory` | `factory` | `factory-intsec` (`HOME-2935-7`) |
| **Editable** | Production code | Input, API, or command generators | Fault-schedule and swarm-toggle generators | Adversarial input, evasion, or auth-probe generators |
| **Immutable** | Tests, benchmarks, corpus, TLA+ specs | Production code, properties, shrinker, oracles | Production code, invariants, TLA+ specs, fault interface | Production code, security properties, shrinker, oracles |
| **Gate 1 (validity)** | Unit, conformance, corpus, and TLA+ checks pass | Compiles, obeys input grammar, deterministic within budget | Compiles, obeys allowed fault model, deterministic across reruns | Compiles, obeys threat-model boundary, deterministic across reruns |
| **Gate 1 invariant fail** | Discard candidate | Shrink, verify twice on `main`, file `HOME` bug (`Todo`), halt and cool down | Shrink, verify `SIM_SEED` twice on `main`, file `HOME` bug (`Todo`), halt and cool down | Shrink, verify twice on `main`, file private `INTSEC` finding + `factory-intsec-bundles` PoC, halt and cool down |
| **Gate 2 (hill-climb)** | Estimated cycles, tokens, or cost (`min`) | Branch or state coverage (`max`), or worst-case cycles for `perf_fuzz` (`max`) | Visible surviving mutants (`min`) and fault-path coverage (`max`) | Security-guard coverage (`max`), or worst-case resource cost (`perf_fuzz`, `max`) |
| **Profile feedback (`PROFILE_JSON`)** | Cachegrind hot functions and Amdahl ceiling | Uncovered branches and functions (`go tool cover`, `llvm-cov`) | Visible surviving mutants and uncovered fault transitions | Uncovered guard branches and near-miss evasion metrics |
| **Budget control** | `broker-meter` elastic envelope | `broker-meter` elastic envelope | `broker-meter` elastic envelope | Fixed `max_trials`, `max_wall_clock_h`, and per-turn broker grant limits (keeps `intsec-apply` free of `broker-meter` egress) |
| **Post-win sweep** | Deep `SIM_SEED` or holdout sweep on `best_sha` | Multi-minute fuzz and flake sweep on `best_sha` | 500 to 1,000 `SIM_SEED` swarm sweep + evaluator-salted 30% held-out mutant check | Deep seed sweep in `factory-intsec`; winning harness stays private in `factory-intsec-bundles` |

### Component ownership and trust boundaries

| Component | Role | Untrusted input | Credentials held |
| --- | --- | --- | --- |
| Standing Experiment Orchestrator | Discovers `experiment.yaml` contracts across modes, checks area locks and `target_area`-change cooldowns, requests elastic budget | Contract files on `main`, trial summaries | Temporal pod certificate (via `author-runner`); actor holds none |
| `ExperimentWorkflow` | Owns `best_sha`, Pareto archive, trial ledger, post-win sweep dispatch, `bug_found` halt, and stop conditions | Compact trial outcomes and profile summaries | Temporal pod certificate |
| Explorers (`coder-v2-systrap` or `intsec-v2`) | Edit allowed code or generators from `PROFILE_JSON` and trial history | Target repo, peer mesh notes, sanitized profiles | None (`FACT-1`, `OPT-1`) |
| `evaluator-v2` (offline actor) | Runs Gate 1, Gate 2, mutation checks, Rust TCP fault proxy, and `post_win_sweep` in isolated namespaces | Candidate `patch.bundle`, target test output | `factory-artifacts` (or `factory-artifacts-intsec`) actor JWT only; candidate subprocesses hold none (`HOME-2806-7`) |
| `author-apply` | Enforces `editable_paths` and mode rules for `factory` namespace, verifies digests (`FACT-10`), files keyed `HOME` bug issues in `Todo` on `bug_found`, pushes winning PRs | Committed bundles, shrunk failure payloads | Author App token, `factory-coordinator` tracker key, `broker-meter` token, pod certificate |
| `intsec-apply` | Enforces `editable_paths` for `factory-intsec` namespace, stores shrunk PoCs and winning security harnesses in `factory-intsec-bundles`, files private INTSEC findings (no push-guard URL, no `broker-meter` egress) | Committed bundles, shrunk PoC payloads | `factory-artifacts-intsec` token, `homelab-intsec` tracker key, pod certificate |

## 4. Contract schema extensions

Existing `experiment_contract_v1` files omit the new fields and default to `mode: perf`, `on_invariant_failure: discard`, `profile_kind: cachegrind`, and `single_arm: false`. All checked-in contracts (`discord/render`, `egress-scan`, `v2/worker/review`, `reviewer/eval`) remain valid without edits. Deploy the Slice 3 worker parser before checking in any contract using the additive fields because `ParseContract` sets `KnownFields(true)`.

Additive fields for `experiment_contract_v1` (added in Slice 3, [`HOME-2935`](https://factory-plan.jomcgi.dev/factory/issue/HOME-2935)):

```yaml
schema: experiment_contract_v1
issue_key: HOME-2935
target_area: projects/factory/v2/worker/workflows
mode: fault                     # perf (default) | fuzz | fault | security
on_invariant_failure: file_issue # discard (perf default) | file_issue (fuzz/fault/security default)
profile_kind: mutants           # cachegrind (perf default) | coverage | mutants

editable_paths:
  - projects/factory/v2/worker/workflows/work_item_delivery_sim_test.go
immutable_paths:
  - projects/factory/v2/worker/workflows/experiment.yaml
  - projects/factory/v2/worker/workflows/evaluator/**
  - projects/factory/v2/worker/workflows/work_item.go
  - projects/factory/v2/worker/specs/work_item_delivery/**

correctness_gate:
  timeout_s: 300
  checks:
    - name: sim_validity
      cmd: "/opt/factory-fault-oracle/gate validate"
    - name: sim_invariants
      cmd: "/opt/factory-fault-oracle/gate sim --seeds 32 --swarm"

benchmark_gate:
  timeout_s: 600
  cmd: "/opt/factory-fault-oracle/gate score --mutant-split visible-70"
  metric: surviving_mutants
  direction: min
  single_arm: true              # allowed only when primary and all guards are deterministic
  min_delta_abs: 1              # absolute delta (mutually exclusive with min_delta_pct)
  target_value: 0               # ends with target_met when all visible mutants die
  confirm_runs: 1
  guard_metrics:
    - metric: sim_allocs
      direction: min
      max_regression_pct: 10.0
    - metric: flake_count
      direction: min
      max_regression_pct: 0.0

post_win_sweep:
  timeout_s: 900
  cmd: "/opt/factory-fault-oracle/gate post-win --seeds 1000 --swarm --mutant-split holdout-30"

execution:
  max_parallel_explorers: 2
  max_trials: 12
  plateau_limit: 4
  max_wall_clock_h: 4
  budget_microdollars: 15000000
```

### Contract validation and lifecycle rules

- **`mode: perf`:** requires `on_invariant_failure: discard` and forbids editing any `*_test.go`, `*_test.rs`, `specs/**`, or `INVARIANTS.yaml` file.
- **`mode: fuzz`, `fault`, and `security`:** `editable_paths` may match only generator, simulator, or fuzz harness files declared in the contract. The apply worker rejects edits outside those paths (`HOME-2935-1`). Security-boundary targets (such as `egress-scan`, `push-guard`, `bosun-fetch`, `bosun-pdf`, `broker`, `temporal-server`, and `factory-artifacts` auth and grants) must use `mode: security` when `on_invariant_failure: file_issue` is set; `author-apply` rejects `file_issue` for those areas in `factory` (`HOME-2935-7`). `mode: security` contracts run only in `factory-intsec`.
- **Deterministic single-arm vs paired timing ratchets:** `single_arm: true` (with `confirm_runs: 1`) is valid only when both the primary metric and every guard metric are deterministic (counts, allocations, or exact coverage). Any contract with noisy wall-clock or timing metrics keeps paired A/B confirmation (`single_arm: false`, `confirm_runs >= 3`). `min_delta_abs` handles zero baselines in [`ratchet.go`](../projects/factory/v2/worker/experiment/ratchet.go), and `target_value: 0` terminates the loop with `target_met` when `surviving_mutants` reaches `0`.
- **Anti-Goodharting on editable harnesses:** Fault-injector interfaces and invariant checkers stay in `immutable_paths` so explorers cannot synthesize impossible states. Mutation-scoring contracts partition mutants 70% visible in Gate 2 and 30% held out for `post_win_sweep` using `hmac_sha256(evaluator_salt, file:line:kind)`, where `evaluator_salt` lives only inside the immutable evaluator image or worker-only ledger so explorers cannot compute the split. `post_win_sweep` passes only when `best_sha`'s held-out surviving mutant count is less than or equal to baseline (no held-out regression) and improves by at least 1 when baseline held-out survivors exceed zero (`HOME-2935-5`).
- **`bug_found` halt, cooldown, and reproducer handoff:** When a `fuzz`, `fault`, or `security` Gate 1 invariant check or `post_win_sweep` fails with `BUG_REPORT_JSON`, the evaluator re-runs the command and seed twice in a fresh namespace against unmodified `main` (`HOME-2935-2`). On confirmation:
  1. For `fuzz` and `fault`, `author-apply` files one keyed `HOME` bug issue in `Todo` (for `FactoryOrchestratorWorkflow` to prioritize) containing the exact reproducer command, `SIM_SEED`, and shrunk step sequence (capped at 4 KiB) directly in the description so a `WorkItemWorkflow` coder can read it without attachments, and stores the full shrunk harness in `factory-artifacts`.
  2. For `security`, `intsec-apply` files privately into the INTSEC tracker project and stores the shrunk PoC only in `factory-intsec-bundles` (`HOME-2935-7`).
  3. `ExperimentWorkflow` halts cleanly with outcome `bug_found` (without counting against `plateau_limit`), reclaims unused budget, and the orchestrator holds the contract in cooldown until `target_area` changes on `main` (`HOME-2935-3`).

## 5. Verification toolkit

Engines stay compact, userspace-only, and packaged into `evaluator-v2` so Go, Rust, Python, TypeScript, C, and unmodified binaries all share one offline execution boundary.

```mermaid
flowchart LR
  subgraph Toolkit["Offline verification toolkit in evaluator-v2"]
    M["Mutation audit<br/>(v2/mutation-audit + optional go/ast or cargo-mutants)"]
    P["Seeded TCP fault proxy<br/>(Rust: drop, reset, throttle, half-close)"]
    G["Inductive generator runner<br/>(Ephyra / LibAFL)"]
    C["Oracles and profile bridge<br/>(linearizability, differential, cover/mutants JSON)"]
  end
  subgraph Target["Target binary in any language"]
    T["Go, Rust, Python, TS, C, or 3rd-party binary"]
  end
  M -->|mutated source + gate unit| T
  P -->|faulted loopback TCP| T
  G -->|generated inputs / commands| T
  T -->|exit code, stdout, cover, history JSON| C
```

### Tools shipped, adopted, and scoped

| Component | Implementation | Languages covered | Status |
| --- | --- | --- | --- |
| **Gate 1 mutation audit** | [`projects/factory/v2/mutation-audit/`](../projects/factory/v2/mutation-audit/README.md) (Go runner + Rust `tree-sitter` `mutator.rs`, classifying `killed`, `surviving`, `accepted`, `not_compiled`, `not_run` with Bazel macro `mutation_audit_test`) | Go and Rust | **Shipped on `main`** (`HOME-2936`, `e8c86c352d`) |
| **Type-aware mutation upgrade (if needed)** | Adopt [`gremlins`](https://github.com/go-gremlins/gremlins) or `go/ast` filtering for Go and [`cargo-mutants`](https://mutants.rs/) for Rust if non-compiling or equivalent `tree-sitter` mutants prove noisy on live contracts | Go and Rust | Optional follow-on |
| **Seeded TCP fault proxy** | Build small Rust loopback TCP proxy (Toxiproxy-style byte and connection faults: drop, reset, throttle, half-close, timeout) with Turbofan `sim.rs` swarm fault toggles driven by `SIM_SEED`; defer L7 HTTP/gRPC/SQL parsing until a concrete target needs it | Any language or binary over loopback TCP | Designed (Slice 4) |
| **Inductive PBT and fuzzing** | Adopt [`datadog-labs/ephyra`](https://github.com/datadog-labs/ephyra) and [`LibAFL`](https://github.com/AFLplusplus/LibAFL) | Rust natively; any CLI, HTTP service, or FFI library via a thin Rust harness; LibAFL instruments C, C++, Rust, Go, and binaries | Designed (Slice 4) |
| **Unified profile bridge** | Small formatter emitting `PROFILE_JSON` from `go tool cover`, `llvm-cov`, and `v2/mutation-audit` JSON reports | Go, Rust, Python, C | Designed (Slice 3) |
| **Consistency and differential oracles** | Rust linearizability checker (Porcupine algorithm) and differential runners comparing candidate vs reference binary on generated inputs | Any language emitting JSON call histories or deterministic stdout | Designed (Slice 4) |
| **Model checking and Rust DST** | Keep [`everystate`](https://github.com/mattzcarey/everystate) (live in CI); consider [`Quint`](https://github.com/informalsystems/quint) for executable trace generation, and [`turmoil`](https://github.com/tokio-rs/turmoil), [`stateright`](https://github.com/stateright/stateright), [`bolero`](https://github.com/camshaft/bolero), and [`kani`](https://github.com/model-checking/kani) for new Rust services | `everystate` and `Quint` target any language via trace replay; `turmoil`, `stateright`, `bolero`, and `kani` target Rust | `everystate` live; others designed |
| **Resource profiling** | Keep Valgrind Cachegrind (live in `evaluator-v2-r7`) and add DHAT for heap/peak-memory profiling | Any Linux binary in gVisor Systrap | Cachegrind live; DHAT designed |

### Why no `ptrace` containers in the inner loop

`evaluator-v2` runs offline inside gVisor Systrap namespaces (`isolate.go`). Tools that rely on host `ptrace` interception (such as Meta's `Hermit` or `rr`) or hardware PMU counters (`perf_event_open`) fail or degrade in Systrap. Keeping every engine in userspace preserves gVisor parity across BuildBuddy CI and the cluster evaluator pool (`HOME-2935-6`).

## 6. Security loops and `factory-intsec` isolation

Static scanners (`Semgrep`) and one-shot LLM audits produce unverified alerts. Inductive generator hill-climbing turns security testing into deterministic, zero-false-positive verification: every verified bypass carries a shrunk replay seed.

### Two security lanes

1. **Defensive guard hardening (standard `factory` lane):** Run `projects/factory/v2/mutation-audit/` (extended with a guard-audit mode that accepts explicit target paths outside `experiment.yaml`, including `turn-agent/isolate.go`) on fail-closed security code (`auth.go`, `verifier.go`, `policy.go`, `isolate.go`, `fetch.go`, `egress-scan`) to find guards whose deletion or inversion still passes CI. Surviving mutants expose missing negative tests without generating any exploit.
2. **Adversarial bug-hunting against `main` (`factory-intsec` lane, `HOME-2946`):** Run `mode: security` contracts exclusively in Temporal namespace `factory-intsec` with `intsec-runner`, `intsec-apply`, `factory-artifacts-intsec`, and `factory-intsec-bundles` (zero trace relay, RLS-isolated DB, no push-guard URL, no `broker-meter` egress; bounded by `max_trials`, `max_wall_clock_h`, and per-turn broker grant limits). Verified `bug_found` findings file privately into the INTSEC tracker project, feeding `intsec-triage` (`HOME-2507`). Winning security harnesses stay archived in `factory-intsec-bundles` for operator review rather than opening a public PR. Once a vulnerability is fixed through a neutral-worded `HOME` ticket, the shrunk PoC and harness graduate into permanent regression tests on `main`.

```mermaid
flowchart LR
  SC["security experiment.yaml"] --> EW["ExperimentWorkflow<br/>(Temporal: factory-intsec)"]
  EW --> EX["Adversarial Explorers (0 creds)"]
  EX -->|generator patch| EV["Offline evaluator-v2<br/>(factory-intsec-bundles, no trace relay)"]
  EV -->|evasion / bypass verified twice| IA["intsec-apply: private INTSEC finding + shrunk PoC + halt"]
  EV -->|no bypass + higher guard coverage| RAT["Archive stronger harness in factory-intsec-bundles"]
```

### Concrete security targets from the threat model

Grounded in [docs/THREAT-MODEL.md](THREAT-MODEL.md#trust-boundaries):

| Security surface | Editable generator / audit | Immutable security property | What it catches |
| --- | --- | --- | --- |
| **Fail-closed guard mutation** (`auth.go`, `verifier.go`, `policy.go`, `isolate.go`, `fetch.go`) | `v2/mutation-audit` (defensive, `factory` lane) | Existing unit and conformance tests | Auth, audience, atespace, or fail-closed checks that no test actually enforces. |
| **Egress and push-guard evasion** (`egress-scan`, `push-guard`, `public_content.py`) | Adversarial payload generator (encoding, 512 KiB boundary splits, Unicode/JSON escaping, packfile edge cases) | Canary secret is always blocked; `perf_fuzz` stays under the 2-second deadline | Betterleaks and secret-scanner evasion paths or parser DoS inputs before an injected agent finds them. |
| **AuthZ, JWT, and RLS boundaries** (`factory-artifacts` RLS, `factory-observe`, `broker-meter`, `temporal-server` SPIFFE auth, `bosun` private notes/apps) | Structured principal, token, and query generator | Principal A never reads Principal B or `factory-intsec`; `broker` never moves budget; `mesh-zone:` prefix never grants zone access | Confused-deputy bugs, missing audience checks, and SQL row-policy gaps. |
| **SSRF, sanitizer, and parser hardening** (`bosun-fetch`, `bosun-pdf`, `discord/render`, `review/rules.go` `Includes:`) | URL, DNS, redirect, HTML, PDF, and path-traversal generators | Never connect to private or special ranges; never escape repo root (`FACT-9`); stay within CPU and memory bounds (`perf_fuzz` via Cachegrind/DHAT) | IPv6 or redirect SSRF bypasses, `..` traversal in rule includes, decompression and CPU bombs. |
| **Prompt-quoting and control-marker escapes** (`review/prompt.go`, `discord/note_tools.go`, `bosun-fetch/sanitize.go`) | Adversarial markdown, diff, HTML, and Unicode generators | Untrusted text never breaks quoting delimiters, injects hidden control comments (`<!-- factory-review -->`, `<!-- bosun-fr-status -->`), or leaves invisible characters | Deterministic structural `review-injection` and control-marker spoofing at zero LLM cost. |

## 7. Applying the loop to existing, third-party, and new services

### Existing homelab services (Go, Python, Rust, TypeScript)

Wrap existing services at the process and loopback boundary so they benefit without a sans-IO rewrite:

| Target class | Homelab examples | Best experiment modes | Boundary |
| --- | --- | --- | --- |
| **Stateful control planes** | `v2/worker` delivery/stop, `broker-meter` ([`bridge_stateful_test.go`](../projects/session-mesh/homelab/broker-meter/bridge_stateful_test.go)), `broker/meshmeter` ([`meter_fuzz_test.go`](../projects/factory/broker/meshmeter/meter_fuzz_test.go)), `t3-ate`, `factory-github-receiver`; security-boundary state (`factory-artifacts` grants, `temporal-server` auth) runs under `mode: security` in `factory-intsec` | `fault` + `fuzz` (`security` for auth/grant boundaries) | Seeded Go simulator or Rust TCP fault proxy + linearizability and TLA+ invariants |
| **Parsers, scanners, renderers** | Non-security renderers and parsers (`discord/render`, `clinical-calc` [`fuzz_test.rs`](../projects/clinical-calc/rust/tests/fuzz_test.rs), `trips/ingest`) run `perf`/`fuzz`/`perf_fuzz`; security scanners and fetchers (`egress-scan`, `push-guard`, `bosun-fetch`, `bosun-pdf`) run `perf` in `factory` and evasion/SSRF fuzzing under `mode: security` in `factory-intsec` | `perf` + `fuzz` + `perf_fuzz` (`security` for scanners/fetchers) | CLI or in-process harness + Cachegrind/DHAT + coverage feedback |
| **Checked-in `perf` contracts (code files)** | `discord/render`, `egress-scan`, `v2/worker/review`, and the Go files of `reviewer/eval` (`basis.go`, `prompt.go`, `precheck_*.go`, and siblings) | `perf` + mutation audit | `v2/mutation-audit` against offline unit Gate 1 (`skills/*.md` in `reviewer/eval` stays covered by public and private holdout defect rubrics) |

### Third-party services and upstream-first forks

This fits the upstream-first policy in [`docs/forks.md`](forks.md) for `everystate`, `ate-mesh`, `gvisor`, `substrate`, and external dependencies:

- **Differential fuzzing (`fuzz`):** generate structured inputs with Ephyra and compare two implementations (for example `everystate` vs Java TLC, `ate-mesh` Envoy module vs control-plane reference, or current release vs upgrade candidate). Any divergence shrinks to a minimal upstream bug report with a replay seed.
- **Fault-proxy qualification (`fault`):** place an unmodified third-party service (tracker, database client, queue, or S3 backend) behind the Rust loopback TCP fault proxy during upgrade evaluation to test retry, idempotency, and partial-write handling before rollout.
- **Worst-case input hunting (`perf_fuzz`):** hill-climb a Rust input generator to maximize Cachegrind cycles or heap allocations on an upstream parser, then submit the fix upstream.

### New products and services (greenfield, ideal in Rust)

Build new services so the experiment orchestrator works from PR 1:

1. **Sans-IO core:** keep state transitions in a pure `Step(now, event) -> Vec<Effect>` module with a thin I/O driver (`turmoil` for async Rust network simulation).
2. **One harness, multiple engines:** write properties in `ephyra` or `bolero` so the same suite runs fast seeded tests in `pr-checks`, inductive generator optimization in `ExperimentWorkflow`, and `kani` bounded proofs on critical helpers.
3. **Contract from PR 1:** check in an `experiment.yaml` (starting with `fuzz` or `fault`, then `perf`) alongside the service so idle elastic budget continuously hardens it.

## 8. Required changes in Factory v2

| Path | Change |
| --- | --- |
| [`projects/factory/v2/mutation-audit/`](../projects/factory/v2/mutation-audit/README.md) | Add a check selector (`--check unit`) and `broker_replay` offline-unit support so `reviewer/eval`'s Go `editable_paths` can be audited without calling live models, plus an explicit guard-audit target mode for security files outside `experiment.yaml` (including `turn-agent/isolate.go`). |
| [`projects/factory/v2/worker/experiment/contract.go`](../projects/factory/v2/worker/experiment/contract.go) | Add optional `Mode` (`perf`, `fuzz`, `fault`, `security`), `OnInvariantFailure`, `ProfileKind`, `PostWinSweep`, `BenchmarkGate.SingleArm`, and `BenchmarkGate.MinDeltaAbs` with strict validation and backward-compatible defaults (`perf`). |
| [`projects/factory/v2/worker/experiment/ratchet.go`](../projects/factory/v2/worker/experiment/ratchet.go) | Support single-arm scoring against stored `best_metrics`, `min_delta_abs` comparisons, and zero-baseline handling when `target_value: 0` or `min_delta_abs` is set. |
| [`projects/factory/v2/worker/experiment/trial.go`](../projects/factory/v2/worker/experiment/trial.go), [`workflows/experiment.go`](../projects/factory/v2/worker/workflows/experiment.go), and `turn-agent/evaluate.go` | Support `bug_found` outcome (twice-replay verification on unmodified `main`, shrunk `BUG_REPORT_JSON` capture, immediate workflow halt without incrementing plateau, budget reclaim) and `post_win_sweep` execution on `best_sha` before PR creation. |
| [`projects/factory/v2/worker/experiment/profile.go`](../projects/factory/v2/worker/experiment/profile.go) and `skills/` | Accept `coverage_profile_v1` and `mutant_profile_v1` alongside `cachegrind_profile_v1`, and add embedded explorer skills for generator fuzzing, fault simulation, and security testing. |
| [`projects/factory/v2/worker/author/perf_orchestrator.go`](../projects/factory/v2/worker/author/perf_orchestrator.go) and [`workflows/perf_orchestrator.go`](../projects/factory/v2/worker/workflows/perf_orchestrator.go) | Generalize contract discovery, `bug_found` cooldown (wait until `target_area` changes on `main`), and keyed `HOME` issue filing in `Todo` under shared elastic budget (`tenant=homelab/factory-pool/perf`) and busy-area locks, keeping Temporal replay version gates. |
| `projects/factory/v2/worker/intsec/` | Wire `mode: security` `ExperimentWorkflow` runs in Temporal namespace `factory-intsec`, storing shrunk PoCs only in `factory-intsec-bundles` and filing verified findings into the private INTSEC tracker project (`HOME-2946`). |
| [`projects/factory/v2/worker/review/skills/evaluation_integrity.md`](../projects/factory/v2/worker/review/skills/evaluation_integrity.md) | Require `v2/mutation-audit` checks on editable Go/Rust code files for `perf` contracts and immutable fault-interface boundaries plus held-out mutant splits for `fuzz` and `fault` contracts. |
| [`projects/factory/v2/seeds/evaluator/BUILD`](../projects/factory/v2/seeds/evaluator/BUILD) | Package `v2/mutation-audit`, the Rust TCP fault proxy, and the profile bridge into `evaluator-v2`. |

## 9. Phased rollout

Rollout validates the mutation audit and one fault-simulation pilot before changing `PerfOrchestratorWorkflow`.

| Slice | Tracking | Depends on | Scope | Exit gate |
| --- | --- | --- | --- | --- |
| **1. Editable-path mutation audit** | [HOME-2933](https://factory-plan.jomcgi.dev/factory/issue/HOME-2933) (`HOME-2936` shipped runner) | None | Extend [`projects/factory/v2/mutation-audit/`](../projects/factory/v2/mutation-audit/README.md) with a `--check` selector for `broker_replay` unit-only audits and an explicit guard-audit mode (for security files outside `experiment.yaml`), wire `mutation_audit_test` onto `discord/render`, `egress-scan`, `v2/worker/review`, and the Go `editable_paths` of `reviewer/eval`, and update `evaluation_integrity.md`. | Audit runs reproducibly on all four targets, reports surviving mutants per file, and fails when a synthetic bug survives Gate 1. |
| **2. Seeded fault-simulation pilot** | [HOME-2934](https://factory-plan.jomcgi.dev/factory/issue/HOME-2934) | None | Build one `SIM_SEED` swarm-fault simulator and a current-schema `experiment_contract_v1` contract (using existing fields only, with `target_value: 0` if minimizing `surviving_mutants`, locked fault-injector interface in `immutable_paths`, evaluator-salted 70/30 mutant split, and held from autonomous perf scheduling until Slice 3 lands) on `v2/worker` work-item delivery; update `state-machines.json`. | Deterministic simulator reproduces failures from `SIM_SEED`, runs zero-flake in `evaluator-v2` via manual `worker experiment start`, and beats baseline on a synthetic missing-branch test. |
| **3. Generalized config-driven orchestrator** | [HOME-2935](https://factory-plan.jomcgi.dev/factory/issue/HOME-2935) | `HOME-2933`, `HOME-2934`, `HOME-2822` | Extend `experiment_contract_v1` (additive fields, deployed before new contracts), `ratchet.go` (`single_arm`, `min_delta_abs`, zero-baseline), `ExperimentWorkflow` (`bug_found` halt + cooldown + keyed `HOME` filing in `Todo`), `PROFILE_JSON` coverage/mutant feedback, and `post_win_sweep`. | Replay tests and TLA+ specs verify `perf` backward compatibility, single-arm and absolute-delta ratcheting, deterministic `bug_found` halt and deduplication, `post_win_sweep` PR gating, and shared budget and area locks. |
| **4. Rust TCP fault proxy and Ephyra/LibAFL bridge** | Follow-on | `HOME-2935` | Package the Rust loopback TCP fault proxy, linearizability checker, and Ephyra/LibAFL coverage bridge in `evaluator-v2`; add one existing-service fault contract and one third-party differential fuzz contract (`everystate` or `ate-mesh`). | Unmodified service fails cleanly under injected TCP fault with a deterministic seed, and differential fuzzing runs offline in Systrap. |
| **5. Adversarial security loop on `factory-intsec`** | [HOME-2946](https://factory-plan.jomcgi.dev/factory/issue/HOME-2946) | `HOME-2935`, `HOME-2507` | Enable `mode: security` contracts in Temporal namespace `factory-intsec` (`intsec-runner`, `intsec-apply`, `factory-artifacts-intsec`, `factory-intsec-bundles`, zero trace relay), filing verified PoCs privately into INTSEC; pilot on `egress-scan` evasion, `bosun-fetch` SSRF, or `review/prompt.go` quoting. | Verified bypass files privately into INTSEC with a shrunk replay PoC in `factory-intsec-bundles`, leaves zero public traces or `HOME` descriptions, and halts cleanly into cooldown. |
| **6. New-service Rust template** | Follow-on | Slice 4 | Provide a starter template with a sans-IO core, `turmoil`, `ephyra`/`bolero`, `everystate`, and a PR-1 `experiment.yaml`. | Template passes `pr-checks` and completes a baseline `ExperimentWorkflow` run without custom glue. |

## 10. Decisions

Recorded on [HOME-2935#comment-42954](https://factory-plan.jomcgi.dev/factory/issue/HOME-2935#comment-42954) (2027-01-01):

1. **Borrow patterns, do not adopt Turbofan as a runtime:** Keep Temporal and CloudNativePG for orchestration and state; adopt Turbofan's mutation checks, `SIM_SEED` swarm-fault simulation, and two-tier seed sweeps.
2. **Pilot before generalizing:** Ship `HOME-2933` (editable-path mutation audit) and `HOME-2934` (single-target Go fault-simulation pilot) before generalizing `PerfOrchestratorWorkflow`.
3. **One generic experiment orchestrator:** Evolve `PerfOrchestratorWorkflow` and `ExperimentWorkflow` into one config-driven loop supporting `perf` and `fault` modes under shared scheduling, budget, and area locks.

Recorded on [HOME-2935#comment-42966](https://factory-plan.jomcgi.dev/factory/issue/HOME-2935#comment-42966) (2027-01-01):

4. **Unify Ephyra-style inductive fuzzing with `fault`:** Treat `fuzz` (generator hill-climbing against immutable properties) and `fault` (fault-schedule hill-climbing against immutable invariants) as configurations of the same two-outcome evaluator and `PROFILE_JSON` feedback loop.

Recorded on [HOME-2935#comment-43050](https://factory-plan.jomcgi.dev/factory/issue/HOME-2935#comment-43050) (2027-01-01):

5. **`bug_found` halts into cooldown with embedded reproducer:** Verified `bug_found` halts `ExperimentWorkflow`, reclaims unused budget, waits until `target_area` changes on `main`, and embeds a bounded reproducer (<= 4 KiB) directly in the `HOME` issue description (or privately in `factory-intsec-bundles` for `security`).
6. **Deterministic count ratcheting:** Add `single_arm: true` and `min_delta_abs` (plus `target_value: 0` handling) in `ratchet.go` so deterministic count metrics do not re-run baselines or fail at zero.
7. **Anti-Goodharting on editable harnesses:** Lock fault/action interfaces in `immutable_paths` and use a deterministic 70/30 visible/held-out mutant split between Gate 2 and `post_win_sweep`.
8. **Scoped toolkit:** Build on the shipped `projects/factory/v2/mutation-audit/` runner (`HOME-2936`), adding type-aware Go filtering (`go/ast` or `gremlins`) only if non-compiling mutants prove noisy, and start the Slice 4 Rust fault proxy at TCP byte and connection faults only.
9. **Locked Slice 3 defaults:** Use additive optional fields on `experiment_contract_v1` (deploying the worker parser before checking in new contracts), route non-security `bug_found` issues into `Todo` for `FactoryOrchestratorWorkflow`, and keep `tenant=homelab/factory-pool/perf` until Slice 3 is live and stable.
10. **Security lane split:** Defensive guard mutation audits run in the standard `factory` lane; adversarial `mode: security` experiments against `main` run strictly inside `factory-intsec` and file findings privately into INTSEC (`HOME-230`, `HOME-2946`).
