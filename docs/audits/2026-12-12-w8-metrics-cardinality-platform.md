# Platform metrics cardinality audit

_The file links of this audit point to the code of its date. To follow them, open the audit [at commit `5df86f1f1f`](https://github.com/jomcgi-org/homelab/blob/5df86f1f1f714ddca46d3d18a16f3e0102df0f7e/docs/audits/2026-12-12-w8-metrics-cardinality-platform.md)._

Source revision `15cab9f2d9594bd45b32e8f6a668b368f22cd896`. The server evaluates every 30 seconds, reads a mounted rule glob and sends alerts to Alertmanager. Four Kustomize components populate the rule ConfigMap. The staged scrape group has a separate test target outside those components. [prometheus.yml L7–22](../../projects/home-cluster/platform/prometheus/resources/prometheus.yml#L7-L22) · [kustomization.yaml L23–29](../../projects/home-cluster/platform/prometheus/resources/kustomization.yaml#L23-L29) · [kustomization.yaml L56–60](../../projects/home-cluster/platform/prometheus/resources/kustomization.yaml#L56-L60) · [BUILD L23–48](../../projects/home-cluster/platform/prometheus/resources/BUILD#L23-L48)

## Scrape inventory

Target discovery determines endpoint count. Metric relabeling acts on samples from each endpoint. A keep filter on metric names still admits distinct label sets for each retained name. The node and cluster collector templates pass their configured jobs into separate receivers. [prometheus.yml L1–10](../../projects/home-cluster/platform/prometheus/resources/prometheus.yml#L1-L10) · [cluster-configmap.yaml L42–45](../../projects/home-cluster/platform/otel-collector/chart/templates/cluster-configmap.yaml#L42-L45) · [logs-configmap.yaml L137–140](../../projects/home-cluster/platform/otel-collector/chart/templates/logs-configmap.yaml#L137-L140)

### Prometheus server

| Job | Discovery or static endpoint | Sample relabel actions | Configuration |
|---|---|---|---|
| `alertmanager` | `alertmanager:9093` | None | [prometheus.yml L23–27](../../projects/home-cluster/platform/prometheus/resources/prometheus.yml#L23-L27) |
| `sync-healer` | `sync-healer.argocd:9091` | None | [prometheus.yml L27–30](../../projects/home-cluster/platform/prometheus/resources/prometheus.yml#L27-L30) |
| `prometheus` | `localhost:9090` | None | [prometheus.yml L30–37](../../projects/home-cluster/platform/prometheus/resources/prometheus.yml#L30-L37) |
| `kubelet-resource` | `node` | keep | [prometheus.yml L37–53](../../projects/home-cluster/platform/prometheus/resources/prometheus.yml#L37-L53) |
| `kubelet-cadvisor` | `node` | keep, drop, drop, drop | [prometheus.yml L53–80](../../projects/home-cluster/platform/prometheus/resources/prometheus.yml#L53-L80) |
| `kubelet` | `node` | keep | [prometheus.yml L80–96](../../projects/home-cluster/platform/prometheus/resources/prometheus.yml#L80-L96) |
| `kube-state-metrics` | `kube-state-metrics:8080` | None | [prometheus.yml L96–100](../../projects/home-cluster/platform/prometheus/resources/prometheus.yml#L96-L100) |
| `capacity-forecast` | `capacity-forecast.capacity-forecast.svc:8080` | None | [prometheus.yml L100–107](../../projects/home-cluster/platform/prometheus/resources/prometheus.yml#L100-L107) |
| `factory-health` | `health-exporter:8080` | None | [prometheus.yml L107–113](../../projects/home-cluster/platform/prometheus/resources/prometheus.yml#L107-L113) |
| `pushgateway` | `prometheus-pushgateway:9091` | None | [prometheus.yml L113–121](../../projects/home-cluster/platform/prometheus/resources/prometheus.yml#L113-L121) |
| `cloudflare` | `cloudflare-exporter:8080, cloudflare-exporter.cfgate-system.svc:8080, cloudflare-exporter.jomcgi-site-prod.svc:8080, cloudflare-exporter.factory-public.svc:8080` | None | [prometheus.yml L121–131](../../projects/home-cluster/platform/prometheus/resources/prometheus.yml#L121-L131) |
| `cilium-agent` | `pod` | None | [prometheus.yml L131–152](../../projects/home-cluster/platform/prometheus/resources/prometheus.yml#L131-L152) |
| `hubble` | `pod` | None | [prometheus.yml L152–173](../../projects/home-cluster/platform/prometheus/resources/prometheus.yml#L152-L173) |
| `cilium-operator` | `pod` | None | [prometheus.yml L173–198](../../projects/home-cluster/platform/prometheus/resources/prometheus.yml#L173-L198) |
| `kagent-controller` | `pod` | None | [prometheus.yml L198–226](../../projects/home-cluster/platform/prometheus/resources/prometheus.yml#L198-L226) |
| `egress-scan` | `pod` | None | [prometheus.yml L226–244](../../projects/home-cluster/platform/prometheus/resources/prometheus.yml#L226-L244) |
| `atelet` | `pod` | keep | [prometheus.yml L244–266](../../projects/home-cluster/platform/prometheus/resources/prometheus.yml#L244-L266) |
| `ate-api-server` | `pod` | keep | [prometheus.yml L266–291](../../projects/home-cluster/platform/prometheus/resources/prometheus.yml#L266-L291) |
| `hindsight` | `pod` | None | [prometheus.yml L291–313](../../projects/home-cluster/platform/prometheus/resources/prometheus.yml#L291-L313) |
| `factory-broker` | `pod` | None | [prometheus.yml L313–334](../../projects/home-cluster/platform/prometheus/resources/prometheus.yml#L313-L334) |
| `factory-review-broker` | `pod` | None | [prometheus.yml L334–355](../../projects/home-cluster/platform/prometheus/resources/prometheus.yml#L334-L355) |
| `factory-connector` | `pod` | None | [prometheus.yml L355–378](../../projects/home-cluster/platform/prometheus/resources/prometheus.yml#L355-L378) |
| `scotland-connector` | `pod` | None | [prometheus.yml L378–403](../../projects/home-cluster/platform/prometheus/resources/prometheus.yml#L378-L403) |
| `factory-runbook-heal` | `pod` | None | [prometheus.yml L403–425](../../projects/home-cluster/platform/prometheus/resources/prometheus.yml#L403-L425) |
| `factory-reaper` | `pod` | None | [prometheus.yml L425–449](../../projects/home-cluster/platform/prometheus/resources/prometheus.yml#L425-L449) |
| `factory-reviewer` | `pod` | None | [prometheus.yml L449–471](../../projects/home-cluster/platform/prometheus/resources/prometheus.yml#L449-L471) |
| `factory-discord-bridge` | `pod` | None | [prometheus.yml L471–492](../../projects/home-cluster/platform/prometheus/resources/prometheus.yml#L471-L492) |
| `cnpg` | `pod` | None | [prometheus.yml L492–518](../../projects/home-cluster/platform/prometheus/resources/prometheus.yml#L492-L518) |
| `garage` | `pod` | None | [prometheus.yml L518–540](../../projects/home-cluster/platform/prometheus/resources/prometheus.yml#L518-L540) |
| `ate-filesystem` | `pod` | None | [prometheus.yml L540–552](../../projects/home-cluster/platform/prometheus/resources/prometheus.yml#L540-L552) |
| `otel-collector` | `pod` | None | [prometheus.yml L552–566](../../projects/home-cluster/platform/prometheus/resources/prometheus.yml#L552-L566) |

### Collector receivers

| Job | Discovery or static endpoint | Sample relabel actions | Configuration |
|---|---|---|---|
| `cilium-agent` | `${env:K8S_NODE_IP}:9962` | keep | [values-factory.yaml L173–184](../../projects/home-cluster/platform/otel-collector/chart/values-factory.yaml#L173-L184) |
| `hubble` | `${env:K8S_NODE_IP}:9965` | keep | [values-factory.yaml L184–195](../../projects/home-cluster/platform/otel-collector/chart/values-factory.yaml#L184-L195) |
| `apiserver` | `endpointslice` | keep | [values-factory.yaml L236–258](../../projects/home-cluster/platform/otel-collector/chart/values-factory.yaml#L236-L258) |
| `apiserver-health` | `endpointslice` | keep | [values-factory.yaml L258–279](../../projects/home-cluster/platform/otel-collector/chart/values-factory.yaml#L258-L279) |
| `cilium-operator` | `pod` | keep | [values-factory.yaml L279–300](../../projects/home-cluster/platform/otel-collector/chart/values-factory.yaml#L279-L300) |

## Rule inventory and fixture coverage

Each entry links the expression and its enclosing rule. Fixture counts for alerts distinguish expected firing results from evaluations expecting silence. Recording-rule links identify fixture references, which can include indirect coverage. The test harness requires a sibling fixture per rule file and runs syntax and scenario checks. [rules_test.sh L11–35](../../projects/home-cluster/platform/prometheus/resources/rules_test.sh#L11-L35)

### rules/capacity-forecast/capacity-shadow.yml

ConfigMap entry [kustomization.yaml L9](../../projects/home-cluster/platform/prometheus/resources/rules/capacity-forecast/kustomization.yaml#L9).

| Rule | Expression and hold | Fixture evidence |
|---|---|---|
| [capacity-shadow.yml L7–22](../../projects/home-cluster/platform/prometheus/resources/rules/capacity-forecast/capacity-shadow.yml#L7-L22) `capacity:workload_pod_memory_working_set_bytes:max` | `max by (namespace) ( sum by (namespace, pod) ( max by (namespace, pod, container) ( container_memory_working_set_bytes{ job="kubelet-resource", namespace="factory-r-homelab-review", pod=~"homelab-reviewer-.*", container!="" } ) ) )` | No direct named assertion in [capacity-shadow_test.yml L1–274](../../projects/home-cluster/platform/prometheus/resources/rules/capacity-forecast/capacity-shadow_test.yml#L1-L274) |
| [capacity-shadow.yml L23–34](../../projects/home-cluster/platform/prometheus/resources/rules/capacity-forecast/capacity-shadow.yml#L23-L34) `capacity:workload_pod_memory_working_set_bytes:max` | `max by (namespace, pod) ( pod_memory_working_set_bytes{ job="kubelet-resource", namespace="factory-r-homelab", pod=~"(homelab-codex\|factory-agents)-.*" } )` | No direct named assertion in [capacity-shadow_test.yml L1–274](../../projects/home-cluster/platform/prometheus/resources/rules/capacity-forecast/capacity-shadow_test.yml#L1-L274) |
| [capacity-shadow.yml L35–46](../../projects/home-cluster/platform/prometheus/resources/rules/capacity-forecast/capacity-shadow.yml#L35-L46) `capacity:workload_pod_memory_working_set_bytes:max` | `max by (namespace, pod) ( pod_memory_working_set_bytes{ job="kubelet-resource", namespace="hindsight", pod=~"hindsight-[0-9a-f]+-[a-z0-9]+" } )` | No direct named assertion in [capacity-shadow_test.yml L1–274](../../projects/home-cluster/platform/prometheus/resources/rules/capacity-forecast/capacity-shadow_test.yml#L1-L274) |
| [capacity-shadow.yml L47–58](../../projects/home-cluster/platform/prometheus/resources/rules/capacity-forecast/capacity-shadow.yml#L47-L58) `capacity:workload_pod_memory_budget_bytes` | `quantile_over_time(0.9, capacity:workload_pod_memory_working_set_bytes:max[24h]) and on (namespace, workload, pod) ( (count_over_time(capacity:workload_pod_memory_working_set_bytes:max{workload!="homelab-codex"}[24h]) >= 72) or (count_over_time(capacity:workload_pod_memory_working_set_bytes:max{workload="homelab-codex"}[24h]) >= 6) ) and on (namespace, workload, pod) capacity:workload_pod_memory_working_set_bytes:max` | No direct named assertion in [capacity-shadow_test.yml L1–274](../../projects/home-cluster/platform/prometheus/resources/rules/capacity-forecast/capacity-shadow_test.yml#L1-L274) |
| [capacity-shadow.yml L59–72](../../projects/home-cluster/platform/prometheus/resources/rules/capacity-forecast/capacity-shadow.yml#L59-L72) `capacity:workload_pod_memory_budget_bytes` | `clamp_min(predict_linear(capacity:workload_pod_memory_working_set_bytes:max[2h], 1800), 0) and on (namespace, workload, pod) ( (count_over_time(capacity:workload_pod_memory_working_set_bytes:max{workload!="homelab-codex"}[2h]) >= 18) or (count_over_time(capacity:workload_pod_memory_working_set_bytes:max{workload="homelab-codex"}[2h]) >= 6) ) and on (namespace, workload, pod) capacity:workload_pod_memory_working_set_bytes:max` | No direct named assertion in [capacity-shadow_test.yml L1–274](../../projects/home-cluster/platform/prometheus/resources/rules/capacity-forecast/capacity-shadow_test.yml#L1-L274) |
| [capacity-shadow.yml L73–81](../../projects/home-cluster/platform/prometheus/resources/rules/capacity-forecast/capacity-shadow.yml#L73-L81) `capacity:workload_pod_memory_due_budget_bytes` | `capacity:workload_pod_memory_budget_bytes offset 30m and on (namespace, workload, pod, policy) (timestamp(capacity:workload_pod_memory_budget_bytes offset 30m) == time() - 1800)` | No direct named assertion in [capacity-shadow_test.yml L1–274](../../projects/home-cluster/platform/prometheus/resources/rules/capacity-forecast/capacity-shadow_test.yml#L1-L274) |
| [capacity-shadow.yml L82–96](../../projects/home-cluster/platform/prometheus/resources/rules/capacity-forecast/capacity-shadow.yml#L82-L96) `capacity:workload_pod_memory_due_budget_bytes` | `max by (namespace, workload, pod, policy) ( capacity_forecast_memory_budget_bytes{job="capacity-forecast",policy="timestral",horizon_seconds="1800"} offset 28m and (capacity_forecast_target_timestamp_seconds{job="capacity-forecast",policy="timestral",horizon_seconds="1800"} offset 28m == time() - (time() % 300)) or capacity_forecast_memory_budget_bytes{job="capacity-forecast",policy="timestral",horizon_seconds="1800"} offset 31m and (capacity_forecast_target_timestamp_seconds{job="capacity-forecast",policy="timestral",horizon_seconds="1800"} offset 31m == time() - (time() % 300)) )` | No direct named assertion in [capacity-shadow_test.yml L1–274](../../projects/home-cluster/platform/prometheus/resources/rules/capacity-forecast/capacity-shadow_test.yml#L1-L274) |
| [capacity-shadow.yml L97–104](../../projects/home-cluster/platform/prometheus/resources/rules/capacity-forecast/capacity-shadow.yml#L97-L104) `capacity:workload_pod_memory_budget_exceeded` | `( capacity:workload_pod_memory_due_budget_bytes - on (namespace, workload, pod) group_left capacity:workload_pod_memory_working_set_bytes:max ) < bool 0` | Reference [capacity-shadow_test.yml L17–269](../../projects/home-cluster/platform/prometheus/resources/rules/capacity-forecast/capacity-shadow_test.yml#L17-L269) |
| [capacity-shadow.yml L105–114](../../projects/home-cluster/platform/prometheus/resources/rules/capacity-forecast/capacity-shadow.yml#L105-L114) `capacity:workload_pod_memory_budget_surplus_bytes` | `clamp_min( capacity:workload_pod_memory_due_budget_bytes - on (namespace, workload, pod) group_left capacity:workload_pod_memory_working_set_bytes:max, 0 )` | Reference [capacity-shadow_test.yml L24–272](../../projects/home-cluster/platform/prometheus/resources/rules/capacity-forecast/capacity-shadow_test.yml#L24-L272) |
| [capacity-shadow.yml L115–123](../../projects/home-cluster/platform/prometheus/resources/rules/capacity-forecast/capacity-shadow.yml#L115-L123) `capacity:workload_pod_memory_budget_exceeded:ratio_7d` | `sum by (namespace, workload, policy) ( sum_over_time(capacity:workload_pod_memory_budget_exceeded[7d]) ) / sum by (namespace, workload, policy) ( count_over_time(capacity:workload_pod_memory_budget_exceeded[7d]) )` | Reference [capacity-shadow_test.yml L177–184](../../projects/home-cluster/platform/prometheus/resources/rules/capacity-forecast/capacity-shadow_test.yml#L177-L184) |
| [capacity-shadow.yml L124–132](../../projects/home-cluster/platform/prometheus/resources/rules/capacity-forecast/capacity-shadow.yml#L124-L132) `capacity:workload_pod_memory_budget_surplus_bytes:avg_7d` | `sum by (namespace, workload, policy) ( sum_over_time(capacity:workload_pod_memory_budget_surplus_bytes[7d]) ) / sum by (namespace, workload, policy) ( count_over_time(capacity:workload_pod_memory_budget_surplus_bytes[7d]) )` | Reference [capacity-shadow_test.yml L186–193](../../projects/home-cluster/platform/prometheus/resources/rules/capacity-forecast/capacity-shadow_test.yml#L186-L193) |
| [capacity-shadow.yml L133–137](../../projects/home-cluster/platform/prometheus/resources/rules/capacity-forecast/capacity-shadow.yml#L133-L137) `capacity:workload_pod_memory_budget_scored_samples:count_7d` | `sum by (namespace, workload, policy) ( count_over_time(capacity:workload_pod_memory_budget_exceeded[7d]) )` | Reference [capacity-shadow_test.yml L168–266](../../projects/home-cluster/platform/prometheus/resources/rules/capacity-forecast/capacity-shadow_test.yml#L168-L266) |

### rules/factory/codex.yml

ConfigMap entry [kustomization.yaml L9](../../projects/home-cluster/platform/prometheus/resources/rules/factory/kustomization.yaml#L9).

| Rule | Expression and hold | Fixture evidence |
|---|---|---|
| [codex.yml L9–22](../../projects/home-cluster/platform/prometheus/resources/rules/factory/codex.yml#L9-L22) `FactoryCodexQuotaLow` | `max by (grant, window) (factory_broker_grant_quota_used_percent) >= 90` for `5m` | 1 firing / 1 silent [codex_test.yml L15–18](../../projects/home-cluster/platform/prometheus/resources/rules/factory/codex_test.yml#L15-L18) |
| [codex.yml L23–41](../../projects/home-cluster/platform/prometheus/resources/rules/factory/codex.yml#L23-L41) `FactoryCodexQuotaExhausted` | `max by (grant) (factory_broker_grant_quota_exhausted) == 1` for `5m` | 3 firing / 1 silent [codex_test.yml L48–155](../../projects/home-cluster/platform/prometheus/resources/rules/factory/codex_test.yml#L48-L155) |
| [codex.yml L42–62](../../projects/home-cluster/platform/prometheus/resources/rules/factory/codex.yml#L42-L62) `FactoryCodexGrantNotReady` | `max by (grant) (factory_broker_codex_grant_state{state!="ready"}) == 1` for `10m` | 2 firing / 2 silent [codex_test.yml L73–104](../../projects/home-cluster/platform/prometheus/resources/rules/factory/codex_test.yml#L73-L104) |
| [codex.yml L63–78](../../projects/home-cluster/platform/prometheus/resources/rules/factory/codex.yml#L63-L78) `FactoryCodexQuotaReadingStale` | `(time() - max by (provider) (factory_broker_quota_observed_at_seconds{provider="codex"}) > 7200) or (absent(factory_broker_quota_observed_at_seconds{provider="codex"}) * 0)` for `15m` | 3 firing / 2 silent [codex_test.yml L178–226](../../projects/home-cluster/platform/prometheus/resources/rules/factory/codex_test.yml#L178-L226) |

### rules/factory/discord-gateway.yml

ConfigMap entry [kustomization.yaml L10](../../projects/home-cluster/platform/prometheus/resources/rules/factory/kustomization.yaml#L10).

| Rule | Expression and hold | Fixture evidence |
|---|---|---|
| [discord-gateway.yml L4–14](../../projects/home-cluster/platform/prometheus/resources/rules/factory/discord-gateway.yml#L4-L14) `BosunDiscordGatewayDisconnected` | `absent((up{job="factory-discord-bridge"} == 1) unless (factory_discord_gateway_connected{job="factory-discord-bridge"} == 0))` for `5m` | 2 firing / 7 silent [discord-gateway_test.yml L15–116](../../projects/home-cluster/platform/prometheus/resources/rules/factory/discord-gateway_test.yml#L15-L116) |
| [discord-gateway.yml L15–25](../../projects/home-cluster/platform/prometheus/resources/rules/factory/discord-gateway.yml#L15-L25) `BosunDiscordBridgeMissing` | `absent(up{job="factory-discord-bridge"} == 1)` for `5m` | 2 firing / 4 silent [discord-gateway_test.yml L41–78](../../projects/home-cluster/platform/prometheus/resources/rules/factory/discord-gateway_test.yml#L41-L78) |

### rules/factory/factory-connector-writer.yml

ConfigMap entry [kustomization.yaml L11](../../projects/home-cluster/platform/prometheus/resources/rules/factory/kustomization.yaml#L11).

| Rule | Expression and hold | Fixture evidence |
|---|---|---|
| [factory-connector-writer.yml L11–14](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector-writer.yml#L11-L14) `factory_connector:writer_held:max` | `(max(factory_connector_writer_epoch{job="factory-connector"}) or vector(0)) > bool 0` | Reference [factory-connector-writer_test.yml L39–81](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector-writer_test.yml#L39-L81) |
| [factory-connector-writer.yml L15–34](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector-writer.yml#L15-L34) `FactoryConnectorNoWriter` | `factory_connector:writer_held:max == 0` for `10m` | 2 firing / 5 silent [factory-connector-writer_test.yml L15–120](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector-writer_test.yml#L15-L120) |
| [factory-connector-writer.yml L35–48](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector-writer.yml#L35-L48) `FactoryConnectorWriterFlapping` | `avg_over_time(factory_connector:writer_held:max[1h]) < 0.7 and changes(factory_connector:writer_held:max[1h]) >= 8` for `10m` | 1 firing / 7 silent [factory-connector-writer_test.yml L18–123](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector-writer_test.yml#L18-L123) |

### rules/factory/factory-connector.yml

ConfigMap entry [kustomization.yaml L12](../../projects/home-cluster/platform/prometheus/resources/rules/factory/kustomization.yaml#L12).

| Rule | Expression and hold | Fixture evidence |
|---|---|---|
| [factory-connector.yml L4–13](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector.yml#L4-L13) `FactoryGuardedPushProbeFailed` | `factory_guarded_push_probe_failed == 1` | 1 firing / 2 silent [factory-connector_test.yml L18–45](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector_test.yml#L18-L45) |
| [factory-connector.yml L14–34](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector.yml#L14-L34) `FactoryGuardedPushCleanupOverdue` | `factory_guarded_push_cleanup_overdue > 0` | 1 firing / 0 silent [factory-connector_test.yml L33](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector_test.yml#L33) |
| [factory-connector.yml L35–51](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector.yml#L35-L51) `FactoryPlannerBreakerOpen` | `max by (schedule) (max_over_time(factory_connector_planner_breaker_open{job="factory-connector"}[20m])) == 1` for `24h` | 3 firing / 3 silent [factory-connector_test.yml L98–137](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector_test.yml#L98-L137) |
| [factory-connector.yml L52–62](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector.yml#L52-L62) `FactoryReaperFailing` | `time() - max by (loop) (factory_reaper_last_success_timestamp_seconds{job="factory-reaper"}) > 900` | 1 firing / 1 silent [factory-connector_test.yml L152–155](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector_test.yml#L152-L155) |
| [factory-connector.yml L63–73](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector.yml#L63-L73) `FactoryReaperMissing` | `absent(up{job="factory-reaper"} == 1)` for `15m` | 1 firing / 2 silent [factory-connector_test.yml L167–180](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector_test.yml#L167-L180) |
| [factory-connector.yml L74–84](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector.yml#L74-L84) `FactoryItsaplanOutage` | `max by (phase) (factory_connector_itsaplan_unavailable{job="factory-connector"}) == 1` for `10m` | 1 firing / 5 silent [factory-connector_test.yml L54–86](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector_test.yml#L54-L86) |

### rules/factory/factory-delivery.yml

ConfigMap entry [kustomization.yaml L13](../../projects/home-cluster/platform/prometheus/resources/rules/factory/kustomization.yaml#L13).

| Rule | Expression and hold | Fixture evidence |
|---|---|---|
| [factory-delivery.yml L8–23](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-delivery.yml#L8-L23) `FactoryIdleRoundsParked` | `sum(increase(factory_connector_idle_review_rounds_total{job="factory-connector"}[1h])) > 3` | 1 firing / 3 silent [factory-delivery_test.yml L16–40](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-delivery_test.yml#L16-L40) |
| [factory-delivery.yml L24–37](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-delivery.yml#L24-L37) `FactoryMergeQueueNeedsPerson` | `(sum(increase(factory_connector_merge_queue_removals_total{job="factory-connector",action=~"capped\|round_limit"}[1h])) or vector(0)) + (sum(increase(factory_connector_merge_queue_parks_total{job="factory-connector"}[1h])) or vector(0)) > 0` | 3 firing / 4 silent [factory-delivery_test.yml L55–107](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-delivery_test.yml#L55-L107) |
| [factory-delivery.yml L38–47](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-delivery.yml#L38-L47) `FactoryKagentSendRefused` | `time() - min(factory_connector_oldest_refused_send_timestamp_seconds{job="factory-connector"} > 0) > 3600` | 1 firing / 2 silent [factory-delivery_test.yml L126–147](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-delivery_test.yml#L126-L147) |

### rules/factory/factory-dispatch.yml

ConfigMap entry [kustomization.yaml L14](../../projects/home-cluster/platform/prometheus/resources/rules/factory/kustomization.yaml#L14).

| Rule | Expression and hold | Fixture evidence |
|---|---|---|
| [factory-dispatch.yml L5–14](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-dispatch.yml#L5-L14) `FactoryUnresolvedPRCreate` | `time() - min(factory_connector_oldest_pr_create_timestamp_seconds{job="factory-connector"} > 0) > 900` | 1 firing / 2 silent [factory-dispatch_test.yml L138–152](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-dispatch_test.yml#L138-L152) |
| [factory-dispatch.yml L15–18](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-dispatch.yml#L15-L18) `factory_connector:runnable_runs:max` | `max(factory_connector_runnable_runs{job="factory-connector"}) or vector(0)` | No direct named assertion in [factory-dispatch_test.yml L1–266](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-dispatch_test.yml#L1-L266) |
| [factory-dispatch.yml L19–39](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-dispatch.yml#L19-L39) `FactoryConnectorStalled` | `factory_connector:runnable_runs:max > 0 and min_over_time(factory_connector:runnable_runs:max[30m]) > 0 and factory_connector:runnable_runs:max offset 30m > 0 unless sum(increase(factory_connector_sends_total{job="factory-connector",outcome="accepted"}[30m])) > 0` | 2 firing / 8 silent [factory-dispatch_test.yml L59–121](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-dispatch_test.yml#L59-L121) |
| [factory-dispatch.yml L40–60](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-dispatch.yml#L40-L60) `FactoryNoRunnableWork` | `max(max_over_time(factory_connector_runnable_runs{job="factory-connector"}[20m])) == 0 and on() sum(max by (agent) (max_over_time(factory_connector_busy_runs{job="factory-connector"}[20m]))) < 8` for `2h` | 1 firing / 3 silent [factory-dispatch_test.yml L231–265](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-dispatch_test.yml#L231-L265) |
| [factory-dispatch.yml L61–76](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-dispatch.yml#L61-L76) `FactoryWorkerWaitNotHolding` | `sum by (outcome) (increase(factory_connector_worker_waits_total{job="factory-connector",outcome=~"timeout\|unknown"}[15m])) > 0` | 2 firing / 2 silent [factory-dispatch_test.yml L21–48](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-dispatch_test.yml#L21-L48) |
| [factory-dispatch.yml L77–90](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-dispatch.yml#L77-L90) `FactoryStuckTurnDeleteRefused` | `sum(increase(factory_connector_stuck_turns_total{job="factory-connector",step="refused"}[30m])) >= 3` for `15m` | 1 firing / 1 silent [factory-dispatch_test.yml L163–166](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-dispatch_test.yml#L163-L166) |
| [factory-dispatch.yml L91–105](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-dispatch.yml#L91-L105) `FactorySessionDeletesRefused` | `max(factory_connector_session_deletes_refused{job="factory-connector"}) > 0` for `15m` | 1 firing / 1 silent [factory-dispatch_test.yml L183–186](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-dispatch_test.yml#L183-L186) |
| [factory-dispatch.yml L106–116](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-dispatch.yml#L106-L116) `FactoryRecoveryHoldUnattested` | `max(factory_connector_oldest_recovery_hold_seconds{job="factory-connector"}) > 3600` for `5m` | 1 firing / 1 silent [factory-dispatch_test.yml L205–208](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-dispatch_test.yml#L205-L208) |

### rules/factory/factory-health.yml

ConfigMap entry [kustomization.yaml L15](../../projects/home-cluster/platform/prometheus/resources/rules/factory/kustomization.yaml#L15).

| Rule | Expression and hold | Fixture evidence |
|---|---|---|
| [factory-health.yml L23–47](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-health.yml#L23-L47) `FactoryHealthUnhealthy` | `max(factory_health_healthy) == 0 or (max(last_over_time(factory_health_healthy[15m])) == 0 and on() max(up{job="factory-health"}) == 0)` for `5m` | 12 firing / 4 silent [factory-health_30s_test.yml L28–140](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-health_30s_test.yml#L28-L140); 21 firing / 5 silent [factory-health_test.yml L23–271](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-health_test.yml#L23-L271) |
| [factory-health.yml L48–63](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-health.yml#L48-L63) `FactoryHealthStale` | `(time() - max(max_over_time(factory_health_generated_at_seconds[15m])) > 600) or (absent_over_time(factory_health_generated_at_seconds[15m]) * 0)` for `2m` | 6 firing / 5 silent [factory-health_test.yml L250–361](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-health_test.yml#L250-L361) |

### rules/factory/factory-semgrep-sync.yml

ConfigMap entry [kustomization.yaml L16](../../projects/home-cluster/platform/prometheus/resources/rules/factory/kustomization.yaml#L16).

| Rule | Expression and hold | Fixture evidence |
|---|---|---|
| [factory-semgrep-sync.yml L9–28](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-semgrep-sync.yml#L9-L28) `SemgrepSyncFailed` | `max by (namespace) ( kube_job_failed{job_name=~"factory-semgrep-sync-[0-9]+",condition="true"} == 1 and on (namespace, job_name) (kube_job_status_start_time == on (namespace) group_left max by (namespace) (kube_job_status_start_time{job_name=~"factory-semgrep-sync-[0-9]+"})) )` | 4 firing / 1 silent [factory-semgrep-sync_test.yml L23–66](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-semgrep-sync_test.yml#L23-L66) |

### rules/factory/factory-session-merge.yml

ConfigMap entry [kustomization.yaml L17](../../projects/home-cluster/platform/prometheus/resources/rules/factory/kustomization.yaml#L17).

| Rule | Expression and hold | Fixture evidence |
|---|---|---|
| [factory-session-merge.yml L9–19](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-session-merge.yml#L9-L19) `FactorySessionMergeUnclosed` | `max(factory_connector_session_merges_unclosed{job="factory-connector"}) > 0` for `15m` | 1 firing / 2 silent [factory-session-merge_test.yml L15–35](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-session-merge_test.yml#L15-L35) |

### rules/factory/kagent.yml

ConfigMap entry [kustomization.yaml L18](../../projects/home-cluster/platform/prometheus/resources/rules/factory/kustomization.yaml#L18).

| Rule | Expression and hold | Fixture evidence |
|---|---|---|
| [kagent.yml L9–21](../../projects/home-cluster/platform/prometheus/resources/rules/factory/kagent.yml#L9-L21) `kagent:suspend_timeouts:sum` | `sum by (pod) (rpc_client_call_duration_seconds_count{job="kagent-controller", rpc_method="substrate.ateapi.v1.Control/SuspendActor", rpc_response_status_code="DEADLINE_EXCEEDED"}) or 0 * group by (pod) (up{job="kagent-controller"} == 1)` | Reference [kagent_test.yml L32–147](../../projects/home-cluster/platform/prometheus/resources/rules/factory/kagent_test.yml#L32-L147) |
| [kagent.yml L22–53](../../projects/home-cluster/platform/prometheus/resources/rules/factory/kagent.yml#L22-L53) `KagentSuspendTimedOut` | `kagent:suspend_timeouts:sum > 0 and on (pod) ( increase(kagent:suspend_timeouts:sum[1h]) > 0 or time() - process_start_time_seconds{job="kagent-controller"} < 3600 )` | 9 firing / 11 silent [kagent_test.yml L22–200](../../projects/home-cluster/platform/prometheus/resources/rules/factory/kagent_test.yml#L22-L200) |
| [kagent.yml L54–82](../../projects/home-cluster/platform/prometheus/resources/rules/factory/kagent.yml#L54-L82) `KagentSessionsWedged` | `count( max by (session, executor) (cnpg_quiescence_pending{job="cnpg", namespace="kagent-pg"} == 1) and on (session, executor) max by (session, executor) (cnpg_quiescence_pending{job="cnpg", namespace="kagent-pg"} offset 45m == 1) ) > 0` for `5m` | 1 firing / 3 silent [kagent_test.yml L221–239](../../projects/home-cluster/platform/prometheus/resources/rules/factory/kagent_test.yml#L221-L239) |
| [kagent.yml L83–97](../../projects/home-cluster/platform/prometheus/resources/rules/factory/kagent.yml#L83-L97) `AteActorSuspendFailed` | `sum(increase(ate_actor_lifecycle_operation_duration_seconds_count{job="ate-api-server", ate_actor_operation_name="suspend", error_type!=""}[15m])) > 0` | 1 firing / 2 silent [kagent_test.yml L254–269](../../projects/home-cluster/platform/prometheus/resources/rules/factory/kagent_test.yml#L254-L269) |
| [kagent.yml L98–123](../../projects/home-cluster/platform/prometheus/resources/rules/factory/kagent.yml#L98-L123) `IntsecPoolNoAcceptedSend` | `( max by (pool) (cnpg_intsec_attempted_at) > max by (pool) (cnpg_intsec_accepted_at) ) or ( max by (pool) (label_replace( kube_job_status_start_time{namespace="factory",job_name=~"factory-intsec-(audit\|triage)-[0-9]+"} and on (namespace, job_name) (kube_job_failed{namespace="factory",condition="true"} == 1), "pool", "$1", "job_name", "factory-(intsec-(audit\|triage))-[0-9]+" )) > max by (pool) ( cnpg_intsec_accepted_at or label_replace( kube_cronjob_status_last_successful_time{namespace="factory",cronjob=~"factory-intsec-(audit\|triage)"}, "pool", "$1", "cronjob", "factory-(intsec-(audit\|triage))" ) ) )` for `1h` | 2 firing / 6 silent (`promql_expr_test` on `ALERTS` + `alert_rule_test`) [kagent_test.yml L283–358](../../projects/home-cluster/platform/prometheus/resources/rules/factory/kagent_test.yml#L283-L358) |

### rules/factory/review-session-deletes.yml

ConfigMap entry [kustomization.yaml L19](../../projects/home-cluster/platform/prometheus/resources/rules/factory/kustomization.yaml#L19).

| Rule | Expression and hold | Fixture evidence |
|---|---|---|
| [review-session-deletes.yml L4–14](../../projects/home-cluster/platform/prometheus/resources/rules/factory/review-session-deletes.yml#L4-L14) `FactoryReviewSessionDeletesFailing` | `sum by (binding) (increase(factory_reviewer_kagent_errors_total{call="delete_session"}[2h])) > 20` for `2h` | 1 firing / 1 silent [review-session-deletes_test.yml L14–17](../../projects/home-cluster/platform/prometheus/resources/rules/factory/review-session-deletes_test.yml#L14-L17) |

### rules/factory/reviewer-github.yml

ConfigMap entry [kustomization.yaml L20](../../projects/home-cluster/platform/prometheus/resources/rules/factory/kustomization.yaml#L20).

| Rule | Expression and hold | Fixture evidence |
|---|---|---|
| [reviewer-github.yml L4–15](../../projects/home-cluster/platform/prometheus/resources/rules/factory/reviewer-github.yml#L4-L15) `FactoryReviewerGitHubFailing` | `sum by (binding) (increase(factory_reviewer_github_errors_total{call="pull_request_heads"}[15m])) > 30` for `15m` | 1 firing / 1 silent [reviewer-github_test.yml L15–18](../../projects/home-cluster/platform/prometheus/resources/rules/factory/reviewer-github_test.yml#L15-L18) |

### rules/factory/reviewer-quota.yml

ConfigMap entry [kustomization.yaml L21](../../projects/home-cluster/platform/prometheus/resources/rules/factory/kustomization.yaml#L21).

| Rule | Expression and hold | Fixture evidence |
|---|---|---|
| [reviewer-quota.yml L7–16](../../projects/home-cluster/platform/prometheus/resources/rules/factory/reviewer-quota.yml#L7-L16) `ReviewerGitHubQuotaLow` | `factory_reviewer_github_quota_remaining_ratio <= 0.2` | 1 firing / 1 silent [reviewer-quota_test.yml L14–17](../../projects/home-cluster/platform/prometheus/resources/rules/factory/reviewer-quota_test.yml#L14-L17) |

### rules/factory/reviewer-starved.yml

ConfigMap entry [kustomization.yaml L22](../../projects/home-cluster/platform/prometheus/resources/rules/factory/kustomization.yaml#L22).

| Rule | Expression and hold | Fixture evidence |
|---|---|---|
| [reviewer-starved.yml L8–18](../../projects/home-cluster/platform/prometheus/resources/rules/factory/reviewer-starved.yml#L8-L18) `FactoryReviewStarved` | `max by (binding) (factory_reviewer_oldest_starved_head_seconds) > 7200` for `15m` | 1 firing / 1 silent [reviewer-starved_test.yml L15–18](../../projects/home-cluster/platform/prometheus/resources/rules/factory/reviewer-starved_test.yml#L15-L18) |

### rules/home-assistant/home-assistant-backups.yml

ConfigMap entry [kustomization.yaml L9](../../projects/home-cluster/platform/prometheus/resources/rules/home-assistant/kustomization.yaml#L9).

| Rule | Expression and hold | Fixture evidence |
|---|---|---|
| [home-assistant-backups.yml L4–14](../../projects/home-cluster/platform/prometheus/resources/rules/home-assistant/home-assistant-backups.yml#L4-L14) `HomeAssistantBackupStale` | `(time() - (max by (namespace, cronjob) (kube_cronjob_status_last_successful_time{namespace="home-assistant",cronjob=~"backup-.*"}) or max by (namespace, cronjob) (kube_cronjob_created{namespace="home-assistant",cronjob=~"backup-.*"}))) / 3600 >= 36` | 1 firing / 1 silent [home-assistant-backups_test.yml L22–25](../../projects/home-cluster/platform/prometheus/resources/rules/home-assistant/home-assistant-backups_test.yml#L22-L25) |

### rules/home-cluster/argocd.yml

ConfigMap entry [kustomization.yaml L9](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/kustomization.yaml#L9).

| Rule | Expression and hold | Fixture evidence |
|---|---|---|
| [argocd.yml L16–44](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/argocd.yml#L16-L44) `ArgoCDAppStuck` | `count by (name) ( ( argocd_application_operation_phase{job="kube-state-metrics", phase=~"Failed\|Error"} == 1 and on (name) argocd_application_sync_status{job="kube-state-metrics", status!="Synced"} == 1 ) or argocd_application_operation_phase{job="kube-state-metrics", phase=~"Running\|Terminating"} == 1 or argocd_application_health_status{job="kube-state-metrics", status=~"Degraded\|Missing"} == 1 ) > 0` for `1h` | 2 firing / 1 silent [argocd_test.yml L71–97](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/argocd_test.yml#L71-L97) |
| [argocd.yml L45–60](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/argocd.yml#L45-L60) `ArgoCDAppMetricsMissing` | `(count(argocd_application_sync_status{job="kube-state-metrics"}) or vector(0)) < 1` for `15m` | 1 firing / 2 silent [argocd_test.yml L120–133](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/argocd_test.yml#L120-L133) |
| [argocd.yml L61–73](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/argocd.yml#L61-L73) `ArgoCDHealerCovering` | `max by (name) (argocd_healer_covering{job="sync-healer"} == 1) and on () (max(up{job="sync-healer"}) == 1) and on () (time() - max(argocd_healer_last_poll_seconds{job="sync-healer"}) < 300)` | 2 firing / 3 silent (`promql_expr_test` on `ALERTS`) [argocd_test.yml L155–182](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/argocd_test.yml#L155-L182) |
| [argocd.yml L74–86](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/argocd.yml#L74-L86) `ArgoCDHealFailed` | `max by (name) (argocd_healer_gave_up{job="sync-healer"} == 1) and on () (max(up{job="sync-healer"}) == 1) and on () (time() - max(argocd_healer_last_poll_seconds{job="sync-healer"}) < 300)` | 1 firing / 1 silent (`promql_expr_test` on `ALERTS`) [argocd_test.yml L193–200](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/argocd_test.yml#L193-L200) |

### rules/home-cluster/cloudflare.yml

ConfigMap entry [kustomization.yaml L10](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/kustomization.yaml#L10).

| Rule | Expression and hold | Fixture evidence |
|---|---|---|
| [cloudflare.yml L17–44](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cloudflare.yml#L17-L44) `FactoryEgressIPChanged` | `count(max by (ip) (max_over_time(factory_egress_ip_observed_timestamp_seconds[1h])) > time() - 3600) > 1` | 1 firing / 1 silent [cloudflare_30s_test.yml L20–23](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cloudflare_30s_test.yml#L20-L23); 3 firing / 4 silent [cloudflare_test.yml L20–77](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cloudflare_test.yml#L20-L77) |
| [cloudflare.yml L45–80](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cloudflare.yml#L45-L80) `CloudflareCredentialRefused` | `( max by (credential) (factory_cloudflare_credential_auth_success) == 0 and on (credential) max by (credential) (factory_cloudflare_credential_check_success) == 1 ) or on (credential) ( 0 * max by (credential) (ALERTS{alertname="CloudflareCredentialRefused",alertstate="firing"}) unless on (credential) max by (credential) (factory_cloudflare_credential_auth_success) == 1 )` for `5m` | 1 firing / 1 silent [cloudflare_30s_test.yml L47–50](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cloudflare_30s_test.yml#L47-L50); 9 firing / 7 silent [cloudflare_test.yml L102–280](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cloudflare_test.yml#L102-L280) |

### rules/home-cluster/cnpg-backups.yml

ConfigMap entry [kustomization.yaml L11](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/kustomization.yaml#L11).

| Rule | Expression and hold | Fixture evidence |
|---|---|---|
| [cnpg-backups.yml L8–16](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups.yml#L8-L16) `namespace_cluster:cnpg_first_recoverability_point` | `min by (namespace, cluster) (barman_cloud_cloudnative_pg_io_first_recoverability_point{job="cnpg"} > 0) or ( min by (namespace, cluster) (cnpg_collector_first_recoverability_point{job="cnpg"} > 0) unless on (namespace, cluster) max by (namespace, cluster) (barman_cloud_cloudnative_pg_io_first_recoverability_point{job="cnpg"}) )` | Reference [cnpg-backups_test.yml L31–344](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups_test.yml#L31-L344) |
| [cnpg-backups.yml L17–21](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups.yml#L17-L21) `namespace_cluster:cnpg_last_available_backup_timestamp` | `max by (namespace, cluster) (barman_cloud_cloudnative_pg_io_last_available_backup_timestamp{job="cnpg"}) or max by (namespace, cluster) (cnpg_collector_last_available_backup_timestamp{job="cnpg"})` | Reference [cnpg-backups_test.yml L116–375](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups_test.yml#L116-L375) |
| [cnpg-backups.yml L22–26](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups.yml#L22-L26) `namespace_cluster:cnpg_last_failed_backup_timestamp` | `max by (namespace, cluster) (barman_cloud_cloudnative_pg_io_last_failed_backup_timestamp{job="cnpg"}) or max by (namespace, cluster) (cnpg_collector_last_failed_backup_timestamp{job="cnpg"})` | Reference [cnpg-backups_test.yml L116–375](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups_test.yml#L116-L375) |
| [cnpg-backups.yml L27–40](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups.yml#L27-L40) `CNPGBackupRetentionExceeded` | `((time() - namespace_cluster:cnpg_first_recoverability_point{cluster="kagent-pg"}) / 86400 > 3) or ((time() - namespace_cluster:cnpg_first_recoverability_point{cluster=~"factory-db\|authentik-pg\|grimoire"}) / 86400 > 5)` for `1h` | 5 firing / 11 silent [cnpg-backups_test.yml L17–336](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups_test.yml#L17-L336) |
| [cnpg-backups.yml L41–53](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups.yml#L41-L53) `CNPGBackupFailed` | `namespace_cluster:cnpg_last_failed_backup_timestamp - namespace_cluster:cnpg_last_available_backup_timestamp > 0` for `1h` | 2 firing / 5 silent [cnpg-backups_test.yml L104–379](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups_test.yml#L104-L379) |
| [cnpg-backups.yml L54–61](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups.yml#L54-L61) `namespace_cluster:cnpg_backup_age_hours` | `(time() - ( (namespace_cluster:cnpg_last_available_backup_timestamp > 0) or (max by (namespace, cluster) (cnpg_cluster_created_timestamp_seconds{job="kube-state-metrics"}) and (namespace_cluster:cnpg_last_available_backup_timestamp == 0)) )) / 3600` | Reference [cnpg-backups_test.yml L143–431](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups_test.yml#L143-L431) |
| [cnpg-backups.yml L62–72](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups.yml#L62-L72) `CNPGBackupStale` | `namespace_cluster:cnpg_backup_age_hours > 30` | 4 firing / 9 silent [cnpg-backups_test.yml L131–435](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups_test.yml#L131-L435) |
| [cnpg-backups.yml L73–84](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups.yml#L73-L84) `CNPGWALArchiveStuck` | `max by (namespace, cluster) (cnpg_collector_pg_wal_archive_status{job="cnpg",value="ready"}) > 10` for `30m` | 1 firing / 2 silent [cnpg-backups_test.yml L189–205](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups_test.yml#L189-L205) |
| [cnpg-backups.yml L85–96](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups.yml#L85-L96) `CNPGReplicaMissing` | `max by (namespace, cluster) (cnpg_pg_wal_senders_streaming{job="cnpg",cluster=~"authentik-pg\|factory-db\|kagent-pg"} and on (namespace, cluster, pod) (cnpg_pg_replication_in_recovery{job="cnpg"} == 0)) == 0` for `30m` | 1 firing / 2 silent [cnpg-backups_test.yml L229–245](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups_test.yml#L229-L245) |

### rules/home-cluster/container-memory.yml

ConfigMap entry [kustomization.yaml L12](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/kustomization.yaml#L12).

| Rule | Expression and hold | Fixture evidence |
|---|---|---|
| [container-memory.yml L4–15](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/container-memory.yml#L4-L15) `ContainerMemoryNearLimit` | `max by (namespace, pod, container) (container_memory_working_set_bytes{job="kubelet-resource",container!=""}) / (max by (namespace, pod, container) (kube_pod_container_resource_limits{job="kube-state-metrics",resource="memory",unit="byte"}) > 0) > 0.9` for `30m` | 1 firing / 3 silent [container-memory_test.yml L20–74](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/container-memory_test.yml#L20-L74) |
| [container-memory.yml L16–27](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/container-memory.yml#L16-L27) `ContainerOOMKilled` | `max by (namespace, container) (increase(container_oom_events_total{job="kubelet-cadvisor",container!="",container!="POD"}[5m])) > 0` | 2 firing / 2 silent [container-memory_test.yml L36–59](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/container-memory_test.yml#L36-L59) |

### rules/home-cluster/cpu-requests.yml

ConfigMap entry [kustomization.yaml L13](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/kustomization.yaml#L13).

| Rule | Expression and hold | Fixture evidence |
|---|---|---|
| [cpu-requests.yml L10–14](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-requests.yml#L10-L14) `namespace_container:cpu_usage_rate5m:p95_7d` | `quantile_over_time(0.95, (max by (namespace, container) (rate(container_cpu_usage_seconds_total{job="kubelet-resource",container!="",container!="POD"}[5m])))[7d:5m])` | No direct named assertion in [cpu-requests_test.yml L1–63](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-requests_test.yml#L1-L63) |
| [cpu-requests.yml L15–17](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-requests.yml#L15-L17) `namespace_container:cpu_request_running:max` | `max by (namespace, container) (kube_pod_container_resource_requests{job="kube-state-metrics",resource="cpu"} * on (namespace, pod) group_left () (max by (namespace, pod) (kube_pod_status_phase{job="kube-state-metrics",phase="Running"}) == 1))` | Reference [cpu-requests_test.yml L55–62](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-requests_test.yml#L55-L62) |
| [cpu-requests.yml L18–31](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-requests.yml#L18-L31) `CPURequestAboveUse` | `namespace_container:cpu_request_running:max >= 0.25 and on (namespace, container) namespace_container:cpu_request_running:max > 3 * namespace_container:cpu_usage_rate5m:p95_7d` for `6h` | 1 firing / 1 silent [cpu-requests_test.yml L42–45](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-requests_test.yml#L42-L45) |

### rules/home-cluster/cpu-scheduling.yml

ConfigMap entry [kustomization.yaml L14](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/kustomization.yaml#L14).

| Rule | Expression and hold | Fixture evidence |
|---|---|---|
| [cpu-scheduling.yml L7–22](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-scheduling.yml#L7-L22) `CPURequestsBlockScheduling` | `count(kube_pod_status_unschedulable{job="kube-state-metrics"} == 1) > 0 and on () (sum(rate(container_cpu_usage_seconds_total{job="kubelet-resource",container!="",container!="POD"}[5m])) / sum(kube_node_status_allocatable{job="kube-state-metrics",resource="cpu"}) < 0.5) and on () (max(sum by (node) (kube_pod_container_resource_requests{job="kube-state-metrics",resource="cpu"} * on (namespace, pod) group_left () (max by (namespace, pod) (kube_pod_status_phase{job="kube-state-metrics",phase="Running"}) == 1)) / on (node) max by (node) (kube_node_status_allocatable{job="kube-state-metrics",resource="cpu"})) > 0.9)` for `20m` | 1 firing / 3 silent [cpu-scheduling_test.yml L26–58](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-scheduling_test.yml#L26-L58) |

### rules/home-cluster/cpu-throttle.yml

ConfigMap entry [kustomization.yaml L15](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/kustomization.yaml#L15).

| Rule | Expression and hold | Fixture evidence |
|---|---|---|
| [cpu-throttle.yml L6–10](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-throttle.yml#L6-L10) `pod:ate_worker:info` | `group by (namespace, pod, uid) (kube_pod_info{job="kube-state-metrics"}) and on (uid) group by (uid) (label_replace(ate_sandbox_cpu_periods_total{job="ate-filesystem"}, "uid", "$1", "pod_uid", "(.+)"))` | No direct named assertion in [cpu-throttle_test.yml L1–145](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-throttle_test.yml#L1-L145) |
| [cpu-throttle.yml L11–14](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-throttle.yml#L11-L14) `namespace:ate_worker_pods:count` | `count by (namespace) (pod:ate_worker:info)` | No direct named assertion in [cpu-throttle_test.yml L1–145](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-throttle_test.yml#L1-L145) |
| [cpu-throttle.yml L15–20](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-throttle.yml#L15-L20) `namespace:worker_pod_cpu_throttled:ratio_1h` | `sum by (namespace) (rate(container_cpu_cfs_throttled_periods_total{job="kubelet-cadvisor",container!="",container!="POD"}[1h]) * on (namespace, pod) group_left () group by (namespace, pod) (pod:ate_worker:info)) / (sum by (namespace) (rate(container_cpu_cfs_periods_total{job="kubelet-cadvisor",container!="",container!="POD"}[1h]) * on (namespace, pod) group_left () group by (namespace, pod) (pod:ate_worker:info)) > 0)` | Reference [cpu-throttle_test.yml L108–133](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-throttle_test.yml#L108-L133) |
| [cpu-throttle.yml L21–24](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-throttle.yml#L21-L24) `namespace:sandbox_cpu_throttled:ratio_1h` | `sum by (namespace) (rate(ate_sandbox_cpu_throttled_periods_total{job="ate-filesystem"}[1h]) * on (pod_uid) group_left (namespace) label_replace(group by (namespace, uid) (pod:ate_worker:info), "pod_uid", "$1", "uid", "(.+)")) / (sum by (namespace) (rate(ate_sandbox_cpu_periods_total{job="ate-filesystem"}[1h]) * on (pod_uid) group_left (namespace) label_replace(group by (namespace, uid) (pod:ate_worker:info), "pod_uid", "$1", "uid", "(.+)")) > 0)` | Reference [cpu-throttle_test.yml L117–143](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-throttle_test.yml#L117-L143) |
| [cpu-throttle.yml L25–37](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-throttle.yml#L25-L37) `WorkerPoolCPUThrottled` | `namespace:worker_pod_cpu_throttled:ratio_1h > 0.05 and on (namespace) namespace:ate_worker_pods:count >= 3` for `2h` | 1 firing / 1 silent [cpu-throttle_test.yml L124–127](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-throttle_test.yml#L124-L127) |
| [cpu-throttle.yml L38–50](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-throttle.yml#L38-L50) `SandboxCPUThrottled` | `namespace:sandbox_cpu_throttled:ratio_1h > 0.05 and on (namespace) namespace:ate_worker_pods:count >= 3` for `2h` | 1 firing / 0 silent [cpu-throttle_test.yml L137](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-throttle_test.yml#L137) |

### rules/home-cluster/egress-scan.yml

ConfigMap entry [kustomization.yaml L16](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/kustomization.yaml#L16).

| Rule | Expression and hold | Fixture evidence |
|---|---|---|
| [egress-scan.yml L8–18](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/egress-scan.yml#L8-L18) `EgressScanDetectorFailing` | `sum by (reason, mode) (increase(factory_egress_scan_detector_failures_total{job="egress-scan"}[5m])) > 0` | 1 firing / 2 silent [egress-scan_test.yml L17–33](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/egress-scan_test.yml#L17-L33) |
| [egress-scan.yml L19–29](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/egress-scan.yml#L19-L29) `EgressScanBlockSpike` | `sum by (route) (increase(factory_egress_scan_detector_findings_total{job="egress-scan",class="block"}[5m])) >= 5` | 1 firing / 2 silent [egress-scan_test.yml L46–61](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/egress-scan_test.yml#L46-L61) |
| [egress-scan.yml L30–41](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/egress-scan.yml#L30-L41) `EgressScanCapacityLimited` | `sum(increase(factory_egress_scan_checks_total{job="egress-scan",outcome="capacity_limited"}[5m])) > 0` for `5m` | 1 firing / 3 silent [egress-scan_test.yml L103–120](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/egress-scan_test.yml#L103-L120) |
| [egress-scan.yml L42–52](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/egress-scan.yml#L42-L52) `EgressScanScrapeDown` | `(count(up{job="egress-scan"} == 1) or vector(0)) < 2` for `5m` | 1 firing / 2 silent [egress-scan_test.yml L74–88](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/egress-scan_test.yml#L74-L88) |

### rules/home-cluster/etcd-snapshots.yml

ConfigMap entry [kustomization.yaml L17](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/kustomization.yaml#L17).

| Rule | Expression and hold | Fixture evidence |
|---|---|---|
| [etcd-snapshots.yml L4–14](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/etcd-snapshots.yml#L4-L14) `EtcdSnapshotStale` | `(time() - max(k3s_etcd_snapshot_creation_timestamp_seconds{job="kube-state-metrics",ready="true"})) > 46800` for `30m` | 2 firing / 2 silent [etcd-snapshots_test.yml L13–30](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/etcd-snapshots_test.yml#L13-L30) |
| [etcd-snapshots.yml L15–25](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/etcd-snapshots.yml#L15-L25) `EtcdSnapshotMetricsMissing` | `(count(k3s_etcd_snapshot_creation_timestamp_seconds{job="kube-state-metrics",ready="true"}) or vector(0)) < 1` for `15m` | 1 firing / 1 silent [etcd-snapshots_test.yml L35–38](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/etcd-snapshots_test.yml#L35-L38) |

### rules/home-cluster/garage.yml

ConfigMap entry [kustomization.yaml L18](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/kustomization.yaml#L18).

| Rule | Expression and hold | Fixture evidence |
|---|---|---|
| [garage.yml L4–14](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/garage.yml#L4-L14) `GarageNodeDown` | `(count(max by (pod) (up{job="garage"}) == 1) or vector(0)) < 3 or min(cluster_connected_nodes{job="garage"}) < 3` for `10m` | 2 firing / 4 silent (`promql_expr_test` on `ALERTS`) [garage_test.yml L14–42](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/garage_test.yml#L14-L42), [L83–97](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/garage_test.yml#L83-L97) |
| [garage.yml L15–25](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/garage.yml#L15-L25) `GarageClusterUnhealthy` | `min(cluster_healthy{job="garage"}) == 0` for `10m` | 1 firing / 4 silent (`promql_expr_test` on `ALERTS`) [garage_test.yml L59–66](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/garage_test.yml#L59-L66), [L86–100](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/garage_test.yml#L86-L100) |
| [garage.yml L26–37](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/garage.yml#L26-L37) `GarageResyncErrors` | `max by (pod) (block_resync_errored_blocks{job="garage"}) > 0` for `2h` | 1 firing / 2 silent (`promql_expr_test` on `ALERTS`) [garage_test.yml L107–117](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/garage_test.yml#L107-L117) |
| [garage.yml L38–48](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/garage.yml#L38-L48) `GaragePodRestarting` | `max by (namespace, pod) (increase(kube_pod_container_status_restarts_total{job="kube-state-metrics", namespace=~"garage\|garage-snapshots", container="garage"}[24h])) >= 2` for `10m` | 2 firing / 4 silent (`promql_expr_test` on `ALERTS`) [garage_test.yml L124–161](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/garage_test.yml#L124-L161) |

### rules/home-cluster/nodes.yml

ConfigMap entry [kustomization.yaml L19](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/kustomization.yaml#L19).

| Rule | Expression and hold | Fixture evidence |
|---|---|---|
| [nodes.yml L4–9](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L4-L9) `node:ate_filesystem_usage:ratio` | `max by (node, mount) ( ate_filesystem_used_bytes{job="ate-filesystem"} / (ate_filesystem_used_bytes{job="ate-filesystem"} + ate_filesystem_available_bytes{job="ate-filesystem"}) )` | Reference [nodes_test.yml L253–283](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes_test.yml#L253-L283) |
| [nodes.yml L10–22](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L10-L22) `AteFilesystemFilling` | `node:ate_filesystem_usage:ratio > 0.85` | 1 firing / 2 silent [nodes_test.yml L244–257](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes_test.yml#L244-L257) |
| [nodes.yml L23–39](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L23-L39) `AteFilesystemCritical` | `node:ate_filesystem_usage:ratio > 0.95` for `10m` | 1 firing / 2 silent [nodes_test.yml L274–288](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes_test.yml#L274-L288) |
| [nodes.yml L40–67](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L40-L67) `GarageS3ServerErrors` | `sum by (pod, node) (rate(api_s3_error_counter{job="garage", status_code=~"5.."}[5m])) > 0.05` for `10m` | 1 firing / 2 silent [nodes_test.yml L301–314](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes_test.yml#L301-L314) |
| [nodes.yml L68–88](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L68-L88) `NodeDiskFilling` | `max by (node) ( container_fs_usage_bytes{job="kubelet-cadvisor", id="/", device=~"overlay_.+"} / container_fs_limit_bytes{job="kubelet-cadvisor", id="/", device=~"overlay_.+"} ) / 0.95 > 0.72` for `10m` | 3 firing / 1 silent [nodes_test.yml L44–135](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes_test.yml#L44-L135) |
| [nodes.yml L89–110](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L89-L110) `NodeDiskCritical` | `max by (node) ( container_fs_usage_bytes{job="kubelet-cadvisor", id="/", device=~"overlay_.+"} / container_fs_limit_bytes{job="kubelet-cadvisor", id="/", device=~"overlay_.+"} ) / 0.95 > 0.78` for `5m` | 5 firing / 2 silent [nodes_test.yml L41–141](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes_test.yml#L41-L141) |
| [nodes.yml L111–131](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L111-L131) `NodeDiskPressure` | `max by (node) (kube_node_status_condition{job="kube-state-metrics", condition="DiskPressure", status="true"} == 1) or max by (node) (kube_node_spec_taint{job="kube-state-metrics", key="node.kubernetes.io/disk-pressure"} == 1)` for `2m` | 2 firing / 0 silent [nodes_test.yml L166–179](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes_test.yml#L166-L179) |
| [nodes.yml L132–146](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L132-L146) `PodsUnschedulable` | `count(kube_pod_status_unschedulable{job="kube-state-metrics"} == 1) > 0` for `20m` | 1 firing / 1 silent [nodes_test.yml L217–220](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes_test.yml#L217-L220) |
| [nodes.yml L147–157](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L147-L157) `NodeNotReady` | `max by (node) (kube_node_status_condition{job="kube-state-metrics",condition="Ready",status="true"}) == 0` for `5m` | 1 firing / 2 silent [nodes_test.yml L325–340](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes_test.yml#L325-L340) |
| [nodes.yml L158–168](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L158-L168) `NodeMemoryPressure` | `max by (node) (kube_node_status_condition{job="kube-state-metrics",condition="MemoryPressure",status="true"}) == 1` for `5m` | 1 firing / 2 silent [nodes_test.yml L351–366](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes_test.yml#L351-L366) |
| [nodes.yml L169–179](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L169-L179) `NodePIDPressure` | `max by (node) (kube_node_status_condition{job="kube-state-metrics",condition="PIDPressure",status="true"}) == 1` for `5m` | 1 firing / 2 silent [nodes_test.yml L377–392](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes_test.yml#L377-L392) |
| [nodes.yml L180–190](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L180-L190) `NodeMemoryHigh` | `max by (node) (node_memory_working_set_bytes{job="kubelet-resource"}) / max by (node) (machine_memory_bytes{job="kubelet-cadvisor"}) > 0.9` for `30m` | 1 firing / 2 silent [nodes_test.yml L405–420](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes_test.yml#L405-L420) |
| [nodes.yml L191–200](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L191-L200) `ClaudeScratchCleanupFailed` | `claude_scratch_cleanup_failed == 1` | No direct named assertion in [nodes_test.yml L1–438](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes_test.yml#L1-L438) |
| [nodes.yml L201–211](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L201-L211) `NodeIOStalled` | `max by (node) (rate(container_pressure_io_stalled_seconds_total{job="kubelet-cadvisor",id="/"}[2m])) > 0.2` for `5m` | 1 firing / 1 silent (`promql_expr_test` on `ALERTS`) [nodes_test.yml L431–438](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes_test.yml#L431-L438) |

### rules/home-cluster/otel.yml

ConfigMap entry [kustomization.yaml L20](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/kustomization.yaml#L20).

| Rule | Expression and hold | Fixture evidence |
|---|---|---|
| [otel.yml L4–17](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/otel.yml#L4-L17) `OtelExportFailing` | `(sum by (exporter) (increase(otelcol_exporter_send_failed_log_records{job="otel-collector"}[5m])) > 0) or (sum by (exporter) (increase(otelcol_exporter_send_failed_spans{job="otel-collector"}[5m])) > 0) or (sum by (exporter) (increase(otelcol_exporter_send_failed_metric_points{job="otel-collector"}[5m])) > 0)` for `15m` | 1 firing / 1 silent [otel_test.yml L10–22](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/otel_test.yml#L10-L22) |
| [otel.yml L18–28](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/otel.yml#L18-L28) `OtelExportVolumeHigh` | `sum(increase(otelcol_exporter_sent_log_records{job="otel-collector"}[24h])) > 400000` | 1 firing / 1 silent [otel_test.yml L30–41](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/otel_test.yml#L30-L41) |
| [otel.yml L29–40](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/otel.yml#L29-L40) `OtelSpansDiscarded` | `sum(increase(otelcol_processor_filter_spans_filtered{job="otel-collector",filter="filter/allowlist"}[5m])) > 0` for `30m` | 1 firing / 1 silent [otel_test.yml L49–60](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/otel_test.yml#L49-L60) |

### rules/home-cluster/prometheus.yml

ConfigMap entry [kustomization.yaml L21](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/kustomization.yaml#L21).

| Rule | Expression and hold | Fixture evidence |
|---|---|---|
| [prometheus.yml L7–22](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/prometheus.yml#L7-L22) `PrometheusRuleEvaluationFailures` | `sum by (rule_group) (increase(prometheus_rule_evaluation_failures_total{job="prometheus"}[10m])) > 0` for `10m` | 1 firing / 1 silent [prometheus_test.yml L18–21](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/prometheus_test.yml#L18-L21) |
| [prometheus.yml L23–41](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/prometheus.yml#L23-L41) `PrometheusMemoryNearLimit` | `max by (namespace, pod) ( container_memory_working_set_bytes{job="kubelet-resource", namespace="prometheus", container="prometheus"} ) / on (namespace, pod) max by (namespace, pod) ( kube_pod_container_resource_limits{job="kube-state-metrics", namespace="prometheus", container="prometheus", resource="memory"} ) > 0.85` for `15m` | 2 firing / 1 silent [prometheus_test.yml L54–71](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/prometheus_test.yml#L54-L71) |

### rules/home-cluster/relay.yml

ConfigMap entry [kustomization.yaml L22](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/kustomization.yaml#L22).

| Rule | Expression and hold | Fixture evidence |
|---|---|---|
| [relay.yml L4–15](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/relay.yml#L4-L15) `AlertRelayDown` | `(min(kube_deployment_status_replicas_available{namespace="prometheus",deployment="alert-relay"}) or vector(0)) < 1` for `5m` | 1 firing / 1 silent [relay_test.yml L14–17](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/relay_test.yml#L14-L17) |
| [relay.yml L16–25](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/relay.yml#L16-L25) `AlertNotificationsFailing` | `sum(increase(alertmanager_notifications_failed_total{job="alertmanager",integration="webhook"}[15m])) > 0` | 1 firing / 1 silent [relay_test.yml L35–46](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/relay_test.yml#L35-L46) |
| [relay.yml L26–36](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/relay.yml#L26-L36) `AlertmanagerScrapeDown` | `(max(up{job="alertmanager"}) or vector(0)) == 0` for `5m` | 1 firing / 1 silent [relay_test.yml L55–66](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/relay_test.yml#L55-L66) |

### rules/home-cluster/workloads.yml

ConfigMap entry [kustomization.yaml L23](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/kustomization.yaml#L23).

| Rule | Expression and hold | Fixture evidence |
|---|---|---|
| [workloads.yml L4–10](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/workloads.yml#L4-L10) `workload:replicas_missing:count` | `max by (namespace, workload) ( label_replace(kube_deployment_spec_replicas - kube_deployment_status_replicas_ready, "workload", "deployment/$1", "deployment", "(.+)") or label_replace(kube_statefulset_replicas - kube_statefulset_status_replicas_ready, "workload", "statefulset/$1", "statefulset", "(.+)") or label_replace(kube_daemonset_status_desired_number_scheduled - kube_daemonset_status_number_ready, "workload", "daemonset/$1", "daemonset", "(.+)") )` | Reference [workloads_test.yml L50–64](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/workloads_test.yml#L50-L64) |
| [workloads.yml L11–22](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/workloads.yml#L11-L22) `WorkloadUnavailable` | `workload:replicas_missing:count > 0` for `15m` | 1 firing / 1 silent [workloads_test.yml L41–44](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/workloads_test.yml#L41-L44) |
| [workloads.yml L23–37](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/workloads.yml#L23-L37) `PodCrashLooping` | `max by (namespace, container) ( (kube_pod_container_status_waiting_reason{reason="CrashLoopBackOff"} == 1) unless on (namespace, pod) kube_pod_owner{owner_kind="Job"} )` for `10m` | 1 firing / 1 silent [workloads_test.yml L68–71](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/workloads_test.yml#L68-L71) |

### staged-rules/scrape.yml

| Rule | Expression and hold | Fixture evidence |
|---|---|---|
| [scrape.yml L5–8](../../projects/home-cluster/platform/prometheus/resources/staged-rules/scrape.yml#L5-L8) `instance:scrape_down_since_seconds` | `(up{job!~"egress-scan\|factory-reaper"} == 0) + (instance:scrape_down_since_seconds or (0 * up + time()))` | No direct named assertion in [scrape_test.yml L1–81](../../projects/home-cluster/platform/prometheus/resources/staged-rules/scrape_test.yml#L1-L81) |
| [scrape.yml L9–10](../../projects/home-cluster/platform/prometheus/resources/staged-rules/scrape.yml#L9-L10) `instance:scrape_down_15m` | `time() - instance:scrape_down_since_seconds >= 900` | Reference [scrape_test.yml L47](../../projects/home-cluster/platform/prometheus/resources/staged-rules/scrape_test.yml#L47) |
| [scrape.yml L11–21](../../projects/home-cluster/platform/prometheus/resources/staged-rules/scrape.yml#L11-L21) `ScrapeTargetDown` | `count by (job) (instance:scrape_down_15m)` | 1 firing / 2 silent [scrape_test.yml L35–80](../../projects/home-cluster/platform/prometheus/resources/staged-rules/scrape_test.yml#L35-L80) |
| [scrape.yml L22–42](../../projects/home-cluster/platform/prometheus/resources/staged-rules/scrape.yml#L22-L42) `ScrapeJobMissing` | `absent(up{job="kube-state-metrics"}) or absent(up{job="kubelet"}) or absent(up{job="kubelet-resource"}) or absent(up{job="kubelet-cadvisor"}) or absent(up{job="factory-connector"}) or absent(up{job="factory-broker"}) or absent(up{job="factory-reviewer"}) or absent(up{job="kagent-controller"}) or absent(up{job="garage"}) or absent(up{job="cnpg"})` for `15m` | 1 firing / 1 silent [scrape_test.yml L38–51](../../projects/home-cluster/platform/prometheus/resources/staged-rules/scrape_test.yml#L38-L51) |

## Prioritized remediation

1. **Budget the unfiltered scrapes.** The server scrapes its own endpoint and kube-state-metrics without a per-job sample ceiling. Retention limits disk use and the query sample ceiling bounds evaluations. Neither controls ingestion per target. Measure peak post-relabel samples per job before choosing limits. Verify with a fixture just below and above each proposed limit and check target health after rollout. [prometheus.yml L7–32](../../projects/home-cluster/platform/prometheus/resources/prometheus.yml#L7-L32) · [prometheus.yml L95–99](../../projects/home-cluster/platform/prometheus/resources/prometheus.yml#L95-L99) · [prometheus.yaml L104–120](../../projects/home-cluster/platform/prometheus/resources/prometheus.yaml#L104-L120)

2. **Exercise single evaluation failures.** The failure alert requires a ten-minute increase to persist for ten minutes. Its fixture drives repeated increments and a flat counter. Add one isolated increment at the production evaluation interval and assert whether it should notify before it ages out. [prometheus.yml L2–14](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/prometheus.yml#L2-L14) · [prometheus_test.yml L5–25](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/prometheus_test.yml#L5-L25) · [prometheus.yml L7–10](../../projects/home-cluster/platform/prometheus/resources/prometheus.yml#L7-L10)

3. **Test collector metric selection with sample names.** The node job test checks both endpoints and the keep action. A wider regex can satisfy those assertions. Feed one retained and one excluded family per endpoint into a relabel test and require the expected output label sets. [collector_optin_test.py L791–800](../../projects/home-cluster/platform/otel-collector/chart/collector_optin_test.py#L791-L800) · [values-factory.yaml L173–191](../../projects/home-cluster/platform/otel-collector/chart/values-factory.yaml#L173-L191)

## Deployment boundaries and regression checks

- The rendered StatefulSet test follows each volume mount to the generated ConfigMap and compares every loaded rule byte-for-byte. Separate assertions constrain group names, staged alert names, runbooks, annotations and identity labels. [rollout_test.py L295–360](../../projects/home-cluster/platform/prometheus/stack/rollout_test.py#L295-L360) · [rollout_test.py L362–433](../../projects/home-cluster/platform/prometheus/stack/rollout_test.py#L362-L433)
- The collector scrape-path test couples discovery of Running telemetry ports to both sides of the network policy. The healer test checks the polling and scrape ports independently. Extend this pattern to each discovered job by verifying one expected target and one rejected peer per selector. [rollout_test.py L434–478](../../projects/home-cluster/platform/prometheus/stack/rollout_test.py#L434-L478) · [rollout_test.py L479–500](../../projects/home-cluster/platform/prometheus/stack/rollout_test.py#L479-L500)
- The vendored Connect chart optionally emits a namespace-scoped ServiceMonitor with configurable path, interval and HTTP parameters. Its default disables creation. Verify both render states before enabling this additional discovery surface. [servicemonitor.yaml L1–35](../../projects/home-cluster/platform/onepassword/chart/charts/connect/templates/servicemonitor.yaml#L1-L35) · [values.yaml L35–42](../../projects/home-cluster/platform/onepassword/chart/charts/connect/values.yaml#L35-L42)
- Four workload manifests advertise scrape endpoints through annotations. These describe candidate endpoints independently of the explicit job list above. [statefulset.yaml L61](../../projects/home-cluster/platform/substrate/egress-scan/gate/manifests/statefulset.yaml#L61) · [atelet.yaml L126](../../projects/home-cluster/platform/substrate/resources/upstream/substrate-atelet/atelet.yaml#L126) · [ate-api-server.yaml L98](../../projects/home-cluster/platform/substrate/resources/upstream/substrate/ate-api-server.yaml#L98) · [atenet-router.yaml L186](../../projects/home-cluster/platform/substrate/resources/upstream/substrate/atenet-router.yaml#L186)
