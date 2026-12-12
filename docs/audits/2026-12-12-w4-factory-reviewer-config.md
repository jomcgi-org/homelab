# Factory reviewer configuration and verdict accounting

Source snapshot `368dd20570d5830e3776023ab16ff28082aaef4b`. Paths below are relative to `projects/factory/`. Timing values describe configured budgets. No production latency or failure rate was measured.

## The deployment selects the reviewer and the base commit supplies its rules

```mermaid
flowchart LR
  V[Helm values] -->|render| C[config.yaml]
  C -->|decode and validate| P[config.Parse]
  P -->|configure| E[review.Engine]
  B[Base commit] -->|supply policy| R[LoadRules]
  R -->|supply rules| E
  E -->|publish verdict| G[GitHub check]
  G -->|confirm write| M[ReviewsCompleted]
```

The chart builds one binding per repository, joins connector settings by name, applies reviewer overrides and stamps runtime provenance. It renders service endpoints, credential paths, concurrency, intervals and rule IDs into the same document. The ConfigMap and pod checksum derive from the same render. Startup reads the selected file before registering metrics, then passes the timing configuration to the engine. See `chart/templates/_reviewer.tpl:38-98`, `chart/templates/reviewer.yaml:2-7,31-45,157-163,193-198`, `reviewer/config/config.go:276-296` and `reviewer/cmd/reviewer/main.go:105-129,250-270`. The policy and completion edges are traced below.

## Startup contract and policy selection

- **Configuration errors surface at startup.** Load reads the environment-selected path or the default. Parse rejects unknown fields, requires broker and kagent endpoints and a positive reviewer App ID, and supplies defaults for token paths, GitHub, metrics and the check name. File and schema errors propagate before the health listener starts. The chart checks the rendered document against the service parser and exercises token and mount wiring. See `reviewer/config/config.go:276-332`, `reviewer/config/config_test.go:97-137`, `reviewer/cmd/reviewer/main.go:105-131`, `chart/reviewer_test.py:469-520,1737-1753`.
- **Omission and an empty list differ.** Each binding must identify a repository, base and agent. Parse rejects duplicate names and case-folded repository/base tuples. Nil gate, identity and context lists inherit copied defaults. Explicit empty lists survive, subject to the gate requiring an approver. Bad path patterns, negative diff limits, ambiguous check identities and a dependency on the review check itself fail parsing. See `reviewer/config/config.go:419-499` and `reviewer/config/config_test.go:30-121`.
- **Optional evidence has separate prerequisites.** Issue-linked bindings require an issue endpoint. Semgrep requires its own positive App ID and named check and defaults to a ten-minute wait. Arbiter settings validate durations, threshold/window ordering, proposer identity and separation from the binding agent. Its default answer budget is fifteen minutes and its observe-mode decision has a separate counter. See `reviewer/config/config.go:83-125,333-382,425-436`, `reviewer/config/config_test.go:139-235` and `reviewer/metrics/metrics.go:107-118`.
- **Policy reads share one revision.** LoadRules resolves the base once, reads its tree and fetches root and applicable ancestor rules at that commit. Renames contribute both paths. Missing root selects fallback rules. Recursive includes are deduplicated, cycles and excess depth produce notes, and file-count limits record unchecked inputs. If GitHub returns `ErrTooLarge`, the loader records the path as omitted. For a successful read, it clips content above the per-file limit, then omits the content if it still exceeds the remaining shared byte budget. Only retained bytes consume that budget. See `reviewer/review/rules.go:183-195,257-267` and `reviewer/review/rules_test.go:173-189`. Other read errors abort the load. Context documents have a separate byte budget. Tests exercise base selection, tree filtering and includes. See `reviewer/review/rules.go:18-68,140-229,234-267,279-288` and `reviewer/review/rules_test.go:62-110,173-210,346-396`.

## Timing, retries and cancellation

