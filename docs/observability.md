# Observability

The factory home cluster has two telemetry paths:

- **Local metrics and alerts.** Prometheus stores metrics for Grafana at
  `factory-grafana.jomcgi.dev`. Alertmanager sends firing alerts through
  alert-relay to the homelab Discord channel.
- **Honeycomb.** One OpenTelemetry Collector chart
  (`projects/home-cluster/platform/otel-collector/chart/`, applied with `values.yaml` then
  `values-factory.yaml`) runs a trace gateway, a node DaemonSet (pod logs,
  filtered k3s API audit events, Discord turn summaries and node metrics),
  and a cluster agent for API server metrics and Kubernetes events.

The GKE hub collector, its Honeycomb trigger and the monolith health alerts
retired with the hub (HOME-262); tag `hub-final` keeps them.

## Signal paths

```mermaid
graph LR
    SVC[factory connector, broker, reviewer] -->|OTLP traces| GW[collector gateway]
    GW -->|OTLP over HTTP| H[Honeycomb]
    PODS["/var/log/pods"] -->|warn+ lines, discord turns| LA[node DaemonSet]
    AUDIT["/var/log/k3s-audit"] -->|filtered audit| LA
    NODE[host, Cilium, Hubble metrics] --> LA
    LA -->|factory-k8s-logs, factory-metrics| H
    API[API server, events] --> CA[cluster agent] -->|factory-metrics, factory-k8s-events| H
    PROM[Prometheus rules] --> AM[Alertmanager] --> AR[alert-relay] --> D[Discord]
```

The collector exports over OTLP/HTTP (`honeycomb.protocol: "http"`).

## Traces first

Record work in code we write as spans with attributes describing the operation and its outcome. Use logs for startup, crashes and third-party components.

The factory broker follows this rule. With tracing on, its relays write no per-request log line: the actor, status and outcome go on the relay span. The [factory collector sampling policy](../projects/home-cluster/platform/otel-collector/chart/values-factory.yaml) keeps every error trace, every trace lasting at least 10 seconds, and every trace with a span whose `factory.lifecycle` attribute is `pr_head_delivery` or `review_transition`. Traces outside these rules are sampled at a baseline rate of 0.1%, so most fast successful relay requests leave no per-request record. Joe accepted this ([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-510#comment-7036)). Grant manager log lines written during a traced relay request, such as a failed refresh after a backend 401, move to HOME-649 ([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-510#comment-7476)).

## Trace admission is deny-by-default

`allowedServices` defaults to an empty list in `values.yaml`. Read
`values-factory.yaml` for the factory allowlist.

While the list is empty the rendered collector has:

- no `otlp` receiver
- no traces pipeline
- no container or Service ports for OTLP gRPC on 4317 or OTLP HTTP on 4318

With an empty list, a connection attempt to either OTLP port fails because the
collector has no listener. See the [OTLP receiver template](../projects/home-cluster/platform/otel-collector/chart/templates/configmap.yaml#L38-L48).

Admitting a service is a one-line `allowedServices` override in
the cluster’s values file, using the exact OpenTelemetry `service.name`. A non-empty
allowlist renders the OTLP receiver, trace pipeline, ports, allowlist filter, and
tail sampler. The workload must also configure its exporter endpoint.

With a non-empty list, any workload that can reach the receiver can connect.
If traces are missing after a successful export, check the span’s resource
attribute `service.name` against `allowedServices`. The collector
[drops each span with a missing or unlisted name](../projects/home-cluster/platform/otel-collector/chart/templates/configmap.yaml#L80-L89).

The factory gateway accepts only traces, and only from the `factory-connector`, `factory-broker`, `factory-reviewer` and `factory-run` pods and the kagent controller. The gateway retains Homelab Discord `factory.run` spans for run-ID verification, including successful calls below the latency threshold. Actor pods have no route to it. A Codex harness sends its spans to the kagent controller over its control plane route. The controller accepts them only from a verified actor, keeps an attribute allowlist, sets `service.name` to `kagent-harness` and `kagent.session.id` to the actor's Session, and exports them to the gateway (`kagent.config.runtimeDefaults.traceRelay`, HOME-862). Before sampling, the factory collector deletes `gen_ai` prompt, completion, message, system instruction and tool call argument and result attributes from spans and span events. Token counts, model names and tool names remain.

## Pod logs

A node-level log agent (a DaemonSet in the same chart, enabled by
`logs.enabled` in `values-factory.yaml`) tails `/var/log/pods` for the
namespaces in `logs.namespaces`, less `logs.excludeNamespaces`, and exports
warning-and-above lines directly to the Honeycomb `factory-k8s-logs` dataset,
using the same ingest key as the gateway. `values-factory.yaml` also runs two
narrower pipelines to `factory-k8s-logs`: `logs/audit` tails filtered k3s API
audit events from `/var/log/k3s-audit`, and `logs/discord-turns` ships
INFO-level `"discord turn"` records from `factory-discord/discord-bridge`.
The DaemonSet sends directly to Honeycomb, so it opens no OTLP logs path for
workloads.

The Honeycomb environment makes one dataset per `service.name`, up to 100
datasets. So every pod log line gets the logs dataset name as its
`service.name`, and all pod logs land in one dataset. Group by
`k8s.workload.name` (the app label, else the owning workload, else the
container) to split them by workload.

Levels come from JSON `level`/`severity`/`levelname` fields, a leading level
token on plain-text lines (Python, zap console, Envoy, logfmt), or, for lines
with no level at all, an error/traceback heuristic whose matches are marked
`log.level_source=heuristic`. The general pod-log pipeline drops everything
below WARN at the node. Lines carrying `trace_id` pivot to the trace
datasets; pod logs from excluded namespaces, and lines below WARN outside
`logs/discord-turns`, stay only in the pod logs.

## Alerting

Prometheus evaluates the rule files in
[`projects/home-cluster/platform/prometheus/resources/rules/`](../projects/home-cluster/platform/prometheus/resources/rules/README.md),
one rule group in each file. `<group>.md` there lists the alerts of the group.
The [Alerts section](../projects/home-cluster/README.md#alerts) of the
factory cluster README gives the Discord path and the runbooks.

## Configuration

- Collector chart and default admission policy:
  `projects/home-cluster/platform/otel-collector/chart/values.yaml`
- Factory overrides, trace allowlist, sampling, pod-log namespaces and
  scrape jobs: `projects/home-cluster/platform/otel-collector/chart/values-factory.yaml`
- Prometheus, Alertmanager and alert-relay:
  `projects/home-cluster/platform/prometheus/`

## Factory health

`https://factory-data.jomcgi.dev/health.json` holds the factory's composite
health as static data, refreshed every 2 minutes and cached for 60 s
([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-260#comment-3909)).
See [factory-public](../projects/factory-public/README.md#factory-health).
`FactoryHealthUnhealthy` and `FactoryHealthStale` alert on its `status` and
`generatedAt`
([runbook](../projects/home-cluster/README.md#factoryhealthunhealthy-factoryhealthstale)).
