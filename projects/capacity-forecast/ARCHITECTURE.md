# Capacity forecast architecture

```mermaid
flowchart LR
    history[Prometheus history] -- "7-day p99 and peak" --> recommender[Weekly recommender]
    recommender -- "one line per container" --> log[Job log]
    recommender -. "staged off" .-> issue[HOME issue]
```

The project is one CronJob. The names `capacity-forecast` of the project, the
chart and the namespace come from a forecast worker that is gone.

**Why no forecast.** A Timestral 5M worker published p90 memory forecasts in
shadow, next to a rolling p90 baseline. In the week to 2026-12-23 it did not pass
its gate: it exceeded its budget less often, and it wasted more headroom
([evidence](https://factory-plan.jomcgi.dev/factory/issue/HOME-1933#comment-36674)).
By then only the Hindsight profile matched a pod. The worker, its model, its
rules and its dashboard were removed
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-2701#comment-38356)).

## Weekly recommender

The CronJob `capacity-recommender` runs every Thursday at 00:15 UTC. It proposes
a memory request for each container in `recommender.workloads`: the seven-day
99th percentile of the largest pod plus `margin`, rounded up to 32 MiB. The
percentile reads one sample in five minutes and ignores the highest 100 minutes
of the week. A smaller request must therefore also cover the peak of all samples.
A peak alone never raises a request. The workload's `min` and `max` and the live
memory limit bound it.

```mermaid
flowchart TD
    samples[Seven days of samples] --> any{Any sample?}
    any -- no --> error[error: stale entry]
    any -- yes --> weak{A reason to hold?}
    weak -- yes --> hold[hold]
    weak -- no --> large{"Change above 15% and 128 MiB?"}
    large -- no --> keep[keep]
    large -- yes --> change[change]
    change --> filing{"Filing on?"}
    filing -- no --> log[Job log only]
    filing -- yes --> issue[HOME issue in Backlog]
```

The Job holds a change in five cases:

- Less than 90% of the week's five-minute slots have a sample.
- No running pod shows a memory request.
- The running pods have different requests.
- The container would shrink, and it had an OOM kill in the seven days. The
  first exit after a kill also counts, because the pod reports the kill until
  then.
- The container would shrink to `max`, and its peak was higher.

**Why.** A request in Git stays for weeks, so a week of use sets it. The 99th
percentile plus 10% is the rule for steady services since
[HOME-142](https://factory-plan.jomcgi.dev/factory/issue/HOME-142).

**Which workloads.** The list holds steady services only. The working set counts
file cache, which the kernel drops when a pod needs the memory. An idle coder
worker showed 5 GiB on 2026-12-18. Commit `2fa7bbef6d` sizes the worker pools
from anonymous and shared memory, which Prometheus does not collect.

`source` names the file that sets the request. For a chart, `key` is the path to
the resources block in the Helm values. For a chart from another repository, `key`
is the path in the Argo CD Application, where a number selects a list item.
Three kinds of steady service stay out:

- Containers with one name and different requests in a namespace, because the Job
  holds them: `otel-collector` and the `worker` of the factory.
- Containers whose request is in a chart template, not in values:
  `inference/llama-server` and the factory's `receiver`.
- Containers below about 128 MiB of use and request, because no change passes the
  limit of 128 MiB.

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
| Weekly recommender | Prometheus samples | None. With filing on, an itsaplan agent key |

## Direction

| Direction | Tracks | State |
| --- | --- | --- |
| File a HOME issue for each recommended change | [HOME-1934](https://factory-plan.jomcgi.dev/factory/issue/HOME-1934) | `staged off` behind `recommender.filing.enabled` |
