# Capacity forecast architecture

```mermaid
flowchart LR
    history[Prometheus history] --> worker[Timestral worker]
    worker --> scrape[Prometheus scrape]
    scrape --> grafana[Grafana]
    history -- "7-day p99 and peak" --> recommender[Weekly recommender]
    scrape -- "7-day scores" --> recommender
    recommender -- "one line per container" --> log[Job log]
    recommender -. "staged off" .-> issue[HOME issue]
```

The worker requests up to seven days of memory at five-minute intervals.
A chart profile names a namespace and workload, a memory target query, and
optional observed signals. A target can return one workload series or
one series per pod. Signals join on pod name or apply to the whole
workload when they have no pod label. Each query accepts up to 32 series.

The reviewer profile tracks the largest pod. The Codex profile forecasts
each pod using that pod's preceding CPU usage as an optional signal. Both
match no pod since commit `03a9ee777b` removed the two pools on 2026-12-15.
The Hindsight profile forecasts the API pod from memory alone. In the week to
2026-12-23 that pod used 335 MiB at the median and 402 MiB at the peak, with
samples for 67% of the week. Its 3 GiB limit leaves room for bursts.
Each batch publishes six five-minute p90 predictions and a rolling p90
baseline. Missing observations stay missing. A missing or sparse optional
signal leaves the memory-only prediction available. A profile can set the
minimum number of samples. Reviewers retain the 72-sample default. Codex
starts forecasting after six samples so replacements appear in about
30 minutes. The latest memory sample must be present in either case.

Prometheus rules in `capacity-shadow.yml` score all three profiles every five
minutes. Reviewer series omit the `pod` label, while Codex and Hindsight score
each pod separately. The rules align 30-minute budgets for `timestral`,
`baseline`, and `forecast` against observed working set. They record
exceedances, wasted headroom (`clamp_min(due_budget - observed, 0)`), and
sample-weighted seven-day rollups per workload. The Grafana `capacity-advisor`
dashboard compares the seven-day exceedance rate and wasted headroom across all
three workloads.

The CPU-only image contains pinned model weights and their license. The
worker reads Prometheus and serves metrics over a cluster-local Service.
It has no Kubernetes credentials and changes no workload resources.

A failed query or forecast costs one signal, one pod or one profile until the
next batch, and the log gives the reason. Two cases have no log line: a pod
without a sample in the newest slot, and a budget that is not a finite number.
A profile without a query stops the start. A batch without any forecast still
counts as a batch, because a restart does not help while Prometheus is down.
`/healthz` fails when no batch ended in the last 15 minutes. The kubelet restarts
the worker about five minutes later. `capacity_forecast_last_batch_age_seconds`
shows the age of the last batch.

CI publishes the image and chart before Argo CD can deploy the chart.
Activation also requires the Prometheus scrape job and both Prometheus
network policy allowances. Allow the worker to query Prometheus on 9090
and Prometheus to scrape the worker Service on 8080.
After rollout, verify that Prometheus scrapes the worker and receives all
six Timestral horizons. Check the 30-minute comparison after its first
target observation arrives.

## Backtest

`backtest_test.py` runs the pinned weights through the worker's code in CI. It
forecasts three synthetic pods for a week each: one with steady memory use, one
that drifts, and one with a daily cycle. Each pod is one day old at its first
forecast, because in the week to 2026-12-23 no live pod reached seven days.

The test fails if the pinball loss of the 30-minute budget is more than 3% above
the loss of the pinned weights. The test prints each loss. After a deliberate
change to the model, set the limits from that output.

It does not cover the CPU signal of the `homelab-codex` profile, and it says
nothing about a live workload. The shadow scores do that.

## Shadow verdict