| Clock | What consumes the budget |
| --- | --- |
| Scheduler | Parser defaults are two concurrent reviews, a 30-second repository poll, 15-second task poll and 15-second resend interval. Zero selects defaults and negative values fail. Deployment values set the repair poll to ten minutes. See `reviewer/config/config.go:129-140,395-418` and `deploy/values.yaml:869-874`. |
| Review attempt | The engine checks elapsed preparation time against the attempt start, and unfinished task time against the recorded send time. The default is 45 minutes. A timeout requests cancellation. A no-report retry increments the attempt number, records progress and sleeps for the default five-minute backoff. The third exhausted attempt finishes with a no-report outcome. Three full task waits and two backoffs alone would take 145 minutes, excluding preparation and polling. See `reviewer/config/config.go:401-417`, `reviewer/review/prompt.go:17-20` and `reviewer/review/engine.go:2243-2302,2713-2723`. |
| Restart and quota | A restart uses the recorded attempt/task. A quota refusal parks the in-progress check and releases the worker without consuming an attempt. Missing send timestamps fall back to check start and then the current time. See `reviewer/review/engine.go:2176-2196,2210-2220`. |
| Cancellation | Shutdown preserves the in-progress check for reattachment. Superseded, closed and duplicate work gets a detached 30-second cleanup context shared by task cancellation and check completion. A missing task ID skips the remote cancel. A cancel error is recorded and completion is still attempted. See `reviewer/review/engine.go:3979-4005`. |

## Reading the metrics

The process creates a private Prometheus registry, adds process and Go collectors and exposes it on the configured listener at `/metrics`. A nil registerer constructs the instruments without exporting them. Listener failure is logged. See `reviewer/cmd/reviewer/main.go:123-139` and `reviewer/metrics/metrics.go:41-49,162-169`.

Count completed check writes by binding and conclusion. Gate changes and authorship waivers can contribute alongside model reviews. When GitHub rejects annotations with 422 the writer retries without annotations. A failed completion records a GitHub error and returns before incrementing completions. A successful write updates trace state and increments the counter. Consequently a completion count alone cannot answer how many PRs received a model review. See `reviewer/review/verdict.go:772-787,803-840`, `reviewer/review/authorapproved.go:65-80` and `reviewer/metrics/metrics.go:45-57`.

Use findings and withdrawals by severity and rule for report content. Unknown rule segments collapse to `other`. Separate series cover in-flight workers, enqueue decisions, API errors, observe-only decisions, session reuse, checker queue wait, task size and reported versus missing usage. Starvation gauges describe the last full poll, and oldest wait includes CI time. See `reviewer/review/engine.go:3890-3910` and `reviewer/metrics/metrics.go:53-97,107-161`.

## Ranked follow-ups

Impact and effort are engineering estimates. The suggested tests describe acceptance conditions for future changes.

| Rank | Impact / effort | Failure and evidence | Remediation and verification |
| --- | --- | --- | --- |
| 1 | High / small | A required check with a negative App ID and no status creator satisfies the exclusive-identity predicate. This accepts an unusable identity at startup, where the reviewer's own ID already requires a positive value. See `reviewer/config/config.go:309-311,490-496` and the invalid-file cases in `reviewer/config/config_test.go:97-121`. | Reject negative required-check IDs. Add parser cases for negative ID, positive ID alone and creator alone. |
| 2 | Medium / small | Strict field checking applies to the first YAML document. Parse decodes once and returns the validated configuration, so an appended policy document can silently have no effect. See `reviewer/config/config.go:290-297,490-500`. | Require EOF on a second decode. Exercise a valid document followed by comments, a second mapping and malformed trailing YAML. |
| 3 | Medium / small | Retry help describes another attempt following a failure. The increment precedes progress recording and cancellable backoff. Shutdown during that interval can count a retry before any replacement task runs. See `reviewer/metrics/metrics.go:67-71` and `reviewer/review/engine.go:2274-2300`. | Describe the counter as scheduled retries. Test cancellation during backoff and assert one scheduled retry and zero replacement sends. |
