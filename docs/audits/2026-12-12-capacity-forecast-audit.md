# Capacity forecast audit, 12 December 2026

Citations refer to the [reviewed revision](https://github.com/jomcgi-org/homelab/tree/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/capacity-forecast). Paths below are relative to `projects/capacity-forecast/`. The scorecard citations use the deployed [capacity-shadow.yml](https://github.com/jomcgi-org/homelab/blob/9fc68acec42b00466b6d09e577a2e3722aad9d8f/projects/home-cluster/platform/prometheus/resources/rules/capacity-forecast/capacity-shadow.yml), which `scorecard.rules` links to. The review establishes code behavior. The frequency of each trigger in production is unknown.

The `profiles` in `chart/values.yaml:7-26` track the largest reviewer pod, each Codex pod and each Hindsight API pod. Only Codex supplies a CPU feature. In `worker.py:223-230`, `main` loads Timestral weights locally. In `worker.py:97-115`, `forecast_points` emits six five-minute p90 budgets and repeats the trailing daily p90 across those horizons.

## High priority

### Compare policies on the same observations

The `capacity:workload_pod_memory_due_budget_bytes` rules check issue time for the daily p90 and linear forecast. They check target time for Timestral and select only its 30-minute horizon (`scorecard.rules:45-96`). A missed scrape can remove Timestral from a slot where both other policies have budgets.

The exceedance ratio and mean surplus each divide by the policy's own scored count (`scorecard.rules:97-137`). If Timestral misses peaks, its exceedance ratio can look better because it scored easier slots. Even equal counts need not represent the same observations.

Keep the independent coverage counts. Add comparison rollups restricted to slots with all three budgets and an observation for the same workload and pod. Test two slots in promtool. Omit Timestral during the peak. Expect one paired observation per policy and two independent baseline observations.

## Medium priority

### Require recent coverage for the worker baseline

In `worker.py:74-108`, `aligned_history` preserves gaps as NaN. The gate in `forecast_points` counts finite samples across seven days and requires a finite final value. The baseline percentile uses only the last 288 slots. With 71 reviewer samples older than a day and one current sample, the worker publishes that single value as the daily p90. The scorecard baseline requires 72 samples inside the day (`worker.py:18-20,38-39`, `scorecard.rules:45-58`).

Gate the worker baseline on finite samples within its own window. Replay that sparse history and expect zero baseline points. Add 71 recent samples and expect six baseline points.

### Detect partial reviewer memory sums

The reviewer target and observation rule sum available container series before selecting the largest pod (`chart/values.yaml:7-12`, `scorecard.rules:5-20`). If a sidecar series disappears while its main container remains, both sums can stay finite. The freshness checks in `read_history` and `forecast_points` accept that partial observation (`worker.py:62-71,91-95`). Both model inputs and measured demand can understate memory.

Compare reporting containers with expected running containers before summing. Test two running containers with constant usage. Mark the sidecar series stale. Expect the incomplete pod to drop out until both series return.

### Give replay an explicit forecast origin

In `worker.py:54-81,151-180`, `read_history` ends each query at the input boundary. `aligned_history` rejects later timestamps. `collect_profiles` joins observed features by pod, with a fallback for shared signals. The Codex CPU expression uses a trailing five-minute rate (`chart/values.yaml:15-22`). These inputs show no direct use of future observations in the deployed profiles.

In replay, `main` uses the last target sample as the forecast origin. The optional timestamp controls only expiry in `render_metrics` (`worker.py:119-131,231-245`). If an evaluator supplies an earlier display time as a historical cutoff, later memory and CPU samples can enter that evaluation.

Add a separate replay origin and trim both inputs to it. Append a spike after the origin to both series. With a recording model, assert identical input arrays and target timestamps before and after the append.

## Low priority

### Identify budgets above feasible memory

In `worker.py:104-115`, `forecast_points` skips nonfinite budgets and floors negative values at zero. The linear rule also floors its prediction at zero (`scorecard.rules:59-70`). Neither calculation checks a memory ceiling. A finite forecast above available capacity can appear as a budget. The worker publishes metrics and has no Kubernetes credentials (`ARCHITECTURE.md:36-38`).

Keep raw predictions for scoring. Where a workload has a known ceiling, display an over-limit indicator alongside its budget. Test a 3 GiB forecast against a 2 GiB ceiling. Expect the indicator to fire and the scorecard to retain 3 GiB. Leave feasibility unknown when the ceiling is missing.
