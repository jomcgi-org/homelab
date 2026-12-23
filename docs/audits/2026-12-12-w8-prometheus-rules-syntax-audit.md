# Prometheus alert rule syntax audit

_The file links of this audit point to the code of its date. To follow them, open the audit [at commit `5df86f1f1f`](https://github.com/jomcgi-org/homelab/blob/5df86f1f1f714ddca46d3d18a16f3e0102df0f7e/docs/audits/2026-12-12-w8-prometheus-rules-syntax-audit.md)._

Revision `15cab9f2d9594bd45b32e8f6a668b368f22cd896`. The deployment loads native rule groups from a mounted ConfigMap. Searching the scoped manifests and templates for `kind: PrometheusRule` finds no operator resources. Four Kustomize components supply the configured glob. The scrape group is staged separately. [prometheus.yml](../../projects/home-cluster/platform/prometheus/resources/prometheus.yml#L12-L16) · [kustomization.yaml](../../projects/home-cluster/platform/prometheus/resources/kustomization.yaml#L23-L30) · [kustomization.yaml](../../projects/home-cluster/platform/prometheus/resources/kustomization.yaml#L56-L60) · [rollout_test.py](../../projects/home-cluster/platform/prometheus/stack/rollout_test.py#L295-L335) · [README.md](../../projects/home-cluster/platform/prometheus/resources/rules/README.md#L48-L54)

## Rule inventory

Each alert row gives the configured hold, severity and runbook annotation. “Canonical” means the URL ends in the exact alert name at the host required by [rollout_test.py](../../projects/home-cluster/platform/prometheus/stack/rollout_test.py#L371-L379). Fixture links identify named promtool cases, without implying that each case tests the hold boundary. Recording rules are listed separately within each group because the alert checks select entries with an `alert` key. [rollout_test.py](../../projects/home-cluster/platform/prometheus/stack/rollout_test.py#L283-L292)

### rules/capacity-forecast/capacity-shadow.yml

Group [capacity-shadow.yml](../../projects/home-cluster/platform/prometheus/resources/rules/capacity-forecast/capacity-shadow.yml#L1-L3) · Fixtures [capacity-shadow_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/capacity-forecast/capacity-shadow_test.yml#L1)

| Rule | Hold | Severity | Runbook | Named fixture |
| --- | --- | --- | --- | --- |
| [capacity:workload_pod_memory_working_set_bytes:max](../../projects/home-cluster/platform/prometheus/resources/rules/capacity-forecast/capacity-shadow.yml#L7-L22) | Recording rule | — | — | — |
| [capacity:workload_pod_memory_working_set_bytes:max](../../projects/home-cluster/platform/prometheus/resources/rules/capacity-forecast/capacity-shadow.yml#L23-L34) | Recording rule | — | — | — |
| [capacity:workload_pod_memory_working_set_bytes:max](../../projects/home-cluster/platform/prometheus/resources/rules/capacity-forecast/capacity-shadow.yml#L35-L46) | Recording rule | — | — | — |
| [capacity:workload_pod_memory_budget_bytes](../../projects/home-cluster/platform/prometheus/resources/rules/capacity-forecast/capacity-shadow.yml#L47-L58) | Recording rule | — | — | — |
| [capacity:workload_pod_memory_budget_bytes](../../projects/home-cluster/platform/prometheus/resources/rules/capacity-forecast/capacity-shadow.yml#L59-L72) | Recording rule | — | — | — |
| [capacity:workload_pod_memory_due_budget_bytes](../../projects/home-cluster/platform/prometheus/resources/rules/capacity-forecast/capacity-shadow.yml#L73-L81) | Recording rule | — | — | — |
| [capacity:workload_pod_memory_due_budget_bytes](../../projects/home-cluster/platform/prometheus/resources/rules/capacity-forecast/capacity-shadow.yml#L82-L96) | Recording rule | — | — | — |
| [capacity:workload_pod_memory_budget_exceeded](../../projects/home-cluster/platform/prometheus/resources/rules/capacity-forecast/capacity-shadow.yml#L97-L104) | Recording rule | — | — | — |
| [capacity:workload_pod_memory_budget_surplus_bytes](../../projects/home-cluster/platform/prometheus/resources/rules/capacity-forecast/capacity-shadow.yml#L105-L114) | Recording rule | — | — | — |
| [capacity:workload_pod_memory_budget_exceeded:ratio_7d](../../projects/home-cluster/platform/prometheus/resources/rules/capacity-forecast/capacity-shadow.yml#L115-L123) | Recording rule | — | — | — |
| [capacity:workload_pod_memory_budget_surplus_bytes:avg_7d](../../projects/home-cluster/platform/prometheus/resources/rules/capacity-forecast/capacity-shadow.yml#L124-L132) | Recording rule | — | — | — |
| [capacity:workload_pod_memory_budget_scored_samples:count_7d](../../projects/home-cluster/platform/prometheus/resources/rules/capacity-forecast/capacity-shadow.yml#L133-L137) | Recording rule | — | — | — |

### rules/factory/codex.yml

Group [codex.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/codex.yml#L1-L3) · Fixtures [codex_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/codex_test.yml#L1)

| Rule | Hold | Severity | Runbook | Named fixture |
| --- | --- | --- | --- | --- |
| [FactoryCodexQuotaLow](../../projects/home-cluster/platform/prometheus/resources/rules/factory/codex.yml#L9-L22) | 5m | warning | Canonical | [codex_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/codex_test.yml#L15) |
| [FactoryCodexQuotaExhausted](../../projects/home-cluster/platform/prometheus/resources/rules/factory/codex.yml#L23-L41) | 5m | critical | Canonical | [codex_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/codex_test.yml#L48) |
| [FactoryCodexGrantNotReady](../../projects/home-cluster/platform/prometheus/resources/rules/factory/codex.yml#L42-L62) | 10m | critical | Canonical | [codex_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/codex_test.yml#L73) |
| [FactoryCodexQuotaReadingStale](../../projects/home-cluster/platform/prometheus/resources/rules/factory/codex.yml#L63-L78) | 15m | warning | Canonical | [codex_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/codex_test.yml#L178) |

### rules/factory/discord-gateway.yml

Group [discord-gateway.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/discord-gateway.yml#L1-L3) · Fixtures [discord-gateway_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/discord-gateway_test.yml#L1)

| Rule | Hold | Severity | Runbook | Named fixture |
| --- | --- | --- | --- | --- |
| [BosunDiscordGatewayDisconnected](../../projects/home-cluster/platform/prometheus/resources/rules/factory/discord-gateway.yml#L4-L14) | 5m | warning | Canonical | [discord-gateway_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/discord-gateway_test.yml#L15) |
| [BosunDiscordBridgeMissing](../../projects/home-cluster/platform/prometheus/resources/rules/factory/discord-gateway.yml#L15-L25) | 5m | warning | Canonical | [discord-gateway_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/discord-gateway_test.yml#L41) |

### rules/factory/factory-connector-writer.yml

Group [factory-connector-writer.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector-writer.yml#L1-L3) · Fixtures [factory-connector-writer_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector-writer_test.yml#L1)

| Rule | Hold | Severity | Runbook | Named fixture |
| --- | --- | --- | --- | --- |
| [factory_connector:writer_held:max](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector-writer.yml#L11-L14) | Recording rule | — | — | — |
| [FactoryConnectorNoWriter](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector-writer.yml#L15-L34) | 10m | critical | Canonical | [factory-connector-writer_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector-writer_test.yml#L15) |
| [FactoryConnectorWriterFlapping](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector-writer.yml#L35-L48) | 10m | warning | Canonical | [factory-connector-writer_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector-writer_test.yml#L18) |

### rules/factory/factory-connector.yml

Group [factory-connector.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector.yml#L1-L3) · Fixtures [factory-connector_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector_test.yml#L1)

| Rule | Hold | Severity | Runbook | Named fixture |
| --- | --- | --- | --- | --- |
| [FactoryGuardedPushProbeFailed](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector.yml#L4-L13) | **Missing** | critical | Canonical | [factory-connector_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector_test.yml#L18) |
| [FactoryGuardedPushCleanupOverdue](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector.yml#L14-L34) | **Missing** | critical | Canonical | [factory-connector_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector_test.yml#L33) |
| [FactoryPlannerBreakerOpen](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector.yml#L35-L51) | 24h | warning | Canonical | [factory-connector_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector_test.yml#L98) |
| [FactoryReaperFailing](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector.yml#L52-L62) | **Missing** | warning | Canonical | [factory-connector_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector_test.yml#L152) |
| [FactoryReaperMissing](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector.yml#L63-L73) | 15m | warning | Canonical | [factory-connector_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector_test.yml#L167) |
| [FactoryItsaplanOutage](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector.yml#L74-L84) | 10m | critical | Canonical | [factory-connector_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-connector_test.yml#L54) |

### rules/factory/factory-delivery.yml

Group [factory-delivery.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-delivery.yml#L1-L3) · Fixtures [factory-delivery_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-delivery_test.yml#L1)

| Rule | Hold | Severity | Runbook | Named fixture |
| --- | --- | --- | --- | --- |
| [FactoryIdleRoundsParked](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-delivery.yml#L8-L23) | **Missing** | warning | Canonical | [factory-delivery_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-delivery_test.yml#L16) |
| [FactoryMergeQueueNeedsPerson](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-delivery.yml#L24-L37) | **Missing** | warning | Canonical | [factory-delivery_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-delivery_test.yml#L55) |
| [FactoryKagentSendRefused](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-delivery.yml#L38-L47) | **Missing** | warning | Canonical | [factory-delivery_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-delivery_test.yml#L126) |

### rules/factory/factory-dispatch.yml

Group [factory-dispatch.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-dispatch.yml#L1-L3) · Fixtures [factory-dispatch_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-dispatch_test.yml#L1)

| Rule | Hold | Severity | Runbook | Named fixture |
| --- | --- | --- | --- | --- |
| [FactoryUnresolvedPRCreate](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-dispatch.yml#L5-L14) | **Missing** | warning | Canonical | [factory-dispatch_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-dispatch_test.yml#L138) |
| [factory_connector:runnable_runs:max](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-dispatch.yml#L15-L18) | Recording rule | — | — | — |
| [FactoryConnectorStalled](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-dispatch.yml#L19-L39) | **Missing** | critical | Canonical | [factory-dispatch_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-dispatch_test.yml#L59) |
| [FactoryNoRunnableWork](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-dispatch.yml#L40-L60) | 2h | warning | Canonical | [factory-dispatch_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-dispatch_test.yml#L231) |
| [FactoryWorkerWaitNotHolding](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-dispatch.yml#L61-L76) | **Missing** | warning | Canonical | [factory-dispatch_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-dispatch_test.yml#L21) |
| [FactoryStuckTurnDeleteRefused](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-dispatch.yml#L77-L90) | 15m | warning | Canonical | [factory-dispatch_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-dispatch_test.yml#L163) |
| [FactorySessionDeletesRefused](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-dispatch.yml#L91-L105) | 15m | warning | Canonical | [factory-dispatch_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-dispatch_test.yml#L183) |
| [FactoryRecoveryHoldUnattested](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-dispatch.yml#L106-L116) | 5m | warning | Canonical | [factory-dispatch_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-dispatch_test.yml#L205) |

### rules/factory/factory-health.yml

Group [factory-health.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-health.yml#L1-L3) · Fixtures [factory-health_30s_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-health_30s_test.yml#L1), [factory-health_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-health_test.yml#L1)

| Rule | Hold | Severity | Runbook | Named fixture |
| --- | --- | --- | --- | --- |
| [FactoryHealthUnhealthy](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-health.yml#L23-L47) | 5m | critical | Canonical | [factory-health_30s_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-health_30s_test.yml#L28) |
| [FactoryHealthStale](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-health.yml#L48-L63) | 2m | warning | Canonical | [factory-health_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-health_test.yml#L250) |

### rules/factory/factory-semgrep-sync.yml

Group [factory-semgrep-sync.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-semgrep-sync.yml#L1-L3) · Fixtures [factory-semgrep-sync_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-semgrep-sync_test.yml#L1)

| Rule | Hold | Severity | Runbook | Named fixture |
| --- | --- | --- | --- | --- |
| [SemgrepSyncFailed](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-semgrep-sync.yml#L9-L28) | **Missing** | warning | Canonical | [factory-semgrep-sync_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-semgrep-sync_test.yml#L23) |

### rules/factory/factory-session-merge.yml

Group [factory-session-merge.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-session-merge.yml#L1-L3) · Fixtures [factory-session-merge_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-session-merge_test.yml#L1)

| Rule | Hold | Severity | Runbook | Named fixture |
| --- | --- | --- | --- | --- |
| [FactorySessionMergeUnclosed](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-session-merge.yml#L9-L19) | 15m | warning | Canonical | [factory-session-merge_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/factory-session-merge_test.yml#L15) |

### rules/factory/kagent.yml

Group [kagent.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/kagent.yml#L1-L3) · Fixtures [kagent_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/kagent_test.yml#L1)

| Rule | Hold | Severity | Runbook | Named fixture |
| --- | --- | --- | --- | --- |
| [kagent:suspend_timeouts:sum](../../projects/home-cluster/platform/prometheus/resources/rules/factory/kagent.yml#L9-L21) | Recording rule | — | — | — |
| [KagentSuspendTimedOut](../../projects/home-cluster/platform/prometheus/resources/rules/factory/kagent.yml#L22-L53) | **Missing** | critical | Canonical | [kagent_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/kagent_test.yml#L22) |
| [KagentSessionsWedged](../../projects/home-cluster/platform/prometheus/resources/rules/factory/kagent.yml#L54-L82) | 5m | critical | Canonical | [kagent_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/kagent_test.yml#L221) |
| [AteActorSuspendFailed](../../projects/home-cluster/platform/prometheus/resources/rules/factory/kagent.yml#L83-L97) | **Missing** | warning | Canonical | [kagent_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/kagent_test.yml#L254) |
| [IntsecPoolNoAcceptedSend](../../projects/home-cluster/platform/prometheus/resources/rules/factory/kagent.yml#L98-L123) | 1h | warning | Canonical | [kagent_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/kagent_test.yml#L336) |

### rules/factory/review-session-deletes.yml

Group [review-session-deletes.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/review-session-deletes.yml#L1-L3) · Fixtures [review-session-deletes_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/review-session-deletes_test.yml#L1)

| Rule | Hold | Severity | Runbook | Named fixture |
| --- | --- | --- | --- | --- |
| [FactoryReviewSessionDeletesFailing](../../projects/home-cluster/platform/prometheus/resources/rules/factory/review-session-deletes.yml#L4-L14) | 2h | warning | Canonical | [review-session-deletes_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/review-session-deletes_test.yml#L14) |

### rules/factory/reviewer-github.yml

Group [reviewer-github.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/reviewer-github.yml#L1-L3) · Fixtures [reviewer-github_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/reviewer-github_test.yml#L1)

| Rule | Hold | Severity | Runbook | Named fixture |
| --- | --- | --- | --- | --- |
| [FactoryReviewerGitHubFailing](../../projects/home-cluster/platform/prometheus/resources/rules/factory/reviewer-github.yml#L4-L15) | 15m | warning | Canonical | [reviewer-github_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/reviewer-github_test.yml#L15) |

### rules/factory/reviewer-quota.yml

Group [reviewer-quota.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/reviewer-quota.yml#L1-L3) · Fixtures [reviewer-quota_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/reviewer-quota_test.yml#L1)

| Rule | Hold | Severity | Runbook | Named fixture |
| --- | --- | --- | --- | --- |
| [ReviewerGitHubQuotaLow](../../projects/home-cluster/platform/prometheus/resources/rules/factory/reviewer-quota.yml#L7-L16) | **Missing** | warning | Canonical | [reviewer-quota_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/reviewer-quota_test.yml#L14) |

### rules/factory/reviewer-starved.yml

Group [reviewer-starved.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/reviewer-starved.yml#L1-L3) · Fixtures [reviewer-starved_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/reviewer-starved_test.yml#L1)

| Rule | Hold | Severity | Runbook | Named fixture |
| --- | --- | --- | --- | --- |
| [FactoryReviewStarved](../../projects/home-cluster/platform/prometheus/resources/rules/factory/reviewer-starved.yml#L8-L18) | 15m | warning | Canonical | [reviewer-starved_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/factory/reviewer-starved_test.yml#L15) |

### rules/home-assistant/home-assistant-backups.yml

Group [home-assistant-backups.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-assistant/home-assistant-backups.yml#L1-L3) · Fixtures [home-assistant-backups_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-assistant/home-assistant-backups_test.yml#L1)

| Rule | Hold | Severity | Runbook | Named fixture |
| --- | --- | --- | --- | --- |
| [HomeAssistantBackupStale](../../projects/home-cluster/platform/prometheus/resources/rules/home-assistant/home-assistant-backups.yml#L4-L14) | **Missing** | warning | Canonical | [home-assistant-backups_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-assistant/home-assistant-backups_test.yml#L22) |

### rules/home-cluster/argocd.yml

Group [argocd.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/argocd.yml#L1-L3) · Fixtures [argocd_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/argocd_test.yml#L1)

| Rule | Hold | Severity | Runbook | Named fixture |
| --- | --- | --- | --- | --- |
| [ArgoCDAppStuck](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/argocd.yml#L16-L44) | 1h | warning | Canonical | [argocd_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/argocd_test.yml#L71) |
| [ArgoCDAppMetricsMissing](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/argocd.yml#L45-L60) | 15m | warning | Canonical | [argocd_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/argocd_test.yml#L120) |
| [ArgoCDHealerCovering](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/argocd.yml#L61-L73) | **Missing** | none | Canonical | [argocd_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/argocd_test.yml#L155) |
| [ArgoCDHealFailed](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/argocd.yml#L74-L86) | **Missing** | warning | Canonical | [argocd_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/argocd_test.yml#L193) |

### rules/home-cluster/cloudflare.yml

Group [cloudflare.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cloudflare.yml#L1-L3) · Fixtures [cloudflare_30s_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cloudflare_30s_test.yml#L1), [cloudflare_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cloudflare_test.yml#L1)

| Rule | Hold | Severity | Runbook | Named fixture |
| --- | --- | --- | --- | --- |
| [FactoryEgressIPChanged](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cloudflare.yml#L17-L44) | **Missing** | warning | Canonical | [cloudflare_30s_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cloudflare_30s_test.yml#L20) |
| [CloudflareCredentialRefused](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cloudflare.yml#L45-L80) | 5m | critical | Canonical | [cloudflare_30s_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cloudflare_30s_test.yml#L47) |

### rules/home-cluster/cnpg-backups.yml

Group [cnpg-backups.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups.yml#L1-L3) · Fixtures [cnpg-backups_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups_test.yml#L1)

| Rule | Hold | Severity | Runbook | Named fixture |
| --- | --- | --- | --- | --- |
| [namespace_cluster:cnpg_first_recoverability_point](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups.yml#L8-L16) | Recording rule | — | — | — |
| [namespace_cluster:cnpg_last_available_backup_timestamp](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups.yml#L17-L21) | Recording rule | — | — | — |
| [namespace_cluster:cnpg_last_failed_backup_timestamp](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups.yml#L22-L26) | Recording rule | — | — | — |
| [CNPGBackupRetentionExceeded](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups.yml#L27-L40) | 1h | warning | Canonical | [cnpg-backups_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups_test.yml#L17) |
| [CNPGBackupFailed](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups.yml#L41-L53) | 1h | warning | Canonical | [cnpg-backups_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups_test.yml#L104) |
| [namespace_cluster:cnpg_backup_age_hours](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups.yml#L54-L61) | Recording rule | — | — | — |
| [CNPGBackupStale](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups.yml#L62-L72) | **Missing** | warning | Canonical | [cnpg-backups_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups_test.yml#L131) |
| [CNPGWALArchiveStuck](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups.yml#L73-L84) | 30m | warning | Canonical | [cnpg-backups_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups_test.yml#L189) |
| [CNPGReplicaMissing](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups.yml#L85-L96) | 30m | warning | Canonical | [cnpg-backups_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups_test.yml#L229) |

### rules/home-cluster/container-memory.yml

Group [container-memory.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/container-memory.yml#L1-L3) · Fixtures [container-memory_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/container-memory_test.yml#L1)

| Rule | Hold | Severity | Runbook | Named fixture |
| --- | --- | --- | --- | --- |
| [ContainerMemoryNearLimit](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/container-memory.yml#L4-L15) | 30m | warning | Canonical | [container-memory_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/container-memory_test.yml#L20) |
| [ContainerOOMKilled](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/container-memory.yml#L16-L27) | **Missing** | warning | Canonical | [container-memory_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/container-memory_test.yml#L36) |

### rules/home-cluster/cpu-requests.yml

Group [cpu-requests.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-requests.yml#L1-L3) · Fixtures [cpu-requests_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-requests_test.yml#L1)

| Rule | Hold | Severity | Runbook | Named fixture |
| --- | --- | --- | --- | --- |
| [namespace_container:cpu_usage_rate5m:p95_7d](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-requests.yml#L10-L14) | Recording rule | — | — | — |
| [namespace_container:cpu_request_running:max](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-requests.yml#L15-L17) | Recording rule | — | — | — |
| [CPURequestAboveUse](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-requests.yml#L18-L31) | 6h | warning | Canonical | [cpu-requests_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-requests_test.yml#L42) |

### rules/home-cluster/cpu-scheduling.yml

Group [cpu-scheduling.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-scheduling.yml#L1-L3) · Fixtures [cpu-scheduling_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-scheduling_test.yml#L1)

| Rule | Hold | Severity | Runbook | Named fixture |
| --- | --- | --- | --- | --- |
| [CPURequestsBlockScheduling](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-scheduling.yml#L7-L22) | 20m | warning | Canonical | [cpu-scheduling_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-scheduling_test.yml#L26) |

### rules/home-cluster/cpu-throttle.yml

Group [cpu-throttle.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-throttle.yml#L1-L3) · Fixtures [cpu-throttle_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-throttle_test.yml#L1)

| Rule | Hold | Severity | Runbook | Named fixture |
| --- | --- | --- | --- | --- |
| [pod:ate_worker:info](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-throttle.yml#L6-L10) | Recording rule | — | — | — |
| [namespace:ate_worker_pods:count](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-throttle.yml#L11-L14) | Recording rule | — | — | — |
| [namespace:worker_pod_cpu_throttled:ratio_1h](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-throttle.yml#L15-L20) | Recording rule | — | — | — |
| [namespace:sandbox_cpu_throttled:ratio_1h](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-throttle.yml#L21-L24) | Recording rule | — | — | — |
| [WorkerPoolCPUThrottled](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-throttle.yml#L25-L37) | 2h | warning | Canonical | [cpu-throttle_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-throttle_test.yml#L124) |
| [SandboxCPUThrottled](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-throttle.yml#L38-L50) | 2h | warning | Canonical | [cpu-throttle_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cpu-throttle_test.yml#L137) |

### rules/home-cluster/egress-scan.yml

Group [egress-scan.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/egress-scan.yml#L1-L3) · Fixtures [egress-scan_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/egress-scan_test.yml#L1)

| Rule | Hold | Severity | Runbook | Named fixture |
| --- | --- | --- | --- | --- |
| [EgressScanDetectorFailing](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/egress-scan.yml#L8-L18) | **Missing** | warning | Canonical | [egress-scan_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/egress-scan_test.yml#L17) |
| [EgressScanBlockSpike](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/egress-scan.yml#L19-L29) | **Missing** | warning | Canonical | [egress-scan_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/egress-scan_test.yml#L46) |
| [EgressScanCapacityLimited](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/egress-scan.yml#L30-L41) | 5m | warning | Canonical | [egress-scan_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/egress-scan_test.yml#L103) |
| [EgressScanScrapeDown](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/egress-scan.yml#L42-L52) | 5m | warning | Canonical | [egress-scan_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/egress-scan_test.yml#L74) |

### rules/home-cluster/etcd-snapshots.yml

Group [etcd-snapshots.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/etcd-snapshots.yml#L1-L3) · Fixtures [etcd-snapshots_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/etcd-snapshots_test.yml#L1)

| Rule | Hold | Severity | Runbook | Named fixture |
| --- | --- | --- | --- | --- |
| [EtcdSnapshotStale](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/etcd-snapshots.yml#L4-L14) | 30m | warning | Canonical | [etcd-snapshots_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/etcd-snapshots_test.yml#L13) |
| [EtcdSnapshotMetricsMissing](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/etcd-snapshots.yml#L15-L25) | 15m | warning | Canonical | [etcd-snapshots_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/etcd-snapshots_test.yml#L35) |

### rules/home-cluster/garage.yml

Group [garage.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/garage.yml#L1-L3) · Fixtures [garage_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/garage_test.yml#L1)

| Rule | Hold | Severity | Runbook | Named fixture |
| --- | --- | --- | --- | --- |
| [GarageNodeDown](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/garage.yml#L4-L14) | 10m | warning | Canonical | [garage_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/garage_test.yml#L14) |
| [GarageClusterUnhealthy](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/garage.yml#L15-L25) | 10m | critical | Canonical | [garage_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/garage_test.yml#L59) |
| [GarageResyncErrors](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/garage.yml#L26-L37) | 2h | warning | Canonical | [garage_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/garage_test.yml#L107) |
| [GaragePodRestarting](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/garage.yml#L38-L48) | 10m | warning | Canonical | [garage_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/garage_test.yml#L124) |

### rules/home-cluster/nodes.yml

Group [nodes.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L1-L3) · Fixtures [nodes_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes_test.yml#L1)

| Rule | Hold | Severity | Runbook | Named fixture |
| --- | --- | --- | --- | --- |
| [node:ate_filesystem_usage:ratio](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L4-L9) | Recording rule | — | — | — |
| [AteFilesystemFilling](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L10-L22) | **Missing** | warning | Canonical | [nodes_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes_test.yml#L244) |
| [AteFilesystemCritical](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L23-L39) | 10m | critical | Canonical | [nodes_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes_test.yml#L274) |
| [GarageS3ServerErrors](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L40-L67) | 10m | warning | Canonical | [nodes_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes_test.yml#L301) |
| [NodeDiskFilling](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L68-L88) | 10m | warning | Canonical | [nodes_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes_test.yml#L44) |
| [NodeDiskCritical](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L89-L110) | 5m | critical | Canonical | [nodes_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes_test.yml#L41) |
| [NodeDiskPressure](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L111-L131) | 2m | critical | Canonical | [nodes_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes_test.yml#L166) |
| [PodsUnschedulable](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L132-L146) | 20m | warning | Canonical | [nodes_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes_test.yml#L217) |
| [NodeNotReady](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L147-L157) | 5m | critical | Canonical | [nodes_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes_test.yml#L325) |
| [NodeMemoryPressure](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L158-L168) | 5m | warning | Canonical | [nodes_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes_test.yml#L351) |
| [NodePIDPressure](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L169-L179) | 5m | warning | Canonical | [nodes_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes_test.yml#L377) |
| [NodeMemoryHigh](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L180-L190) | 30m | warning | Canonical | [nodes_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes_test.yml#L405) |
| [ClaudeScratchCleanupFailed](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L191-L200) | **Missing** | warning | Canonical | No named case |
| [NodeIOStalled](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L201-L211) | 5m | warning | Canonical | [nodes_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes_test.yml#L431) |

### rules/home-cluster/otel.yml

Group [otel.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/otel.yml#L1-L3) · Fixtures [otel_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/otel_test.yml#L1)

| Rule | Hold | Severity | Runbook | Named fixture |
| --- | --- | --- | --- | --- |
| [OtelExportFailing](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/otel.yml#L4-L17) | 15m | warning | Canonical | [otel_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/otel_test.yml#L10) |
| [OtelExportVolumeHigh](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/otel.yml#L18-L28) | **Missing** | warning | Canonical | [otel_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/otel_test.yml#L30) |
| [OtelSpansDiscarded](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/otel.yml#L29-L40) | 30m | warning | Canonical | [otel_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/otel_test.yml#L49) |

### rules/home-cluster/prometheus.yml

Group [prometheus.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/prometheus.yml#L1-L3) · Fixtures [prometheus_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/prometheus_test.yml#L1)

| Rule | Hold | Severity | Runbook | Named fixture |
| --- | --- | --- | --- | --- |
| [PrometheusRuleEvaluationFailures](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/prometheus.yml#L7-L22) | 10m | warning | Canonical | [prometheus_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/prometheus_test.yml#L18) |
| [PrometheusMemoryNearLimit](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/prometheus.yml#L23-L41) | 15m | warning | Canonical | [prometheus_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/prometheus_test.yml#L54) |

### rules/home-cluster/relay.yml

Group [relay.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/relay.yml#L1-L3) · Fixtures [relay_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/relay_test.yml#L1)

| Rule | Hold | Severity | Runbook | Named fixture |
| --- | --- | --- | --- | --- |
| [AlertRelayDown](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/relay.yml#L4-L15) | 5m | critical | Canonical | [relay_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/relay_test.yml#L14) |
| [AlertNotificationsFailing](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/relay.yml#L16-L25) | **Missing** | critical | Canonical | [relay_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/relay_test.yml#L35) |
| [AlertmanagerScrapeDown](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/relay.yml#L26-L36) | 5m | warning | Canonical | [relay_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/relay_test.yml#L55) |

### rules/home-cluster/workloads.yml

Group [workloads.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/workloads.yml#L1-L3) · Fixtures [workloads_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/workloads_test.yml#L1)

| Rule | Hold | Severity | Runbook | Named fixture |
| --- | --- | --- | --- | --- |
| [workload:replicas_missing:count](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/workloads.yml#L4-L10) | Recording rule | — | — | — |
| [WorkloadUnavailable](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/workloads.yml#L11-L22) | 15m | warning | Canonical | [workloads_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/workloads_test.yml#L41) |
| [PodCrashLooping](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/workloads.yml#L23-L37) | 10m | warning | Canonical | [workloads_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/workloads_test.yml#L68) |

### staged-rules/scrape.yml

Group [scrape.yml](../../projects/home-cluster/platform/prometheus/resources/staged-rules/scrape.yml#L1-L3) · Fixtures [scrape_test.yml](../../projects/home-cluster/platform/prometheus/resources/staged-rules/scrape_test.yml#L1)

| Rule | Hold | Severity | Runbook | Named fixture |
| --- | --- | --- | --- | --- |
| [instance:scrape_down_since_seconds](../../projects/home-cluster/platform/prometheus/resources/staged-rules/scrape.yml#L5-L8) | Recording rule | — | — | — |
| [instance:scrape_down_15m](../../projects/home-cluster/platform/prometheus/resources/staged-rules/scrape.yml#L9-L10) | Recording rule | — | — | — |
| [ScrapeTargetDown](../../projects/home-cluster/platform/prometheus/resources/staged-rules/scrape.yml#L11-L21) | **Missing** | warning | https://github.com/jomcgi-org/homelab/blob/main/projects/home-cluster/platform/prometheus/resources/rules/scrape.md | [scrape_test.yml](../../projects/home-cluster/platform/prometheus/resources/staged-rules/scrape_test.yml#L35) |
| [ScrapeJobMissing](../../projects/home-cluster/platform/prometheus/resources/staged-rules/scrape.yml#L22-L42) | 15m | warning | https://github.com/jomcgi-org/homelab/blob/main/projects/home-cluster/platform/prometheus/resources/rules/scrape.md | [scrape_test.yml](../../projects/home-cluster/platform/prometheus/resources/staged-rules/scrape_test.yml#L38) |

## Gaps and verification criteria

The inventory above contains 89 alerts and 29 recording rules. Missing field counts across active and staged alerts are 26 holds, 0 severities and 0 runbooks (see linked definitions above).

1. **Classify missing holds and enforce severity.** The authoring guide calls for a hold that absorbs brief blips. The shared label check iterates supplied labels and rejects templates. Review each missing hold for intentional immediate firing or equivalent timing in the expression. ScrapeTargetDown already gates on 900 seconds ([scrape.yml](../../projects/home-cluster/platform/prometheus/resources/staged-rules/scrape.yml#L4-L14)). ArgoCDHealerCovering uses severity `none` to inhibit a page ([argocd.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/argocd.yml#L61-L73)). Require a positive hold or a documented, tested exception and a nonblank severity. Verify that deleting a required field from an active or staged alert fails with the alert name, while recording rules pass. [README.md](../../projects/home-cluster/README.md#L2153-L2157) · [rollout_test.py](../../projects/home-cluster/platform/prometheus/stack/rollout_test.py#L347-L359) · [rollout_test.py](../../projects/home-cluster/platform/prometheus/stack/rollout_test.py#L382-L401)
2. **Cover staged runbook destinations.** Active alerts have checks for the exact URL, JSON file, mount and alert index. Staged scrape alerts only share the nonblank annotation check. Before promotion, change a staged URL to another nonempty URL and require a failing destination check. Verify the published index and mount when the group is registered. [rollout_test.py](../../projects/home-cluster/platform/prometheus/stack/rollout_test.py#L347-L379) · [rollout_test.py](../../projects/home-cluster/platform/prometheus/stack/rollout_test.py#L413-L417) · [README.md](../../projects/home-cluster/platform/prometheus/resources/rules/README.md#L48-L49)
3. **Exercise hold boundaries in fixtures.** The runner requires a sibling test file and invokes syntax and behavior checks for both rule roots. For each alert with a configured hold, require a sustained input series with no alert one evaluation before the configured hold and the expected severity and runbook on firing. Verify that shortening the hold by one evaluation fails the case. [BUILD](../../projects/home-cluster/platform/prometheus/resources/BUILD#L23-L48) · [rules_test.sh](../../projects/home-cluster/platform/prometheus/resources/rules_test.sh#L11-L35) · [prometheus.yml](../../projects/home-cluster/platform/prometheus/resources/prometheus.yml#L7-L10)

4. **Add a cleanup-failure fixture.** The node group declares ClaudeScratchCleanupFailed, but its fixture contains no case naming that alert. Feed a matching failure and a healthy control, assert the expected firing labels and annotations, and confirm that removing the alert makes the fixture fail. [nodes.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes.yml#L191-L200) · [nodes_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/nodes_test.yml#L1-L438)
