# RFC 3: Value Delivery Orchestration on ate-mesh and Temporal

Status: Draft v1.0 (decisions locked in [HOME-2793](https://factory-plan.jomcgi.dev/factory/issue/HOME-2793#comment-40513))
Builds on: [RFC 1: Live Session Mesh](rfc-001-live-session-mesh.md), [RFC 1.1: Elixir/OTP and Envoy Implementation](rfc-001.1-elixir-envoy-implementation.md), [RFC 2: Wakeable Self-Parking Agents](rfc-002-wakeable-agents.md)

## 1. Problem and goals

Factory v2 schedules isolated Todo issues through `itsaplan-reconcile` with fixed limits (`MaxPerTick=1`, `MaxConcurrent=2`) and a flat Codex usage cutoff.
The scheduled `triage` pass stages no board snapshot and discards its output (`HOME-2509`).
Non-gated green PRs wait for a manual GitHub approval click (`HOME-1374`, `HOME-2522`), coders receive no issue comments (`HOME-2530`), and failed runs retry without a cap (`HOME-2548`).

Multi-PR features therefore require manual decomposition into sub-tickets, manual delegation of each ticket, and manual verification that merged PRs satisfy the parent goal.
`ate-mesh` and `broker-meter` provide two capabilities that replace this polling loop: live policy-governed agent messaging with self-parking wakes (RFC 2) and atomic hierarchical spend accounting (`MESH-10`, `FACT-12`).

This RFC defines a value-delivery system where top-level `HOME` Todo issues represent Features or Specs, hierarchical budgets allocate compute to the highest-priority work, and wakeable orchestrators decompose, coordinate, and verify outcomes while Temporal and apply workers keep all privileged writes.

### Goals

- Raise the human-curated `Todo` queue to Features and Specs (`parentId == null`) so the board stays lean and moving an issue to `Todo` authorizes execution.
- Keep a zero-overhead fast path for single-PR fixes without spawning a Feature Orchestrator.
- Enforce hard hierarchical microdollar budgets (`factory-pool`, `feature`, `wi`) in `broker-meter` alongside soft provider quota-window throttling from `factory-broker`.
- Use live `ate-mesh` peer discovery (`area:`, `feature:`, `task:`, `pr:`) to prevent overlapping edits, answer design questions, and surface `intsec` advisories early.
- Verify parent `Done when` criteria at the feature level and measure real cost per merged outcome.

### Non-goals

- Starting `Backlog` issues automatically without human promotion to `Todo`.
- Granting GitHub, tracker, or ledger write credentials to any model actor (`FACT-1`, `FACT-2`).
- Weakening GitHub merge gates, `pr-checks`, or independent Claude review (`FACT-11`).
- Replacing Temporal for multi-day workflow durability, push verification, or merge-queue recovery.

## 2. Invariants

Every implementation and deployment must uphold `MESH-1` through `MESH-12`, `FACT-1` through `FACT-12`, `WAKE-1` through `WAKE-6`, and the six rules below.

| ID | Rule |
| --- | --- |
| `VAL-1` | **Feature-level human queue:** Only top-level `HOME` issues (`parentId == null`) in `Todo` authorize Factory Orchestrator pickup. `Backlog` stays human-curated. Sub-issues (`parentId != null`) belong to their parent `FeatureWorkflow` and never start independently. |
| `VAL-2` | **Zero credentials in orchestrators:** `factory_orchestrator` and `orchestrator` actors hold no GitHub, tracker, push, or meter mutation credentials. Every external mutation passes through `author-apply` keyed intents. |
| `VAL-3` | **Conserved hierarchical budgets:** `Allocate`, `Transfer`, and `Reclaim` execute in one serialized PostgreSQL transaction, keep total child allocations within parent available funds, write an audit record (`MESH-10`, `MESH-12`), and refuse to mint funds above the parent cap. |
| `VAL-4` | **Dual-gate pacing:** `broker-meter` enforces hard microdollar envelopes per feature and work item. `factory-broker` exposes provider quota-window pressure as a soft throttle so non-urgent work yields before urgent fixes or review probes. |
| `VAL-5` | **Outcome verification before feature closure:** `FeatureWorkflow` moves its parent `HOME` issue to `Done` only after all required child tasks merge and a bounded Feature Acceptance Check verifies every item in the parent `Done when` checklist. |
| `VAL-6` | **Independent merge verdict:** Live `ask` and `reply` messages between `reviewer` and `coder` on `pr:` or `task:` topics are logged as untrusted context. `review-apply` computes `factory review` solely from the verified diff, required checks, and `Done when` criteria (`FACT-11`). |

## 3. System ownership and board model

Each layer owns one responsibility:

| Layer | Owns | Credentials held |
| --- | --- | --- |
| **itsaplan (`HOME`)** | Intent: lean backlog, Feature and Spec descriptions, `Done when` criteria, `## Choices` decisions | Tracker DB, S3, OIDC |
| **`ate-mesh` and `broker-meter`** | Live coordination (`peers`, `ask`, `notify`, `park`, `wake`) and conserved hierarchical spend envelopes | Mesh signing keys, `factory_mesh_meter` DB role |
| **Temporal and apply workers** | Durable multi-day state (`FactoryOrchestratorWorkflow`, `FeatureWorkflow`, `WorkItemWorkflow`), `push-guard`, GitHub PR and merge-queue operations, keyed tracker writes | Author and reviewer App tokens, `factory-coordinator` key, pod certificates |
| **GitHub** | `pr-checks`, `factory review`, human approval gates, merge queue | App installations |

```mermaid
flowchart LR
  BL["Backlog<br/>(human ideas)"] -->|Joe promotes| TD["Todo<br/>(top-level Features / Specs)"]
  TD -->|Factory Orchestrator<br/>funds and starts| IP["In Progress<br/>(FeatureWorkflow or fast-path WI)"]
  IP -->|sub-issues merged and<br/>Done-when verified| DN["Done"]

  subgraph FEAT["FeatureWorkflow (feature/HOME-N)"]
    FO["Feature Orchestrator<br/>topic: feature:HOME-N"]
    S1["Sub-issue A<br/>Coder 1 · area:session-mesh"]
    S2["Sub-issue B<br/>Coder 2 · area:factory/v2"]
    S3["Sub-issue C<br/>blocked_by A, B"]
    FO -->|creates or adopts| S1
    FO -->|creates or adopts| S2
    FO -->|starts on merge| S3
    S1 <-->|peer sync| S2
  end

  IP -.-> FEAT
```

### Lightweight Feature and Spec shape

Top-level `Todo` issues stay short enough to write from mobile:

- **Goal:** one to three sentences stating the user or operator outcome, or a link to an RFC on `main`.
- **Done when:** two to five verifiable checks proving the outcome works end to end.
- **Constraints or size hint (optional):** explicit non-goals, gated areas, or a size hint (`S`, `M`, `L`).

### Two execution paths

When a top-level (`parentId == null`) issue enters `Todo` without `human`, `needs-human`, `hold`, `security`, or `deferred` labels and without a human assignee:

1. **Fast path (single-PR fix):** If the issue is sized `S` or assessed as one PR, Factory Orchestrator skips `FeatureWorkflow` and funds one `WorkItemWorkflow` directly under `tenant=homelab/factory-pool/wi=<HOME-N>`.
2. **Feature path (multi-PR spec):** Factory Orchestrator allocates `tenant=homelab/factory-pool/feature=<HOME-N>` and starts `FeatureWorkflow` with a parked Feature Orchestrator on `feature:<HOME-N>`.
   - If the parent already has native `parentId` sub-issues (such as `HOME-2782` through `HOME-2785` under `HOME-2781`), the Feature Orchestrator adopts them instead of creating duplicates.
   - If the parent has no sub-issues, the Feature Orchestrator runs one bounded Spec-to-Plan turn against `main`. When the spec is clear, it creates `parentId` sub-issues with `blocks` links and non-overlapping `area:` scopes. When a material trade-off is open, it posts `## Choices`, assigns Joe (`needs-human`), and parks before spending coder budget.

## 4. Dual-gate hierarchical budgeting

### Account tree in `broker-meter`

`factory_v2.mesh_meter_accounts` already enforces atomic `Reserve` and `Settle` under a serialized PostgreSQL transaction and refills daily budgets once per UTC day (`mesh_meter_refill_accounts`).
Extend the table with an `allocated bigint NOT NULL DEFAULT 0 CHECK (allocated >= 0 AND used + allocated <= funded)` column and a parent reference so every envelope obeys `VAL-3`:

```text
tenant=homelab/factory-pool                          (daily rolling budget)
  ├── tenant=homelab/factory-pool/feature=HOME-2793  (Feature Orchestrator envelope)
  │     ├── .../feature=HOME-2793/wi=HOME-2794       (Coder envelope, child 1)
  │     └── .../feature=HOME-2793/wi=HOME-2795       (Coder envelope, child 2)
  └── tenant=homelab/factory-pool/wi=HOME-2801       (Fast-path single-PR Coder)
```

### `mesh.v1.MeterService` extensions

Add four idempotent, audited RPCs to `projects/session-mesh/proto/mesh/v1/meter.proto` and `projects/session-mesh/homelab/broker-meter/`:

| RPC | Arguments | Effect (single PostgreSQL transaction) |
| --- | --- | --- |
| `Allocate` | `request_id`, `parent_path`, `child_path`, `amount_units`, `reason` | Checks `parent.funded - parent.used - parent.allocated >= amount_units`; increments `parent.allocated`; creates or credits `child.funded`; writes audit record. |
| `Transfer` | `request_id`, `from_path`, `to_path`, `amount_units`, `reason` | Moves unspent available funds between two accounts under a shared ancestor (or parent to child top-up) while preserving total funding across the tree. |
| `Reclaim` | `request_id`, `child_path`, `parent_path`, `reason` | Returns `child.funded - child.used - child.allocated` to `parent` (decrements `child.funded` and `parent.allocated`) when a work item or feature ends. |
| `GetBalance` | `path` | Returns `{funded, used, allocated, available, daily_budget, refilled_at}`. |

Only `author-apply` (and `factory-broker` for `Reserve` and `Settle`) holds permission to call these RPCs.
Model actors never call `Allocate`, `Transfer`, or `Reclaim` directly (`VAL-2`).

### Dual-gate provider quota pacing

Codex and Claude run on subscription windows alongside microdollar accounting.
`factory-broker` exposes a read-only `GET /quota/pressure` endpoint returning each provider's rolling window utilization percentage, `warning`, `exhausted`, and `shed_until`.
Factory Orchestrator uses both signals when deciding whether to fund new work:

| Issue priority | Microdollar gate (`broker-meter`) | Provider quota gate (`factory-broker`) |
| --- | --- | --- |
| `urgent` | Must fit in `factory-pool` available balance | Allowed below 90% window use and not `exhausted` |
| `high` | Must fit in `factory-pool` available balance | Allowed below 80% window use |
| `medium` or `low` | Must fit in `factory-pool` available balance | Allowed below 65% window use and not `warning` |

### Three-tier budget escalation

1. **Coder (`wi=<HOME-M>`):** Starts with a sized envelope (`S`, `M`, or `L`). If spend reaches zero, `factory-broker` rejects calls, the coder parks, and it sends a structured `ask` to its parent orchestrator naming what failed, what remains, and why extra funds will finish the task.
2. **Feature Orchestrator (`feature=<HOME-N>`):** May approve child top-ups up to 2x the child's initial envelope from its own feature balance via `author-apply` (`Transfer`), or cancel/split the child task.
3. **Factory Orchestrator (`factory-pool`):** When a Feature Orchestrator needs more than its feature envelope or more than a 2x child top-up, it sends an `ask` on `ate-mesh`. Factory Orchestrator can reclaim or transfer funds from lower-priority or unstarted feature envelopes within `factory-pool`.
4. **Human escalation (`human_operator`):** Only when `factory-pool` cannot satisfy the request inside the daily ceiling does Factory Orchestrator post `## Choices` and assign Joe.

## 5. Temporal workflows and orchestrator intent bridge

### `FeatureWorkflow`

Workflow ID: `feature/{binding}/{project}/{issue_key}`.
Runs in Temporal namespace `factory` on `author-runner` and `author-apply`.

```mermaid
stateDiagram-v2
  [*] --> Plan: allocated feature envelope
  Plan --> AwaitChoice: spec ambiguous, Choices posted
  AwaitChoice --> Plan: Joe picks choice or steers
  Plan --> Execute: sub-issue DAG synced
  Execute --> Execute: child merged, failed, or top-up ask
  Execute --> Verify: all required sub-issues merged
  Verify --> Execute: gap found and budget remains
  Verify --> Done: Done-when verified, Reclaim unspent budget
  AwaitChoice --> Stopped: operator stop or cancel
  Execute --> Stopped: operator stop or budget ceiling refused
  Stopped --> [*]: stop children, Reclaim unspent budget
  Done --> [*]
```

- **Long-lived parked actor:** `FeatureWorkflow` starts one wakeable `orchestrator` actor on `orchestrator-v2` (RFC 2, 7d `parked_ttl`). Temporal wakes it on child terminal events, budget escalation asks, or `human_operator` steer signals, and deletes it when the feature reaches `Done` or `Stopped`.
- **Child dispatch:** For each unblocked sub-issue (`blocks` satisfied and `area:` free), `FeatureWorkflow` requests `author-apply` to allocate the child envelope and start `WorkItemWorkflow` with `FeatureKey` set so the coder joins `feature:<HOME-N>`.

### `FactoryOrchestratorWorkflow`

Workflow ID: `factory-orchestrator/{binding}`.
A singleton Temporal workflow (with `ContinueAsNew` at 2,000 events or 15 MiB) that wakes on:

- a periodic heartbeat (default 60 minutes),
- a `FeatureCompleted` or `WorkItemCompleted` signal,
- a `BudgetEscalation` signal from a `FeatureWorkflow`, or
- a `HumanSteer` update from Joe (`human_operator`).

Each wake stages a bounded portfolio snapshot into `factory-artifacts`: top-level `Todo` and `In Progress` `HOME` issues, active `ate-mesh` `peers` by `area:`, `broker-meter` balances, `factory-broker` quota pressure, and a 14-day cost-per-outcome summary.
The `factory_orchestrator` actor commits structured intents to `result.json`, and `author-apply` validates and executes them.

### `author-apply` orchestrator intent bridge

Actors never hold external credentials (`VAL-2`).
`author-apply` reads committed `result.json` bundles from `factory-artifacts`, validates manifest digests and zone rules, and executes only these bounded intents:

| Intent | Allowed zones | Guardrails enforced by `author-apply` |
| --- | --- | --- |
| `sync_subtasks` | `orchestrator` | Creates or updates `parentId` sub-issues and `blocks` links under its own feature only; idempotent via keyed upsert; never touches human-assigned issues. |
| `start_feature` | `factory_orchestrator` | Verifies target is top-level (`parentId == null`), in `Todo`, unlabelled with hold/human/security/deferred, and passes dual-gate budget and quota checks. |
| `start_work_item` | `factory_orchestrator`, `orchestrator` | Allocates child envelope (`Allocate`) and starts `WorkItemWorkflow`; `orchestrator` may start only its own `parentId` sub-issues. |
| `transfer_budget` | `factory_orchestrator`, `orchestrator` | Calls `broker-meter` `Transfer`; caps `orchestrator` at 2x child initial funding inside its feature; caps `factory_orchestrator` at `factory-pool`. |
| `request_human_choice` | `factory_orchestrator`, `orchestrator` | Posts `## Choices` comment or update on the parent issue, applies `needs-human`, and assigns Joe. |
| `close_feature` | `orchestrator` | Requires all required child sub-issues to be `Done` and a verified acceptance report; moves parent to `Done` and calls `Reclaim`. |

## 6. Live coordination and value telemetry

### Agent-to-agent coordination flows

- **Area conflict avoidance:** Before starting a second feature or child task, orchestrators query `peers(topic: {kind: "area", key: "<prefix>"})` and defer overlapping work until the active peer clears that area.
- **Parallel coder sync:** Sibling coders under one feature share `feature:<HOME-N>` and exchange interface details over `ask` and `notify` instead of colliding in the merge queue.
- **Live review dialogue:** A reviewer on `pr:<num>` wakes the parked coder directly to clarify intent or request a targeted fix, while `review-apply` computes the merge verdict independently (`VAL-6`).
- **Early security advisories:** `intsec` queries `peers(topic: {kind: "area", ...})` on confirmed findings and sends neutral `security-audit` notifications directly to active or parked coders and orchestrators (`WAKE-6`).
- **Direct human steering:** Joe (`human_operator`) messages a parked Feature Orchestrator or coder from T3 or Discord to pivot scope, pause a slice, or override priority without closing and restarting PRs (`HOME-2519`).

### Cost-per-outcome telemetry and retiring stubbed passes

Because `broker-meter` settles actual microdollars against `feature=<HOME-N>` and `wi=<HOME-M>`, `author-apply` and `broker-meter` export per-outcome metrics:

- settled microdollars per merged PR and per closed feature,
- post-push review rounds per merged PR (rework ratio),
- abandoned or timed-out spend ratio, and
- first-pass `Done when` verification rate (`HOME-2511`).

Factory Orchestrator reads a compact 14-day summary on each planning wake to calibrate `S`, `M`, and `L` envelope sizing and surface chronic rework hotspots.
Once Slice 4 is live, `FactoryOrchestratorWorkflow` replaces the stubbed `triage` schedule (`HOME-2509`).

## 7. Phased rollout

Slice 1 and Slice 2 can run in parallel with RFC 2 Slices 1 through 3 (`HOME-2782` through `HOME-2784`).
Slice 3 depends on Slice 1, Slice 2, and RFC 2 Slice 3 (`HOME-2784`).
Slice 4 depends on Slice 3 and RFC 2 Slice 4 (`HOME-2785`).

| Slice | Tracking | Scope | Exit gate |
| --- | --- | --- | --- |
| **1. Unblock autonomous single-item landing** | [HOME-2794](https://factory-plan.jomcgi.dev/factory/issue/HOME-2794) | Auto-queue green non-gated PRs (`HOME-1374`, `HOME-2522`), read issue comments from `/feed` (`HOME-2530`), and cap failed-run retries (`HOME-2548`). | A delegated non-gated `Todo` item opens a PR, sees issue comments, enters the merge queue without manual approval, and moves to `Done` on merge; a forced failure stops at the retry cap. |
| **2. Conserved hierarchical budgets** | [HOME-2795](https://factory-plan.jomcgi.dev/factory/issue/HOME-2795) | Add `allocated` column, `Allocate`, `Transfer`, `Reclaim`, and `GetBalance` to `mesh.v1.MeterService` and `broker-meter`, add `GET /quota/pressure` to `factory-broker`, and bind `WorkItemWorkflow` to `wi=<HOME-N>` accounts. | Postgres and TLA+ conservation tests prove concurrent `Allocate`, `Transfer`, `Reserve`, and `Reclaim` never exceed parent funding (`VAL-3`); live `WorkItemWorkflow` settles spend and reclaims unspent funds on exit. |
| **3. `FeatureWorkflow` and Feature Orchestrator** | [HOME-2796](https://factory-plan.jomcgi.dev/factory/issue/HOME-2796) | Implement `FeatureWorkflow`, the `author-apply` orchestrator intent bridge, Spec-to-Plan decomposition (and adoption), `<= 2x` child top-ups, and Feature Acceptance Checks (`VAL-5`). | Live pilot feature with two parallel sub-issues decomposes or adopts tasks, coordinates coders on `feature:`, verifies `Done when` after both PRs merge, closes the parent `Done`, and reclaims unspent budget. |
| **4. Factory Orchestrator portfolio loop** | [HOME-2797](https://factory-plan.jomcgi.dev/factory/issue/HOME-2797) | Deploy `FactoryOrchestratorWorkflow` on `factory_orchestrator`, pull top-level `Todo` items (`VAL-1`) with `area:` peer conflict checks and dual-gate pacing (`VAL-4`), wire cross-feature reallocation, export cost-per-outcome metrics, and retire stubbed `triage` (`HOME-2509`). | Moving a top-level spec into `Todo` triggers automatic sizing, area-safe dispatch (fast path for `S`, `FeatureWorkflow` for multi-PR), audited cross-feature reallocation under load, and fail-closed human escalation at the global cap. |

## 8. Decisions

Recorded on [HOME-2793](https://factory-plan.jomcgi.dev/factory/issue/HOME-2793#comment-40513) on 2026-12-28:

1. **Feature-level `Todo` queue:** Top-level `HOME` issues (`parentId == null`) in `Todo` represent approved Features or Specs. Moving a top-level issue into `Todo` authorizes Factory Orchestrator pickup without a separate `task-agent` delegation click. `Backlog` remains human-curated. Sub-issues (`parentId != null`) belong to their parent Feature Orchestrator, and single-PR fixes take a direct `WorkItemWorkflow` fast path.
2. **Dual-gate budgeting:** `broker-meter` enforces hard hierarchical microdollar envelopes (`factory-pool`, `feature`, `wi`) with conserved `Allocate`, `Transfer`, and `Reclaim` operations. `factory-broker` exposes provider quota-window pressure as a soft throttle so Factory Orchestrator paces non-urgent work when rolling windows tighten.