The shadow did not pass its gate in the week to 2026-12-23
([evidence](https://factory-plan.jomcgi.dev/factory/issue/HOME-1933#comment-36674)).
Only Hindsight had scores. Timestral exceeded its budget less often there, and
it wasted more headroom.

HOME-1933 asks for less wasted headroom than the baseline at an equal or lower
exceedance rate. The weekly recommender tests that with six rules. The shadow
passes only if all of them hold:

| Rule | Reason |
| --- | --- |
| Timestral scored at least 99% of the slots that the baseline scored | It must not look better because it skipped the hard slots. |
| Both policies scored at least 12 of 14 half-days | Less data is no evidence. A half-day counts from 72 slots that both scored, all pods together. |
| Timestral exceeds its budget in at most 15% of slots | Its target is 10%. A correct forecast passes in about 99 of 100 weeks. |
| It exceeds at most 2 points more often than the baseline | The rates of two equal forecasts differ by about 2 points in a week. |
| It wastes less headroom than the baseline, at 95% confidence | This is the gain that HOME-1933 asks for. |
| It has less pinball loss than the baseline | The other rules ignore the size of a miss. This loss counts a missing byte as nine unused bytes. |

**Why.** Seven-day averages alone show a winner by chance. Errors last for
hours, so 2,016 slots hold far fewer independent samples. The comparisons use
only slots that both policies scored, and the 95% test counts each half-day as
one sample. In a simulation, averages alone passed a forecast that saves nothing
in 45 to 49% of the weeks. These rules passed it in 0 to 6%, and they passed a
correct forecast in 73 to 100%.

Without the last rule, a correct forecast that drops to zero for 30 minutes a day
passed in 70 to 98% of the weeks. With the rule, it passed in none. The rule has
no 95% test, because one half-day with a very large gain makes that range too
wide. In the week to 2026-12-23, Timestral's loss was 71% lower after one step of
64 MiB, and its upper bound was still above zero.

**Limits.** The percentages come from the same simulation.

- An error that lasts as long as a pod looks like a gain for the whole week. With
  such errors, a forecast that saves nothing passed in up to 21% of the weeks.
  One pass is weak evidence if one pod lived through that week.
- The loss is a balance, so savings can pay for a short failure. A correct
  forecast that drops to zero for five minutes a day passed in up to 96%.
- A large step in the memory widens the range of the headroom rule. In a week
  with one step, a correct forecast passed in 27 to 99%.

## Weekly recommender

The CronJob `capacity-recommender` runs every Thursday at 00:15 UTC, when all 14
half-days of the gate are complete. It proposes a memory request for each
container in `recommender.workloads`: the seven-day 99th percentile of the
largest pod plus `margin`, rounded up to 32 MiB. The percentile reads one sample
in five minutes and ignores the highest 100 minutes of the week. A smaller
request must therefore also cover the peak of all samples. A peak alone never
raises a request. The workload's `min` and `max` and the live memory limit bound
it.

```mermaid
flowchart TD
    samples[Seven days of samples] --> any{Any sample?}
    any -- no --> error[error: stale entry]
    any -- yes --> weak{A reason to hold?}
    weak -- yes --> hold[hold]
    weak -- no --> large{"Change above 15% and 128 MiB?"}
    large -- no --> keep[keep]
    large -- yes --> change[change]
    change --> gate{"Filing on and gate passed?"}
    gate -- no --> log[Job log only]
    gate -- yes --> issue[HOME issue in Backlog]
```

The Job holds a change in five cases:

- Less than 90% of the week's five-minute slots have a sample.
- No running pod shows a memory request.
- The running pods have different requests.
- The container would shrink, and it had an OOM kill in the seven days. The
  first exit after a kill also counts, because the pod reports the kill until
  then.
- The container would shrink to `max`, and its peak was higher.

**Why.** The forecasts do not set the request. They reach 30 minutes ahead, and
a request in Git stays for weeks. The 99th percentile plus 10% is the rule for
steady services since
[HOME-142](https://factory-plan.jomcgi.dev/factory/issue/HOME-142).

**Which workloads.** The list holds steady services only. The working set counts
file cache, which the kernel drops when a pod needs the memory. An idle coder
worker showed 5 GiB on 2026-12-18. Commit `2fa7bbef6d` sizes the worker pools
from anonymous and shared memory, which Prometheus does not collect.

Seven days can also be a quiet week. On 2026-12-23 this method gave 416 MiB for
the `factory-db` primary, which used up to 1,022 MB in early December
([HOME-1257](https://factory-plan.jomcgi.dev/factory/issue/HOME-1257)). The
issue text therefore asks the coder to read why the present request was set.

**Failures.** The Job fails when it cannot read Prometheus in seven attempts.
`CronJobNotSucceeding` then fires two hours after the due time. Argo CD shows
the app as `Degraded` until the next weekly success, and `ArgoCDAppStuck` fires.
A stale entry is a row in the report and does not fail the Job.

**Filing.** It is staged off behind `recommender.filing.enabled`. It needs a
Secret with an itsaplan agent key, and tracker ingress for this Job. An issue has
the title `Lower the memory request of <namespace>/<container>`, or the same with
`Raise`. The Job searches HOME for both titles, archived issues included. An
issue that a person archived while it was open counts as canceled. The first row
that fits decides:

| Issue for the container | The Job |
| --- | --- |
| In Todo or a started state | Writes nothing. A person took it. A change in the other direction waits until the issue closes. |
| Canceled for this direction, and no newer issue is completed | Writes nothing. A person refused the change. |
| In Backlog | Replaces the title and the text, whoever wrote them |
| None of these | Creates an issue in Backlog |

The Job never opens a second issue while a container has an open one, because the
two could contradict each other. It does not find an issue that a person renamed
or moved to another project.

A week without a proposed change writes nothing, so an open issue can go out of
date. Its text tells the coder to stop 14 days after the measurement.

The Job has no Kubernetes credentials. A pull request changes the request in the
file that `source` names.

## Trust boundaries

| Component | Untrusted input | Credentials held |
| --- | --- | --- |
| Forecast worker | Prometheus memory samples | None |
| Weekly recommender | Prometheus samples | None. With filing on, an itsaplan agent key |

## Direction

| Direction | Tracks | State |
| --- | --- | --- |
| File a HOME issue for each recommended change | [HOME-1934](https://factory-plan.jomcgi.dev/factory/issue/HOME-1934) | `staged off` behind `recommender.filing.enabled` |
