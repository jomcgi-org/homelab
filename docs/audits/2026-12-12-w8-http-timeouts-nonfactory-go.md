# HTTP deadlines and retries outside Factory

Source revision `15cab9f2d9594bd45b32e8f6a668b368f22cd896`. The inventory distinguishes client references (including injected clients), listeners, child deadlines, retry-related logic and configured budgets. A retry field in a CRD defines an available option. A value in an Application configures reconciliation. A timeout in a test can bound the harness without exercising expiry in production.

## Findings and verification priorities

1. **P1 · Bound placement retries across the whole send.** The bridge defaults to a two-minute budget and a five-second maximum backoff. It passes the parent context to Send, checks the wall clock after failure and waits for the full backoff before the next send. A blocked send or final sleep can outlast the budget. Derive a deadline for the whole operation. With a fake Send that waits on cancellation, verify return at budget expiry and zero sends after expiry. The existing placement recovery test exercises eventual progress. See `projects/home-cluster/platform/t3-ate/bridge/service.go:94-96,1109-1117,1153-1176` and `projects/home-cluster/platform/t3-ate/bridge/service_test.go:625`.
2. **P1 · Bound the healer metrics listener.** The outbound client has a 45-second limit. The metrics listener uses the package-level server with default timeouts. Set a header deadline and verify a partial-header connection closes within that deadline while a normal scrape succeeds. See `projects/home-cluster/platform/argocd/healer/main.go:28,412`.
3. **P2 · Exercise listener deadlines at the socket.** Scotland sets header/read/write/idle limits of 5/10/15/120 seconds on the public listener, and a five-second header limit on admin. Personal MCP gives its MCP listener a minute each for reads and writes and admin ten seconds each. Trips allows two minutes for upload reads and ten seconds for headers. Verify slow headers expire on each listener, a valid upload completes inside its budget and a stalled response cannot strand an ingest handler. Handler tests for snapshots, endpoint separation and invalid uploads exercise different boundaries. See `projects/scotland-connector/cmd/connector/main.go:310-319`, `projects/scotland-connector/cmd/connector/main_test.go:197`, `projects/personal-mcp/cmd/personal-mcp/main.go:144-157`, `projects/personal-mcp/cmd/personal-mcp/main_test.go:67`, `projects/trips/ingest/main.go:334`, `projects/trips/ingest/ingest_test.go:78`.
4. **P2 · Verify cancellation during recovery.** Scotland bootstrap allows 30 seconds per attempt and caps the inter-attempt delay at 30 seconds. The scan gate restricts resends by error type, attempt and remaining time. Exercise cancellation during bootstrap backoff and assert the gate performs zero resends below its threshold. Existing gate tests check deadline propagation, defaulting and overflow. See `projects/scotland-connector/cmd/connector/main.go:280-291`, `projects/home-cluster/platform/substrate/egress-scan/gate/gate.go:196`, `projects/home-cluster/platform/substrate/egress-scan/gate/gate_test.go:176,204,530`.
5. **P3 · Separate reconciliation from request budgets.** Trips allows indefinitely repeated sync attempts with waits growing from five seconds to three minutes. Verify a persistent sync failure reaches the capped wait and recovery on a new revision still succeeds. See `projects/trips/deploy/application.yaml:40-46`.

## Source and coverage index

Line numbers are relative to each linked file at the audited revision. Retry entries include retry hints, tests and sleeps used for pacing. Test references identify source coverage only. Runtime timings and deployment state were not measured.

### projects/scotland-connector

- [projects/scotland-connector/chart/rate_limit_acceptance_test.py](../../projects/scotland-connector/chart/rate_limit_acceptance_test.py#L257) — retry 260. budget 257, 267, 270, 281.
- [projects/scotland-connector/chart/templates/httproute.yaml](../../projects/scotland-connector/chart/templates/httproute.yaml#L96) — retry 96, 98, 104. budget 107.
- [projects/scotland-connector/chart/templates/warnings-producer.yaml](../../projects/scotland-connector/chart/templates/warnings-producer.yaml#L19) — retry 20. budget 19.
- [projects/scotland-connector/cmd/connector/main.go](../../projects/scotland-connector/cmd/connector/main.go#L157) — client 157, 302. server 310, 319, 321. deadline 281, 313, 314, 315, 316, 319, 357. retry 280, 287, 291. budget 302.
- [projects/scotland-connector/cmd/connector/main_test.go](../../projects/scotland-connector/cmd/connector/main_test.go#L176) — client 176, 185. retry 242.
- [projects/scotland-connector/cmd/hikes-writer/catalogue.go](../../projects/scotland-connector/cmd/hikes-writer/catalogue.go#L320) — retry 320.
- [projects/scotland-connector/cmd/hikes-writer/hills.go](../../projects/scotland-connector/cmd/hikes-writer/hills.go#L23) — client 23.
- [projects/scotland-connector/cmd/hikes-writer/main.go](../../projects/scotland-connector/cmd/hikes-writer/main.go#L40) — client 40, 64, 89. budget 40.
- [projects/scotland-connector/cmd/hikes-writer/roadworks.go](../../projects/scotland-connector/cmd/hikes-writer/roadworks.go#L155) — client 155, 206. budget 206.
- [projects/scotland-connector/cmd/hikes-writer/sepa.go](../../projects/scotland-connector/cmd/hikes-writer/sepa.go#L78) — client 78, 122, 174, 178. retry 93, 100. budget 174.
- [projects/scotland-connector/cmd/hikes-writer/transport.go](../../projects/scotland-connector/cmd/hikes-writer/transport.go#L248) — client 248. budget 248.
- [projects/scotland-connector/cmd/hikes-writer/ukv.go](../../projects/scotland-connector/cmd/hikes-writer/ukv.go#L233) — client 233, 493. budget 493.
- [projects/scotland-connector/cmd/stars-aurora/main.go](../../projects/scotland-connector/cmd/stars-aurora/main.go#L78) — client 80. deadline 78.
- [projects/scotland-connector/cmd/stars-forecast/forecast.go](../../projects/scotland-connector/cmd/stars-forecast/forecast.go#L91) — client 91.
- [projects/scotland-connector/cmd/stars-forecast/forecast_test.go](../../projects/scotland-connector/cmd/stars-forecast/forecast_test.go#L280) — retry 280, 294, 301, 344, 349, 353, 361.
- [projects/scotland-connector/cmd/stars-forecast/main.go](../../projects/scotland-connector/cmd/stars-forecast/main.go#L259) — client 264, 374, 409. retry 259. budget 374, 409.
- [projects/scotland-connector/cmd/stars-forecast/places.go](../../projects/scotland-connector/cmd/stars-forecast/places.go#L56) — client 56, 87, 115.
- [projects/scotland-connector/cmd/stars-forecast/refresh_test.go](../../projects/scotland-connector/cmd/stars-forecast/refresh_test.go#L43) — client 73, 110. retry 43, 79.
- [projects/scotland-connector/cmd/warnings-producer/main.go](../../projects/scotland-connector/cmd/warnings-producer/main.go#L63) — client 63. deadline 118. budget 63.
- [projects/scotland-connector/deploy/application.yaml](../../projects/scotland-connector/deploy/application.yaml#L43) — retry 43, 46.
- [projects/scotland-connector/factory/resources/route.yaml](../../projects/scotland-connector/factory/resources/route.yaml#L11) — retry 11, 13, 19. budget 22.
- [projects/scotland-connector/internal/aurora/integration_test.go](../../projects/scotland-connector/internal/aurora/integration_test.go#L55) — client 55.
- [projects/scotland-connector/internal/aurora/producer.go](../../projects/scotland-connector/internal/aurora/producer.go#L120) — client 120.
- [projects/scotland-connector/internal/camping/prepare.py](../../projects/scotland-connector/internal/camping/prepare.py#L32) — budget 32.
- [projects/scotland-connector/internal/connector/hills_test.go](../../projects/scotland-connector/internal/connector/hills_test.go#L59) — retry 59.
- [projects/scotland-connector/internal/connector/trip.go](../../projects/scotland-connector/internal/connector/trip.go#L26) — retry 26.
- [projects/scotland-connector/internal/httpapi/httpapi.go](../../projects/scotland-connector/internal/httpapi/httpapi.go#L326) — retry 326, 328.
- [projects/scotland-connector/internal/httpapi/httpapi_test.go](../../projects/scotland-connector/internal/httpapi/httpapi_test.go#L243) — retry 243, 254, 258.
- [projects/scotland-connector/internal/mcp/mcp.go](../../projects/scotland-connector/internal/mcp/mcp.go#L474) — retry 474.
- [projects/scotland-connector/internal/mcp/mcp_test.go](../../projects/scotland-connector/internal/mcp/mcp_test.go#L32) — retry 32.
- [projects/scotland-connector/internal/r2/client.go](../../projects/scotland-connector/internal/r2/client.go#L39) — client 39, 45, 63. budget 63.
- [projects/scotland-connector/internal/store/access.go](../../projects/scotland-connector/internal/store/access.go#L53) — deadline 53.
- [projects/scotland-connector/internal/store/aurora.go](../../projects/scotland-connector/internal/store/aurora.go#L55) — deadline 55.
- [projects/scotland-connector/internal/store/hills.go](../../projects/scotland-connector/internal/store/hills.go#L45) — deadline 45.
- [projects/scotland-connector/internal/store/roadworks.go](../../projects/scotland-connector/internal/store/roadworks.go#L58) — deadline 58.
- [projects/scotland-connector/internal/store/store.go](../../projects/scotland-connector/internal/store/store.go#L229) — deadline 229.
- [projects/scotland-connector/internal/store/store_test.go](../../projects/scotland-connector/internal/store/store_test.go#L108) — retry 108.
- [projects/scotland-connector/internal/store/summits.go](../../projects/scotland-connector/internal/store/summits.go#L73) — deadline 73.
- [projects/scotland-connector/internal/store/walks.go](../../projects/scotland-connector/internal/store/walks.go#L130) — deadline 130.
- [projects/scotland-connector/internal/store/warnings.go](../../projects/scotland-connector/internal/store/warnings.go#L72) — deadline 72.
- [projects/scotland-connector/internal/warnings/producer.go](../../projects/scotland-connector/internal/warnings/producer.go#L143) — client 143. budget 143.

### projects/personal-mcp

- [projects/personal-mcp/cmd/personal-mcp/main.go](../../projects/personal-mcp/cmd/personal-mcp/main.go#L144) — server 144, 151. deadline 147, 148, 149, 154, 155, 156, 185.
- [projects/personal-mcp/deploy/application.yaml](../../projects/personal-mcp/deploy/application.yaml#L39) — retry 39, 42.
- [projects/personal-mcp/ha.go](../../projects/personal-mcp/ha.go#L67) — client 67, 79, 83. budget 84.
- [projects/personal-mcp/mcp.go](../../projects/personal-mcp/mcp.go#L191) — deadline 191.

### projects/trips

- [projects/trips/deploy/application.yaml](../../projects/trips/deploy/application.yaml#L40) — retry 40, 43.
- [projects/trips/ingest/ingest_test.go](../../projects/trips/ingest/ingest_test.go#L252) — retry 252.
- [projects/trips/ingest/main.go](../../projects/trips/ingest/main.go#L334) — server 334. deadline 334.

### projects/home-cluster/platform

- [projects/home-cluster/platform/argocd/application.yaml](../../projects/home-cluster/platform/argocd/application.yaml#L30) — retry 30, 33.
- [projects/home-cluster/platform/argocd/chart/templates/healer-admission.yaml](../../projects/home-cluster/platform/argocd/chart/templates/healer-admission.yaml#L47) — retry 47, 48.
- [projects/home-cluster/platform/argocd/chart/upgrade_test.py](../../projects/home-cluster/platform/argocd/chart/upgrade_test.py#L30) — budget 30, 117.
- [projects/home-cluster/platform/argocd/healer/deploy/application.yaml](../../projects/home-cluster/platform/argocd/healer/deploy/application.yaml#L28) — retry 28, 31.
- [projects/home-cluster/platform/argocd/healer/main.go](../../projects/home-cluster/platform/argocd/healer/main.go#L28) — client 28. server 412. retry 163, 275, 280, 281, 358, 417. budget 28.
- [projects/home-cluster/platform/argocd/healer/main_test.go](../../projects/home-cluster/platform/argocd/healer/main_test.go#L33) — retry 33, 93, 98, 180, 194, 378, 392.
- [projects/home-cluster/platform/authentik/application.yaml](../../projects/home-cluster/platform/authentik/application.yaml#L46) — retry 46, 49.
- [projects/home-cluster/platform/authentik/chart/cnpg_backup_test.py](../../projects/home-cluster/platform/authentik/chart/cnpg_backup_test.py#L28) — budget 28.
- [projects/home-cluster/platform/authentik/chart/factory-blueprints/factory-auth.yaml](../../projects/home-cluster/platform/authentik/chart/factory-blueprints/factory-auth.yaml#L248) — budget 248, 257, 266, 275, 284, 293, 302, 311, 320, 329.
- [projects/home-cluster/platform/authentik/chart/factory-blueprints/factory-grafana.yaml](../../projects/home-cluster/platform/authentik/chart/factory-blueprints/factory-grafana.yaml#L79) — budget 79, 88.
- [projects/home-cluster/platform/authentik/chart/factory-blueprints/factory-home-assistant.yaml](../../projects/home-cluster/platform/authentik/chart/factory-blueprints/factory-home-assistant.yaml#L69) — budget 69, 78.
- [projects/home-cluster/platform/authentik/chart/factory-blueprints/factory-itsaplan.yaml](../../projects/home-cluster/platform/authentik/chart/factory-blueprints/factory-itsaplan.yaml#L84) — budget 84, 93.
- [projects/home-cluster/platform/authentik/chart/factory-blueprints/factory-kagent-acp.yaml](../../projects/home-cluster/platform/authentik/chart/factory-blueprints/factory-kagent-acp.yaml#L100) — budget 100, 109.
- [projects/home-cluster/platform/authentik/chart/factory-blueprints/factory-kubectl.yaml](../../projects/home-cluster/platform/authentik/chart/factory-blueprints/factory-kubectl.yaml#L111) — budget 111, 120, 129, 138.
- [projects/home-cluster/platform/authentik/chart/factory-blueprints/factory-social.yaml](../../projects/home-cluster/platform/authentik/chart/factory-blueprints/factory-social.yaml#L40) — budget 40, 407.
- [projects/home-cluster/platform/authentik/chart/factory-blueprints/grimoire/grimoire-auth.yaml](../../projects/home-cluster/platform/authentik/chart/factory-blueprints/grimoire/grimoire-auth.yaml#L251) — budget 251.
- [projects/home-cluster/platform/authentik/chart/factory-blueprints/grimoire/optional/grimoire-discord-source.yaml](../../projects/home-cluster/platform/authentik/chart/factory-blueprints/grimoire/optional/grimoire-discord-source.yaml#L59) — budget 59.
- [projects/home-cluster/platform/authentik/chart/factory_resources_test.py](../../projects/home-cluster/platform/authentik/chart/factory_resources_test.py#L33) — budget 33.
- [projects/home-cluster/platform/authentik/chart/grimoire_join_enrollment_test.py](../../projects/home-cluster/platform/authentik/chart/grimoire_join_enrollment_test.py#L44) — budget 44.
- [projects/home-cluster/platform/authentik/chart/runtime/check.sh](../../projects/home-cluster/platform/authentik/chart/runtime/check.sh#L11) — retry 11.
- [projects/home-cluster/platform/authentik/chart/values.yaml](../../projects/home-cluster/platform/authentik/chart/values.yaml#L66) — budget 66, 68, 117, 119.
- [projects/home-cluster/platform/authentik/resources/backup-key-wait.yaml](../../projects/home-cluster/platform/authentik/resources/backup-key-wait.yaml#L15) — retry 15. budget 16.
- [projects/home-cluster/platform/authentik/resources/secret-init.yaml](../../projects/home-cluster/platform/authentik/resources/secret-init.yaml#L137) — retry 137.
- [projects/home-cluster/platform/authentik/resources/secret_init.py](../../projects/home-cluster/platform/authentik/resources/secret_init.py#L80) — retry 143. budget 80, 99.
- [projects/home-cluster/platform/barman-cloud/application.yaml](../../projects/home-cluster/platform/barman-cloud/application.yaml#L25) — retry 25, 28.
- [projects/home-cluster/platform/cert-manager/application.yaml](../../projects/home-cluster/platform/cert-manager/application.yaml#L40) — retry 40, 43.
- [projects/home-cluster/platform/cfgate/application.yaml](../../projects/home-cluster/platform/cfgate/application.yaml#L26) — retry 26, 29.
- [projects/home-cluster/platform/cilium/application.yaml](../../projects/home-cluster/platform/cilium/application.yaml#L43) — retry 43, 46.
- [projects/home-cluster/platform/cilium/cilium_test.py](../../projects/home-cluster/platform/cilium/cilium_test.py#L52) — retry 52.
- [projects/home-cluster/platform/cloudnative-pg/application.yaml](../../projects/home-cluster/platform/cloudnative-pg/application.yaml#L28) — retry 28, 31.
- [projects/home-cluster/platform/cloudnative-pg/resources/upstream/crds.yaml](../../projects/home-cluster/platform/cloudnative-pg/resources/upstream/crds.yaml#L632) — retry 632, 5216, 5482, 5489, 5492, 7962, 8300, 9568, 16523, 17984, 17989, 17999. budget 4421, 5599, 5655, 5718, 10458, 10533, 12128, 12343, 12856, 13734, 13937, 14419, 15350, 15565, 16078.
- [projects/home-cluster/platform/edge-admission/application.yaml](../../projects/home-cluster/platform/edge-admission/application.yaml#L28) — retry 28, 31.
- [projects/home-cluster/platform/edge-tunnel/application.yaml](../../projects/home-cluster/platform/edge-tunnel/application.yaml#L28) — retry 28, 31.
- [projects/home-cluster/platform/edge/application.yaml](../../projects/home-cluster/platform/edge/application.yaml#L51) — retry 51, 54.
- [projects/home-cluster/platform/edge/chart/factory_auth_trust_sync_test.py](../../projects/home-cluster/platform/edge/chart/factory_auth_trust_sync_test.py#L84) — budget 84, 107.
- [projects/home-cluster/platform/edge/chart/files/factory_auth_trust_sync.py](../../projects/home-cluster/platform/edge/chart/files/factory_auth_trust_sync.py#L31) — budget 31, 65, 79, 160, 169.
- [projects/home-cluster/platform/edge/chart/templates/factory-auth-internal-tls.yaml](../../projects/home-cluster/platform/edge/chart/templates/factory-auth-internal-tls.yaml#L181) — retry 181.
- [projects/home-cluster/platform/edge/tests/oidc/run.sh](../../projects/home-cluster/platform/edge/tests/oidc/run.sh#L101) — budget 101, 159.
- [projects/home-cluster/platform/edge/tests/oidc/session.py](../../projects/home-cluster/platform/edge/tests/oidc/session.py#L19) — retry 52, 187, 247, 291. budget 19, 171.
- [projects/home-cluster/platform/external-secrets/admission/admission_test.go](../../projects/home-cluster/platform/external-secrets/admission/admission_test.go#L93) — deadline 93, 216. retry 276.
- [projects/home-cluster/platform/external-secrets/application.yaml](../../projects/home-cluster/platform/external-secrets/application.yaml#L35) — retry 35, 38.
- [projects/home-cluster/platform/external-secrets/resources/upstream/crds.yaml](../../projects/home-cluster/platform/external-secrets/resources/upstream/crds.yaml#L406) — retry 406, 408, 409, 414, 2505, 2507, 2508, 2513, 4422, 4547, 4553, 12253, 12833, 12839, 16593, 17030, 17037, 27341, 27921, 27927, 31681, 32118, 32125, 33372, 33497, 33503. budget 4720, 6642, 12636, 13855, 16874, 21730, 27724, 28943, 31962, 33723.
- [projects/home-cluster/platform/external-secrets/resources/upstream/operator.yaml](../../projects/home-cluster/platform/external-secrets/resources/upstream/operator.yaml#L583) — budget 583, 732, 778, 795, 826.
- [projects/home-cluster/platform/factory-edge/application.yaml](../../projects/home-cluster/platform/factory-edge/application.yaml#L28) — retry 28, 31.
- [projects/home-cluster/platform/garage/application.yaml](../../projects/home-cluster/platform/garage/application.yaml#L35) — retry 35, 38.
- [projects/home-cluster/platform/garage/resources/bootstrap.yaml](../../projects/home-cluster/platform/garage/resources/bootstrap.yaml#L78) — retry 78, 130.
- [projects/home-cluster/platform/garage/resources/garage-snapshots.yaml](../../projects/home-cluster/platform/garage/resources/garage-snapshots.yaml#L88) — retry 88, 139, 199.
- [projects/home-cluster/platform/garage/resources/garage_init.py](../../projects/home-cluster/platform/garage/resources/garage_init.py#L136) — retry 436, 440, 442, 562, 652. budget 136, 192, 352, 542.
- [projects/home-cluster/platform/garage/resources/garage_init_test.py](../../projects/home-cluster/platform/garage/resources/garage_init_test.py#L1065) — retry 1065, 1127.
- [projects/home-cluster/platform/grafana/application.yaml](../../projects/home-cluster/platform/grafana/application.yaml#L42) — retry 42, 45.
- [projects/home-cluster/platform/grafana/resources/dashboards/factory-agents.json](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-agents.json#L653) — retry 653, 673, 691.
- [projects/home-cluster/platform/grafana/resources/dashboards/factory-delivery.json](../../projects/home-cluster/platform/grafana/resources/dashboards/factory-delivery.json#L351) — retry 351, 369, 1249, 1268.
- [projects/home-cluster/platform/grafana/resources/provision_viewer.py](../../projects/home-cluster/platform/grafana/resources/provision_viewer.py#L24) — retry 86. budget 24, 65.
- [projects/home-cluster/platform/grafana/resources/runbook_actions_test.py](../../projects/home-cluster/platform/grafana/resources/runbook_actions_test.py#L36) — budget 36.
- [projects/home-cluster/platform/grafana/resources/runbooks/ArgoCDAppStuck.json](../../projects/home-cluster/platform/grafana/resources/runbooks/ArgoCDAppStuck.json#L6) — retry 6.
- [projects/home-cluster/platform/grafana/resources/runbooks/ArgoCDHealFailed.json](../../projects/home-cluster/platform/grafana/resources/runbooks/ArgoCDHealFailed.json#L6) — retry 6.
- [projects/home-cluster/platform/grafana/resources/runbooks/ArgoCDHealerCovering.json](../../projects/home-cluster/platform/grafana/resources/runbooks/ArgoCDHealerCovering.json#L6) — retry 6.
- [projects/home-cluster/platform/grafana/resources/runbooks/FactoryGuardedPushCleanupOverdue.json](../../projects/home-cluster/platform/grafana/resources/runbooks/FactoryGuardedPushCleanupOverdue.json#L6) — retry 6.
- [projects/home-cluster/platform/grafana/resources/runbooks/FactoryGuardedPushProbeFailed.json](../../projects/home-cluster/platform/grafana/resources/runbooks/FactoryGuardedPushProbeFailed.json#L6) — retry 6.
- [projects/home-cluster/platform/grafana/resources/runbooks/FactoryMergeQueueNeedsPerson.json](../../projects/home-cluster/platform/grafana/resources/runbooks/FactoryMergeQueueNeedsPerson.json#L6) — budget 6.
- [projects/home-cluster/platform/grafana/resources/runbooks/IntsecPoolNoAcceptedSend.json](../../projects/home-cluster/platform/grafana/resources/runbooks/IntsecPoolNoAcceptedSend.json#L6) — retry 6.
- [projects/home-cluster/platform/grafana/resources/runbooks/PodCrashLooping.json](../../projects/home-cluster/platform/grafana/resources/runbooks/PodCrashLooping.json#L2) — retry 2, 3.
- [projects/home-cluster/platform/grafana/resources/runbooks/server.py](../../projects/home-cluster/platform/grafana/resources/runbooks/server.py#L73) — budget 73.
- [projects/home-cluster/platform/grafana/tests/provision.py](../../projects/home-cluster/platform/grafana/tests/provision.py#L39) — retry 42. budget 39.
- [projects/home-cluster/platform/grafana/tests/viewer_read.py](../../projects/home-cluster/platform/grafana/tests/viewer_read.py#L20) — retry 31, 39, 41. budget 20.
- [projects/home-cluster/platform/kargo/application.yaml](../../projects/home-cluster/platform/kargo/application.yaml#L45) — retry 45, 48.
- [projects/home-cluster/platform/kargo/chart/promotion_gate_test.py](../../projects/home-cluster/platform/kargo/chart/promotion_gate_test.py#L55) — retry 245, 246, 267, 271, 288. budget 55.
- [projects/home-cluster/platform/kargo/chart/templates/promotion.yaml](../../projects/home-cluster/platform/kargo/chart/templates/promotion.yaml#L232) — retry 232, 294, 324, 350, 394, 414. budget 233, 305, 360, 364, 418, 422.
- [projects/home-cluster/platform/kube-access/application.yaml](../../projects/home-cluster/platform/kube-access/application.yaml#L26) — retry 26, 29.
- [projects/home-cluster/platform/kube-access/resources/kube_access_test.py](../../projects/home-cluster/platform/kube-access/resources/kube_access_test.py#L141) — budget 141, 615, 704.
- [projects/home-cluster/platform/kube-system-defaults/application.yaml](../../projects/home-cluster/platform/kube-system-defaults/application.yaml#L28) — retry 28, 31.
- [projects/home-cluster/platform/network-policy/application.yaml](../../projects/home-cluster/platform/network-policy/application.yaml#L29) — retry 29, 32.
- [projects/home-cluster/platform/onepassword/application.yaml](../../projects/home-cluster/platform/onepassword/application.yaml#L39) — retry 39, 42.
- [projects/home-cluster/platform/otel-collector/application.yaml](../../projects/home-cluster/platform/otel-collector/application.yaml#L39) — retry 39, 42.
- [projects/home-cluster/platform/otel-collector/chart/collector_optin_test.py](../../projects/home-cluster/platform/otel-collector/chart/collector_optin_test.py#L96) — retry 952, 959, 1040, 1548, 1596, 1621. budget 96, 394, 666, 1045, 1553.
- [projects/home-cluster/platform/otel-collector/chart/templates/cluster-configmap.yaml](../../projects/home-cluster/platform/otel-collector/chart/templates/cluster-configmap.yaml#L115) — budget 115.
- [projects/home-cluster/platform/otel-collector/chart/templates/configmap.yaml](../../projects/home-cluster/platform/otel-collector/chart/templates/configmap.yaml#L59) — budget 59.
- [projects/home-cluster/platform/otel-collector/chart/templates/logs-configmap.yaml](../../projects/home-cluster/platform/otel-collector/chart/templates/logs-configmap.yaml#L516) — budget 516.
- [projects/home-cluster/platform/pod-host-access/application.yaml](../../projects/home-cluster/platform/pod-host-access/application.yaml#L26) — retry 26, 29.
- [projects/home-cluster/platform/prometheus-adapter/application.yaml](../../projects/home-cluster/platform/prometheus-adapter/application.yaml#L44) — retry 44, 47.
- [projects/home-cluster/platform/prometheus/resources/alert-relay/deploy/application.yaml](../../projects/home-cluster/platform/prometheus/resources/alert-relay/deploy/application.yaml#L38) — retry 38, 41.
- [projects/home-cluster/platform/prometheus/resources/cloudflare_exporter.py](../../projects/home-cluster/platform/prometheus/resources/cloudflare_exporter.py#L49) — retry 195. budget 49.
- [projects/home-cluster/platform/prometheus/resources/health_exporter.py](../../projects/home-cluster/platform/prometheus/resources/health_exporter.py#L30) — budget 30.
- [projects/home-cluster/platform/prometheus/resources/rules/home-cluster/argocd.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/argocd.yml#L31) — retry 31, 41, 72, 84.
- [projects/home-cluster/platform/prometheus/resources/rules/home-cluster/argocd_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/argocd_test.yml#L80) — retry 80, 90, 103, 113.
- [projects/home-cluster/platform/prometheus/resources/rules/home-cluster/workloads.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/workloads.yml#L26) — retry 26, 33, 35.
- [projects/home-cluster/platform/prometheus/resources/rules/home-cluster/workloads_test.yml](../../projects/home-cluster/platform/prometheus/resources/rules/home-cluster/workloads_test.yml#L27) — retry 27, 31, 35, 75, 77.
- [projects/home-cluster/platform/renovate/application.yaml](../../projects/home-cluster/platform/renovate/application.yaml#L35) — retry 35, 38.
- [projects/home-cluster/platform/renovate/chart/dependency_policy_test.py](../../projects/home-cluster/platform/renovate/chart/dependency_policy_test.py#L32) — budget 32, 1107, 1184, 1307, 1350, 1404.
- [projects/home-cluster/platform/renovate/chart/factory_deployment_test.py](../../projects/home-cluster/platform/renovate/chart/factory_deployment_test.py#L42) — retry 101. budget 42, 269.
- [projects/home-cluster/platform/renovate/chart/files/custom-pins.py.tpl](../../projects/home-cluster/platform/renovate/chart/files/custom-pins.py.tpl#L57) — budget 57.
- [projects/home-cluster/platform/renovate/chart/templates/cronjob.yaml](../../projects/home-cluster/platform/renovate/chart/templates/cronjob.yaml#L32) — retry 33. budget 32.
- [projects/home-cluster/platform/renovate/chart/values-factory.yaml](../../projects/home-cluster/platform/renovate/chart/values-factory.yaml#L7) — budget 7, 22.
- [projects/home-cluster/platform/renovate/chart/values.yaml](../../projects/home-cluster/platform/renovate/chart/values.yaml#L11) — budget 11, 35.
- [projects/home-cluster/platform/runtimeclasses/application.yaml](../../projects/home-cluster/platform/runtimeclasses/application.yaml#L26) — retry 26, 29.
- [projects/home-cluster/platform/substrate/egress-scan/deploy/application.yaml](../../projects/home-cluster/platform/substrate/egress-scan/deploy/application.yaml#L67) — retry 67, 70.
- [projects/home-cluster/platform/substrate/egress-scan/detect/detect_test.go](../../projects/home-cluster/platform/substrate/egress-scan/detect/detect_test.go#L49) — retry 49, 253.
- [projects/home-cluster/platform/substrate/egress-scan/detect/detecttest/conformance.go](../../projects/home-cluster/platform/substrate/egress-scan/detect/detecttest/conformance.go#L158) — deadline 158.
- [projects/home-cluster/platform/substrate/egress-scan/detect/host.go](../../projects/home-cluster/platform/substrate/egress-scan/detect/host.go#L111) — deadline 111.
- [projects/home-cluster/platform/substrate/egress-scan/gate/bench_test.go](../../projects/home-cluster/platform/substrate/egress-scan/gate/bench_test.go#L53) — client 98. retry 53.
- [projects/home-cluster/platform/substrate/egress-scan/gate/config.go](../../projects/home-cluster/platform/substrate/egress-scan/gate/config.go#L40) — retry 40, 85.
- [projects/home-cluster/platform/substrate/egress-scan/gate/fake_test.go](../../projects/home-cluster/platform/substrate/egress-scan/gate/fake_test.go#L184) — retry 184, 492.
- [projects/home-cluster/platform/substrate/egress-scan/gate/gate.go](../../projects/home-cluster/platform/substrate/egress-scan/gate/gate.go#L64) — deadline 64. retry 155, 158, 196, 199.
- [projects/home-cluster/platform/substrate/egress-scan/gate/gate_test.go](../../projects/home-cluster/platform/substrate/egress-scan/gate/gate_test.go#L44) — client 44, 148, 242. retry 408, 412, 413, 470.
- [projects/home-cluster/platform/substrate/egress-scan/gate/main.go](../../projects/home-cluster/platform/substrate/egress-scan/gate/main.go#L59) — server 59, 64, 70. deadline 61, 62, 67, 102. retry 101.
- [projects/home-cluster/platform/substrate/egress-scan/gate/metrics.go](../../projects/home-cluster/platform/substrate/egress-scan/gate/metrics.go#L41) — retry 41, 74, 85, 99.
- [projects/home-cluster/platform/substrate/egress-scan/gate/pool.go](../../projects/home-cluster/platform/substrate/egress-scan/gate/pool.go#L61) — deadline 178, 190, 295. retry 61, 62, 122, 135, 270, 303, 319, 323, 324, 326, 328, 453.
- [projects/home-cluster/platform/substrate/egress-scan/gate/pool_replay_test.go](../../projects/home-cluster/platform/substrate/egress-scan/gate/pool_replay_test.go#L47) — deadline 47.
- [projects/home-cluster/platform/substrate/egress-scan/gate/pool_test.go](../../projects/home-cluster/platform/substrate/egress-scan/gate/pool_test.go#L77) — retry 77, 184, 203, 226, 227, 229, 230, 329.
- [projects/home-cluster/platform/substrate/egress-scan/gate/provision/job.yaml](../../projects/home-cluster/platform/substrate/egress-scan/gate/provision/job.yaml#L43) — retry 43. budget 45.
- [projects/home-cluster/platform/substrate/egress-scan/gate/provision/provision.py](../../projects/home-cluster/platform/substrate/egress-scan/gate/provision/provision.py#L95) — retry 153, 154, 155, 156, 162, 199, 335, 336, 337, 338, 352. budget 95.
- [projects/home-cluster/platform/substrate/egress-scan/gate/provision/provision_test.py](../../projects/home-cluster/platform/substrate/egress-scan/gate/provision/provision_test.py#L714) — retry 714.
- [projects/home-cluster/platform/substrate/egress-scan/gate/provision/teardown-job.yaml](../../projects/home-cluster/platform/substrate/egress-scan/gate/provision/teardown-job.yaml#L23) — retry 23. budget 25.
- [projects/home-cluster/platform/substrate/egress-scan/gate/provision/template.yaml](../../projects/home-cluster/platform/substrate/egress-scan/gate/provision/template.yaml#L46) — budget 46.
- [projects/home-cluster/platform/substrate/egress-scan/gate/router.go](../../projects/home-cluster/platform/substrate/egress-scan/gate/router.go#L55) — client 89, 111. retry 55. budget 100.
- [projects/home-cluster/platform/substrate/egress-scan/gate/tls_test.go](../../projects/home-cluster/platform/substrate/egress-scan/gate/tls_test.go#L219) — deadline 303, 375. retry 219, 253, 280, 318.
- [projects/home-cluster/platform/substrate/egress-scan/main.go](../../projects/home-cluster/platform/substrate/egress-scan/main.go#L80) — server 80. deadline 82, 83.
- [projects/home-cluster/platform/substrate/egress-scan/scan.go](../../projects/home-cluster/platform/substrate/egress-scan/scan.go#L64) — deadline 64.
- [projects/home-cluster/platform/substrate/egress-scan/scan_test.go](../../projects/home-cluster/platform/substrate/egress-scan/scan_test.go#L167) — deadline 167.
- [projects/home-cluster/platform/substrate/gvisor-fork/assets/stage.py](../../projects/home-cluster/platform/substrate/gvisor-fork/assets/stage.py#L38) — retry 38, 46, 50, 51, 53. budget 48.
- [projects/home-cluster/platform/substrate/gvisor-fork/code-runner/gate/config.go](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/gate/config.go#L40) — retry 40, 85.
- [projects/home-cluster/platform/substrate/gvisor-fork/code-runner/gate/gate.go](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/gate/gate.go#L64) — deadline 64. retry 155, 158, 196, 199.
- [projects/home-cluster/platform/substrate/gvisor-fork/code-runner/gate/main.go](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/gate/main.go#L74) — server 74, 79, 85. deadline 76, 77, 82, 117. retry 116.
- [projects/home-cluster/platform/substrate/gvisor-fork/code-runner/gate/metrics.go](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/gate/metrics.go#L41) — retry 41, 74, 85, 99.
- [projects/home-cluster/platform/substrate/gvisor-fork/code-runner/gate/pool.go](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/gate/pool.go#L61) — deadline 178, 190, 295. retry 61, 62, 122, 135, 270, 303, 319, 323, 324, 326, 328, 453.
- [projects/home-cluster/platform/substrate/gvisor-fork/code-runner/gate/router.go](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/gate/router.go#L55) — client 89, 111. retry 55. budget 100.
- [projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/job.yaml](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/job.yaml#L24) — retry 24. budget 26.
- [projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/legacy-job.yaml](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/legacy-job.yaml#L24) — retry 24. budget 26.
- [projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/legacy-provision.py](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/legacy-provision.py#L92) — retry 149, 150, 151, 152, 158, 190, 333, 334, 335, 336, 350. budget 92.
- [projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/legacy-template.yaml](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/legacy-template.yaml#L34) — budget 34.
- [projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/provision.py](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/provision.py#L92) — retry 149, 150, 151, 152, 158, 190, 333, 334, 335, 336, 350. budget 92.
- [projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/provision_test.py](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/provision_test.py#L247) — retry 247.
- [projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/template.yaml](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/template.yaml#L34) — budget 34.
- [projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/v3-job.yaml](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/v3-job.yaml#L24) — retry 24. budget 26.
- [projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/v3-provision.py](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/v3-provision.py#L92) — retry 149, 150, 151, 152, 158, 190, 333, 334, 335, 336, 350. budget 92.
- [projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/v3-template.yaml](../../projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/v3-template.yaml#L34) — budget 34.
- [projects/home-cluster/platform/substrate/gvisor-fork/conformance-job.yaml](../../projects/home-cluster/platform/substrate/gvisor-fork/conformance-job.yaml#L46) — retry 46. budget 49.
- [projects/home-cluster/platform/substrate/gvisor-fork/conformance/conformance.py](../../projects/home-cluster/platform/substrate/gvisor-fork/conformance/conformance.py#L91) — retry 223. budget 91.
- [projects/home-cluster/platform/substrate/gvisor-fork/conformance/template.yaml](../../projects/home-cluster/platform/substrate/gvisor-fork/conformance/template.yaml#L32) — budget 32.
- [projects/home-cluster/platform/substrate/gvisor-fork/engine-pro/check-private.sh](../../projects/home-cluster/platform/substrate/gvisor-fork/engine-pro/check-private.sh#L55) — retry 55, 62, 72, 84.
- [projects/home-cluster/platform/substrate/gvisor-fork/engine-pro/engine_pro_test.py](../../projects/home-cluster/platform/substrate/gvisor-fork/engine-pro/engine_pro_test.py#L1011) — retry 1014. budget 1011, 1184, 1250.
- [projects/home-cluster/platform/substrate/gvisor-fork/engine-pro/fetch-pro.py](../../projects/home-cluster/platform/substrate/gvisor-fork/engine-pro/fetch-pro.py#L112) — budget 112.
- [projects/home-cluster/platform/substrate/gvisor-fork/engine-pro/smoke-pro.py](../../projects/home-cluster/platform/substrate/gvisor-fork/engine-pro/smoke-pro.py#L114) — retry 162. budget 114, 151, 164, 233.
- [projects/home-cluster/platform/substrate/gvisor-fork/engine/edge.py](../../projects/home-cluster/platform/substrate/gvisor-fork/engine/edge.py#L31) — budget 31, 52, 63, 113, 123, 139.
- [projects/home-cluster/platform/substrate/gvisor-fork/engine/smoke.py](../../projects/home-cluster/platform/substrate/gvisor-fork/engine/smoke.py#L52) — retry 61, 102. budget 52, 69, 79, 104.
- [projects/home-cluster/platform/substrate/gvisor-fork/gvisor-assets-job.yaml](../../projects/home-cluster/platform/substrate/gvisor-fork/gvisor-assets-job.yaml#L27) — retry 27. budget 28.
- [projects/home-cluster/platform/substrate/gvisor-fork/gvisor_fork_test.py](../../projects/home-cluster/platform/substrate/gvisor-fork/gvisor_fork_test.py#L574) — retry 574, 1299, 1915. budget 1613, 1881.
- [projects/home-cluster/platform/substrate/gvisor-fork/latency/job.yaml](../../projects/home-cluster/platform/substrate/gvisor-fork/latency/job.yaml#L50) — retry 50, 149. budget 52, 151.
- [projects/home-cluster/platform/substrate/gvisor-fork/latency/latency.py](../../projects/home-cluster/platform/substrate/gvisor-fork/latency/latency.py#L133) — retry 235. budget 133, 301, 305, 490.
- [projects/home-cluster/platform/substrate/gvisor-fork/latency/template.yaml](../../projects/home-cluster/platform/substrate/gvisor-fork/latency/template.yaml#L35) — budget 35.
- [projects/home-cluster/platform/substrate/gvisor-fork/x5/job.yaml](../../projects/home-cluster/platform/substrate/gvisor-fork/x5/job.yaml#L20) — retry 20. budget 22.
- [projects/home-cluster/platform/substrate/gvisor-fork/x5/probe.py](../../projects/home-cluster/platform/substrate/gvisor-fork/x5/probe.py#L77) — budget 77.
- [projects/home-cluster/platform/substrate/gvisor-fork/x5/template.yaml](../../projects/home-cluster/platform/substrate/gvisor-fork/x5/template.yaml#L34) — budget 34.
- [projects/home-cluster/platform/substrate/gvisor-fork/x5/x5.py](../../projects/home-cluster/platform/substrate/gvisor-fork/x5/x5.py#L99) — retry 184. budget 99, 250.
- [projects/home-cluster/platform/substrate/resources/microvm-actor-spike.yaml](../../projects/home-cluster/platform/substrate/resources/microvm-actor-spike.yaml#L23) — retry 23. budget 25.
- [projects/home-cluster/platform/substrate/resources/microvm-actor-spike/spike.py](../../projects/home-cluster/platform/substrate/resources/microvm-actor-spike/spike.py#L65) — retry 153, 180. budget 65.
- [projects/home-cluster/platform/substrate/resources/microvm-actor-spike/template.yaml](../../projects/home-cluster/platform/substrate/resources/microvm-actor-spike/template.yaml#L30) — budget 30.
- [projects/home-cluster/platform/substrate/resources/microvm-assets.yaml](../../projects/home-cluster/platform/substrate/resources/microvm-assets.yaml#L24) — retry 24. budget 25.
- [projects/home-cluster/platform/substrate/resources/microvm-assets/stage.py](../../projects/home-cluster/platform/substrate/resources/microvm-assets/stage.py#L31) — retry 31, 57, 61, 62, 64. budget 59.
- [projects/home-cluster/platform/substrate/resources/resources_test.py](../../projects/home-cluster/platform/substrate/resources/resources_test.py#L812) — retry 812.
- [projects/home-cluster/platform/substrate/resources/snapshot-store-copy.yaml](../../projects/home-cluster/platform/substrate/resources/snapshot-store-copy.yaml#L24) — retry 24. budget 25.
- [projects/home-cluster/platform/substrate/resources/snapshot-store.yaml](../../projects/home-cluster/platform/substrate/resources/snapshot-store.yaml#L122) — retry 122.
- [projects/home-cluster/platform/substrate/resources/upstream/substrate/ate-api-server.yaml](../../projects/home-cluster/platform/substrate/resources/upstream/substrate/ate-api-server.yaml#L218) — budget 218.
- [projects/home-cluster/platform/t3-ate/acp/client.go](../../projects/home-cluster/platform/t3-ate/acp/client.go#L91) — client 91, 92, 149, 154. deadline 184. budget 120, 151, 156.
- [projects/home-cluster/platform/t3-ate/acp/git.go](../../projects/home-cluster/platform/t3-ate/acp/git.go#L42) — deadline 42.
- [projects/home-cluster/platform/t3-ate/acp/server.go](../../projects/home-cluster/platform/t3-ate/acp/server.go#L1068) — deadline 1068.
- [projects/home-cluster/platform/t3-ate/acp/server_test.go](../../projects/home-cluster/platform/t3-ate/acp/server_test.go#L925) — server 1241. retry 925, 1507.
- [projects/home-cluster/platform/t3-ate/ate/client.go](../../projects/home-cluster/platform/t3-ate/ate/client.go#L254) — deadline 254.
- [projects/home-cluster/platform/t3-ate/ate/client_test.go](../../projects/home-cluster/platform/t3-ate/ate/client_test.go#L778) — deadline 778, 841. budget 901.
- [projects/home-cluster/platform/t3-ate/bridge/discover.go](../../projects/home-cluster/platform/t3-ate/bridge/discover.go#L36) — client 36, 46.
- [projects/home-cluster/platform/t3-ate/bridge/discover_test.go](../../projects/home-cluster/platform/t3-ate/bridge/discover_test.go#L390) — client 390.
- [projects/home-cluster/platform/t3-ate/bridge/service.go](../../projects/home-cluster/platform/t3-ate/bridge/service.go#L832) — deadline 832. retry 1099, 1100, 1101, 1109, 1166, 1173, 1174, 1175.
- [projects/home-cluster/platform/t3-ate/bridge/service_test.go](../../projects/home-cluster/platform/t3-ate/bridge/service_test.go#L637) — client 1019, 1022, 1027, 1041, 1052, 1062, 1077, 1117, 1128, 1342, 1401, 1427, 1437, 1454, 1462, 1494, 1504, 1516, 1543, 1552, 1791, 1801. retry 637, 640, 641, 675, 676, 995, 1272, 1275, 1286, 1287.
- [projects/home-cluster/platform/t3-ate/bridge/tokenrequest.go](../../projects/home-cluster/platform/t3-ate/bridge/tokenrequest.go#L39) — client 39, 55, 74, 87. deadline 166. budget 88.
- [projects/home-cluster/platform/t3-ate/cmd/t3-ate-bridge/main.go](../../projects/home-cluster/platform/t3-ate/cmd/t3-ate-bridge/main.go#L200) — client 355. server 200, 243, 269. deadline 245, 246, 271, 272, 302, 352. budget 358.
- [projects/home-cluster/platform/t3-ate/deploy/application.yaml](../../projects/home-cluster/platform/t3-ate/deploy/application.yaml#L40) — retry 40, 43.
- [projects/home-cluster/platform/t3-ate/e2e_test.go](../../projects/home-cluster/platform/t3-ate/e2e_test.go#L416) — server 416. budget 493.
- [projects/home-cluster/platform/t3-ate/syncer/syncer_test.go](../../projects/home-cluster/platform/t3-ate/syncer/syncer_test.go#L567) — retry 567, 571, 572, 605, 607, 608, 610, 612, 613.
- [projects/home-cluster/platform/t3-ate/syncer/t3client.go](../../projects/home-cluster/platform/t3-ate/syncer/t3client.go#L43) — client 43, 191, 213. deadline 517, 706, 750. budget 213.
- [projects/home-cluster/platform/t3-ate/thread_lifecycle_replay_test.go](../../projects/home-cluster/platform/t3-ate/thread_lifecycle_replay_test.go#L338) — server 338. budget 469.
- [projects/home-cluster/platform/t3/application.yaml](../../projects/home-cluster/platform/t3/application.yaml#L26) — retry 26, 29.

## How budgets compose

- Personal MCP gives each tool call 30 seconds. The Home Assistant reader propagates that context into its GET, while its default client sets a 15-second limit. Injection replaces the client settings while retaining the request context. See `projects/personal-mcp/mcp.go:191-203` and `projects/personal-mcp/ha.go:79-88,100`.
- The SEPA writer repeats only the first response at status 500 or higher without Retry-After. A transport error returns immediately. The ten-second client timeout applies per attempt. Test a 503 with and without Retry-After and count requests alongside the existing 403 case. See `projects/scotland-connector/cmd/hikes-writer/sepa.go:93-104,174` and `projects/scotland-connector/cmd/hikes-writer/sepa_test.go:79-90`.
- Aurora paces successive sites by one second. The select observes cancellation between sites, and an upstream failure ends collection. The command passes its three-minute context into collection alongside a zero-value client. See `projects/scotland-connector/internal/aurora/producer.go:153-172` and `projects/scotland-connector/cmd/stars-aurora/main.go:78-80`.
- The scan router limits dialing and TLS handshakes to two seconds each. Its POST inherits the gate deadline through the traced request context. The scan listener independently allows ten seconds for reads and writes. The router test exercises expiry and unreachable targets. See `projects/home-cluster/platform/substrate/egress-scan/gate/router.go:98-116,134`, `projects/home-cluster/platform/substrate/egress-scan/gate/gate.go:64`, `projects/home-cluster/platform/substrate/egress-scan/gate/main.go:59-68` and `projects/home-cluster/platform/substrate/egress-scan/gate/tls_test.go:296`.
- ACP separates control calls with a client timeout from streaming turns whose lifetime follows the context. Preserve cancellation of an active stream when tuning control deadlines. See `projects/home-cluster/platform/t3-ate/acp/client.go:149-157` and `projects/home-cluster/platform/t3-ate/acp/server_test.go:1308`.
- Garage retries errors ending in 403 or 404 when waiting for key propagation. Six attempts permit five five-second sleeps. Verify another status returns on the first attempt and persistent 404 stops on the sixth. See `projects/home-cluster/platform/garage/resources/garage_init.py:430-442`.
- Edge trust sync checks a monotonic deadline after reading the Secret and sleeps a full poll interval. Verify a missing Secret at expiry produces the diagnostic and account for the last request and sleep in the Job budget. See `projects/home-cluster/platform/edge/chart/files/factory_auth_trust_sync.py:79-107`.
- Asset staging retries opening a URL after an OS error with linearly increasing waits and a 60-second socket timeout. Reading and hashing the body happens after open_url returns. Test a mid-body disconnect separately from an open failure. See `projects/home-cluster/platform/substrate/gvisor-fork/assets/stage.py:45-53,66-78`.

## Polling, reconciliation and test waits

Each entry pairs the repeat condition with the wait inside its body. A fixed attempt count bounds the number of calls. Its elapsed time also depends on each call and sleep.

- `projects/home-cluster/platform/authentik/chart/runtime/check.sh:11-16` — `for ((attempt = 1; attempt <= 60; attempt++)); do` reaches `sleep 5`.
- `projects/home-cluster/platform/authentik/chart/runtime/social.py:27-70` — loop condition or iterable `('factory-auth.yaml', 'factory-kubectl.yaml', 'factory-social.yaml', 'bosun-apply.yaml')`, wait `sleep(2)` (L65).
- `projects/home-cluster/platform/authentik/chart/runtime/social.py:58-68` — loop condition or iterable `range(30)`, wait `sleep(2)` (L65).
- `projects/home-cluster/platform/authentik/resources/secret_init.py:137-152` — loop condition or iterable `COPIES`, wait `time.sleep(10)` (L143).
- `projects/home-cluster/platform/authentik/resources/secret_init.py:141-144` — loop condition or iterable `current is None and time.monotonic() < deadline`, wait `time.sleep(10)` (L143).
- `projects/home-cluster/platform/edge/chart/files/factory_auth_trust_sync.py:87-106` — loop condition or iterable `True`, wait `sleep(poll_interval)` (L106).
- `projects/home-cluster/platform/edge/tests/oidc/run.sh:163-169` — `for _ in {1..30}; do` reaches `sleep 1`.
- `projects/home-cluster/platform/edge/tests/oidc/run.sh:205-207` — `for _ in {1..15}; do` reaches `sleep 1`.
- `projects/home-cluster/platform/edge/tests/oidc/run.sh:260-262` — `for _ in {1..15}; do` reaches `sleep 1`.
- `projects/home-cluster/platform/edge/tests/oidc/run.sh:311-313` — `for _ in {1..15}; do` reaches `sleep 1`.
- `projects/home-cluster/platform/edge/tests/oidc/session.py:41-52` — loop condition or iterable `True`, wait `time.sleep(1)` (L52).
- `projects/home-cluster/platform/edge/tests/oidc/session.py:183-187` — loop condition or iterable `True`, wait `time.sleep(1)` (L187).
- `projects/home-cluster/platform/edge/tests/oidc/session.py:220-247` — loop condition or iterable `True`, wait `time.sleep(1)` (L247).
- `projects/home-cluster/platform/edge/tests/oidc/session.py:278-291` — loop condition or iterable `True`, wait `time.sleep(1)` (L291).
- `projects/home-cluster/platform/garage/resources/garage_init.py:436-442` — loop condition or iterable `range(1, tries + 1)`, wait `time.sleep(wait)` (L442).
- `projects/home-cluster/platform/garage/resources/garage_init.py:544-562` — loop condition or iterable `True`, wait `time.sleep(10)` (L562).
- `projects/home-cluster/platform/grafana/resources/provision_viewer.py:85-86` — loop condition or iterable `True`, wait `time.sleep(86400)` (L86).
- `projects/home-cluster/platform/grafana/tests/provision.py:37-42` — loop condition or iterable `range(90)`, wait `time.sleep(1)` (L42).
- `projects/home-cluster/platform/grafana/tests/viewer_read.py:31-41` — loop condition or iterable `range(30)`, wait `time.sleep(1)` (L41).
- `projects/home-cluster/platform/onepassword/tests/isolated.sh:31-34` — `for _ in {1..60}; do` reaches `sleep 1`.
- `projects/home-cluster/platform/onepassword/tests/isolated.sh:53-55` — `for _ in {1..30}; do` reaches `sleep 1`.
- `projects/home-cluster/platform/otel-collector/chart/collector_optin_test.py:1034-1042` — loop condition or iterable `range(300)`, wait `time.sleep(0.1)` (L1040).
- `projects/home-cluster/platform/otel-collector/chart/collector_optin_test.py:1544-1550` — loop condition or iterable `range(100)`, wait `time.sleep(0.1)` (L1548).
- `projects/home-cluster/platform/prometheus/resources/cloudflare_exporter.py:193-195` — loop condition or iterable `True`, wait `time.sleep(interval)` (L195).
- `projects/home-cluster/platform/substrate/egress-scan/gate/provision/provision.py:154-162` — loop condition or iterable `range(GET_TRIES)`, wait `time.sleep(POLL)` (L156).
- `projects/home-cluster/platform/substrate/egress-scan/gate/provision/provision.py:176-199` — loop condition or iterable `True`, wait `time.sleep(POLL)` (L199).
- `projects/home-cluster/platform/substrate/egress-scan/gate/provision/provision.py:336-352` — loop condition or iterable `range(GET_TRIES)`, wait `time.sleep(POLL)` (L338).
- `projects/home-cluster/platform/substrate/gvisor-fork/assets/stage.py:46-53` — loop condition or iterable `range(1, ATTEMPTS + 1)`, wait `time.sleep(5 * attempt)` (L53).
- `projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/legacy-provision.py:150-158` — loop condition or iterable `range(GET_TRIES)`, wait `time.sleep(POLL)` (L152).
- `projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/legacy-provision.py:167-190` — loop condition or iterable `True`, wait `time.sleep(POLL)` (L190).
- `projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/legacy-provision.py:334-350` — loop condition or iterable `range(GET_TRIES)`, wait `time.sleep(POLL)` (L336).
- `projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/provision.py:150-158` — loop condition or iterable `range(GET_TRIES)`, wait `time.sleep(POLL)` (L152).
- `projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/provision.py:167-190` — loop condition or iterable `True`, wait `time.sleep(POLL)` (L190).
- `projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/provision.py:334-350` — loop condition or iterable `range(GET_TRIES)`, wait `time.sleep(POLL)` (L336).
- `projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/v3-provision.py:150-158` — loop condition or iterable `range(GET_TRIES)`, wait `time.sleep(POLL)` (L152).
- `projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/v3-provision.py:167-190` — loop condition or iterable `True`, wait `time.sleep(POLL)` (L190).
- `projects/home-cluster/platform/substrate/gvisor-fork/code-runner/provision/v3-provision.py:334-350` — loop condition or iterable `range(GET_TRIES)`, wait `time.sleep(POLL)` (L336).
- `projects/home-cluster/platform/substrate/gvisor-fork/conformance/conformance.py:208-223` — loop condition or iterable `True`, wait `time.sleep(POLL)` (L223).
- `projects/home-cluster/platform/substrate/gvisor-fork/engine-pro/engine_pro_test.py:1009-1014` — loop condition or iterable `range(50)`, wait `time.sleep(0.1)` (L1014).
- `projects/home-cluster/platform/substrate/gvisor-fork/engine/smoke.py:50-61` — loop condition or iterable `time.monotonic() - start < limit`, wait `time.sleep(0.2)` (L61).
- `projects/home-cluster/platform/substrate/gvisor-fork/gvisor-assets-job.yaml:67-76` — `for i in $(seq 1 60); do` reaches `sleep 5`.
- `projects/home-cluster/platform/substrate/gvisor-fork/latency/latency.py:221-235` — loop condition or iterable `True`, wait `time.sleep(POLL)` (L235).
- `projects/home-cluster/platform/substrate/gvisor-fork/x5/x5.py:181-184` — loop condition or iterable `not ready()`, wait `time.sleep(POLL)` (L184).
- `projects/home-cluster/platform/substrate/resources/microvm-actor-spike.yaml:66-73` — `for i in $(seq 1 120); do` reaches `sleep 10`.
- `projects/home-cluster/platform/substrate/resources/microvm-actor-spike/spike.py:139-153` — loop condition or iterable `True`, wait `time.sleep(POLL)` (L153).
- `projects/home-cluster/platform/substrate/resources/microvm-assets.yaml:64-73` — `for i in $(seq 1 60); do` reaches `sleep 5`.
- `projects/home-cluster/platform/substrate/resources/microvm-assets/stage.py:57-64` — loop condition or iterable `range(1, ATTEMPTS + 1)`, wait `time.sleep(5 * attempt)` (L64).
- `projects/home-cluster/platform/substrate/resources/patches/postgres.yaml:23-24` — `until psql -U "${POSTGRES_USER}" -d postgres -Atc 'SELECT 1' >/dev/null 2>&1; do` reaches `sleep 1`.
- `projects/home-cluster/platform/substrate/resources/snapshot-store.yaml:152-162` — `for i in $(seq 1 60); do` reaches `sleep 2`.
- `projects/home-cluster/platform/substrate/resources/upstream/postgres.yaml:62-73` — `while true; do` reaches `sleep "${INTERVAL}" &`.
- `projects/home-cluster/platform/substrate/resources/upstream/postgres.yaml:160-161` — `until psql -U "${POSTGRES_USER}" -d postgres -Atc 'SELECT 1' >/dev/null 2>&1; do` reaches `sleep 1`.
- `projects/scotland-connector/chart/rate_limit_acceptance_test.py:252-262` — loop condition or iterable `time.monotonic() < deadline`, wait `time.sleep(0.05)` (L260).

## Tests for deadline and retry behavior

These are source assertions and named test cases. Each entry identifies a regression test to run when changing the corresponding boundary.

- `projects/home-cluster/platform/substrate/egress-scan/detect/detect_test.go:106` — `TestCallerCancellationIsNoVerdict`.
- `projects/home-cluster/platform/substrate/egress-scan/detect/detect_test.go:186` — `TestScanWithinBudgetReplacesTheDeadline`.
- `projects/home-cluster/platform/substrate/egress-scan/detect/gitleaks/gitleaks_test.go:110` — `TestRegexReaderStopsAfterCancellation`.
- `projects/home-cluster/platform/substrate/egress-scan/gate/gate_test.go:176` — `TestDeadlineHeaderReachesTheRouter`.
- `projects/home-cluster/platform/substrate/egress-scan/gate/gate_test.go:204` — `TestDeadlineDefaultCapAndBadValues`.
- `projects/home-cluster/platform/substrate/egress-scan/gate/gate_test.go:387` — `TestChildCrashMidRequestRetriesOnceAndReplenishes`.
- `projects/home-cluster/platform/substrate/egress-scan/gate/gate_test.go:530` — `TestDeadlineHeaderCannotOverflow`.
- `projects/home-cluster/platform/substrate/egress-scan/gate/gate_test.go:608` — `TestShutdownOrderIsDrainDelayThenListenersThenPoolThenAdmin`.
- `projects/home-cluster/platform/substrate/egress-scan/gate/pool_test.go:287` — `TestShutdownDeletesEveryChild`.
- `projects/home-cluster/platform/substrate/egress-scan/gate/tls_test.go:296` — `TestRouterDeadlineAndUnreachable`.
- `projects/home-cluster/platform/substrate/egress-scan/llm_body_test.go:102` — `TestLargeLLMBodyScansUnderARouteDeadline`.
- `projects/home-cluster/platform/substrate/egress-scan/llm_body_test.go:138` — `TestRouteDeadlineReplacesTheDetectorDeadline`.
- `projects/home-cluster/platform/substrate/egress-scan/llm_body_test.go:161` — `TestParseRouteDeadlines`.
- `projects/home-cluster/platform/t3-ate/acp/server_test.go:848` — `TestConcurrentCancelWhilePromptInFlight`.
- `projects/home-cluster/platform/t3-ate/acp/server_test.go:1308` — `TestHTTPClientOverHTTPURLAndContextCancel`.
- `projects/home-cluster/platform/t3-ate/acp/server_test.go:1485` — `TestServerServeUnblocksOnContextCancel`.
- `projects/home-cluster/platform/t3-ate/acp/server_test.go:2237` — `TestCancelRequestBeforeTaskID`.
- `projects/home-cluster/platform/t3-ate/bridge/service_test.go:625` — `TestRunTurnAutoRevertCrashedSessionAndPlacementWaitRetry`.
- `projects/home-cluster/platform/t3-ate/bridge/service_test.go:898` — `TestCancelSuspendRevertDeleteActions`.
- `projects/home-cluster/platform/t3-ate/bridge/service_test.go:1231` — `TestCancelTurnRejectsCrossSessionTaskOwnership`.
- `projects/home-cluster/platform/t3-ate/bridge/service_test.go:1267` — `TestRunTurnNotAcceptedFailsPromptlyAndDisconnectCancelsRemoteTask`.
- `projects/home-cluster/platform/t3-ate/syncer/syncer_test.go:578` — `TestRunRetriesConflictingSettlement`.

## Go call sites and direct test references

The middle column gives the expression that establishes the boundary. The last column identifies tests in the package that name the enclosing function or method. These are candidate tests. Methods on different receivers can share a name, so a name match alone cannot establish reachability. “Unverified” means the boundary still needs a behavioral assertion or a trace through an indirect caller.

| Source | Boundary inside the enclosing function | Direct test references |
| --- | --- | --- |
| `projects/home-cluster/platform/argocd/healer/main.go:28` | `package initialization` · `client  = http.Client{Timeout: 45 * time.Second}` | Unverified |
| `projects/home-cluster/platform/argocd/healer/main.go:412` | `main` · `go func() { log.Fatal(http.ListenAndServe(":9091", nil)) }()` | Unverified |
| `projects/home-cluster/platform/substrate/egress-scan/detect/detecttest/conformance.go:158` | `Conformance` · `ctx, cancel := context.WithTimeout(context.Background(), full/10)` | Unverified |
| `projects/home-cluster/platform/substrate/egress-scan/detect/host.go:111` | `ScanWithin` · `callCtx, cancel = context.WithTimeout(ctx, limit)` | `projects/home-cluster/platform/substrate/egress-scan/detect/detect_test.go:194` |
| `projects/home-cluster/platform/substrate/egress-scan/gate/gate.go:64` | `serveScan` · `ctx, cancel := context.WithTimeout(r.Context(), deadline)` | Unverified |
| `projects/home-cluster/platform/substrate/egress-scan/gate/gate.go:155` | `scan` · `for attempt := 0; attempt < 2; attempt++ {` | Unverified |
| `projects/home-cluster/platform/substrate/egress-scan/gate/main.go:59` | `run` · `scan := &http.Server{` | `projects/home-cluster/platform/substrate/egress-scan/gate/pool_test.go:75` |
| `projects/home-cluster/platform/substrate/egress-scan/gate/main.go:64` | `run` · `admin := &http.Server{` | `projects/home-cluster/platform/substrate/egress-scan/gate/pool_test.go:75` |
| `projects/home-cluster/platform/substrate/egress-scan/gate/main.go:70` | `run` · `for _, s := range []*http.Server{scan, admin} {` | `projects/home-cluster/platform/substrate/egress-scan/gate/pool_test.go:75` |
| `projects/home-cluster/platform/substrate/egress-scan/gate/main.go:102` | `shutdownInOrder` · `grace, cancel := context.WithTimeout(context.Background(), cfg.ShutdownGrace)` | `projects/home-cluster/platform/substrate/egress-scan/gate/gate_test.go:628` |
| `projects/home-cluster/platform/substrate/egress-scan/gate/pool.go:178` | `listOwn` · `cctx, cancel := context.WithTimeout(ctx, p.cfg.APICallTimeout)` | Unverified |
| `projects/home-cluster/platform/substrate/egress-scan/gate/pool.go:190` | `deleteOne` · `cctx, cancel := context.WithTimeout(ctx, p.cfg.APICallTimeout)` | Unverified |
| `projects/home-cluster/platform/substrate/egress-scan/gate/pool.go:295` | `replenish` · `ctx, cancel := context.WithTimeout(p.baseCtx, p.cfg.APICallTimeout*2)` | Unverified |
| `projects/home-cluster/platform/substrate/egress-scan/gate/router.go:111` | `newHTTPRouter` · `client: &http.Client{` | `projects/home-cluster/platform/substrate/egress-scan/gate/tls_test.go:313` |
| `projects/home-cluster/platform/substrate/egress-scan/main.go:80` | `main` · `metricsServer := &http.Server{` | Unverified |
| `projects/home-cluster/platform/substrate/egress-scan/scan.go:64` | `Check` · `scanCtx, cancel = context.WithTimeout(ctx, deadline)` | `projects/home-cluster/platform/substrate/egress-scan/labels_test.go:158`, `projects/home-cluster/platform/substrate/egress-scan/llm_body_test.go:110`, `projects/home-cluster/platform/substrate/egress-scan/scan_test.go:113` |
| `projects/home-cluster/platform/substrate/gvisor-fork/code-runner/gate/gate.go:64` | `serveScan` · `ctx, cancel := context.WithTimeout(r.Context(), deadline)` | Unverified |
| `projects/home-cluster/platform/substrate/gvisor-fork/code-runner/gate/gate.go:155` | `scan` · `for attempt := 0; attempt < 2; attempt++ {` | Unverified |
| `projects/home-cluster/platform/substrate/gvisor-fork/code-runner/gate/main.go:74` | `run` · `scan := &http.Server{` | Unverified |
| `projects/home-cluster/platform/substrate/gvisor-fork/code-runner/gate/main.go:79` | `run` · `admin := &http.Server{` | Unverified |
| `projects/home-cluster/platform/substrate/gvisor-fork/code-runner/gate/main.go:85` | `run` · `for _, s := range []*http.Server{scan, admin} {` | Unverified |
| `projects/home-cluster/platform/substrate/gvisor-fork/code-runner/gate/main.go:117` | `shutdownInOrder` · `grace, cancel := context.WithTimeout(context.Background(), cfg.ShutdownGrace)` | Unverified |
| `projects/home-cluster/platform/substrate/gvisor-fork/code-runner/gate/pool.go:178` | `listOwn` · `cctx, cancel := context.WithTimeout(ctx, p.cfg.APICallTimeout)` | Unverified |
| `projects/home-cluster/platform/substrate/gvisor-fork/code-runner/gate/pool.go:190` | `deleteOne` · `cctx, cancel := context.WithTimeout(ctx, p.cfg.APICallTimeout)` | Unverified |
| `projects/home-cluster/platform/substrate/gvisor-fork/code-runner/gate/pool.go:295` | `replenish` · `ctx, cancel := context.WithTimeout(p.baseCtx, p.cfg.APICallTimeout*2)` | Unverified |
| `projects/home-cluster/platform/substrate/gvisor-fork/code-runner/gate/router.go:111` | `newHTTPRouter` · `client: &http.Client{` | Unverified |
| `projects/home-cluster/platform/t3-ate/acp/client.go:149` | `NewHTTPClient` · `controlHTTP: &http.Client{` | `projects/home-cluster/platform/t3-ate/acp/server_test.go:1245` |
| `projects/home-cluster/platform/t3-ate/acp/client.go:154` | `NewHTTPClient` · `streamHTTP: &http.Client{` | `projects/home-cluster/platform/t3-ate/acp/server_test.go:1245` |
| `projects/home-cluster/platform/t3-ate/acp/client.go:184` | `execTokenCmd` · `cmdCtx, cancel := context.WithTimeout(ctx, defaultTokenCmdTimeout)` | Unverified |
| `projects/home-cluster/platform/t3-ate/acp/git.go:42` | `DetectGitContext` · `detectCtx, cancel := context.WithTimeout(ctx, gitDetectTimeout)` | Unverified |
| `projects/home-cluster/platform/t3-ate/acp/server.go:1068` | `handleSessionCancel` · `cancelCtx, cancel := context.WithTimeout(ctx, 10*time.Second)` | Unverified |
| `projects/home-cluster/platform/t3-ate/ate/client.go:254` | `withDefaultTimeout` · `return context.WithTimeout(ctx, d)` | Unverified |
| `projects/home-cluster/platform/t3-ate/bridge/service.go:832` | `executeTurn` · `cancelCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)` | Unverified |
| `projects/home-cluster/platform/t3-ate/bridge/tokenrequest.go:87` | `newKubeHTTPClient` · `return &http.Client{` | Unverified |
| `projects/home-cluster/platform/t3-ate/bridge/tokenrequest.go:166` | `TokenSource` · `ctx, cancel := context.WithTimeout(context.Background(), defaultTokenRequestTimeout)` | `projects/home-cluster/platform/t3-ate/bridge/tokenrequest_test.go:72` |
| `projects/home-cluster/platform/t3-ate/cmd/t3-ate-bridge/main.go:243` | `run` · `srv: &http.Server{` | Unverified |
| `projects/home-cluster/platform/t3-ate/cmd/t3-ate-bridge/main.go:269` | `run` · `srv: &http.Server{` | Unverified |
| `projects/home-cluster/platform/t3-ate/cmd/t3-ate-bridge/main.go:302` | `run` · `shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)` | Unverified |
| `projects/home-cluster/platform/t3-ate/cmd/t3-ate-bridge/main.go:352` | `runUnixProbe` · `ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)` | Unverified |
| `projects/home-cluster/platform/t3-ate/cmd/t3-ate-bridge/main.go:355` | `runUnixProbe` · `client := &http.Client{` | Unverified |
| `projects/home-cluster/platform/t3-ate/syncer/t3client.go:213` | `NewT3RPCClient` · `httpClient = &http.Client{Timeout: 15 * time.Second}` | `projects/home-cluster/platform/t3-ate/syncer/syncer_test.go:170` |
| `projects/home-cluster/platform/t3-ate/syncer/t3client.go:517` | `dialRPC` · `dialCtx, cancel := context.WithTimeout(ctx, 15*time.Second)` | Unverified |
| `projects/home-cluster/platform/t3-ate/syncer/t3client.go:706` | `mintLocalSessionToken` · `cmdCtx, cancel := context.WithTimeout(ctx, 15*time.Second)` | Unverified |
| `projects/home-cluster/platform/t3-ate/syncer/t3client.go:750` | `runTokenCommand` · `cmdCtx, cancel := context.WithTimeout(ctx, 15*time.Second)` | Unverified |
| `projects/personal-mcp/cmd/personal-mcp/main.go:144` | `run` · `mcpSrv := &http.Server{` | Unverified |
| `projects/personal-mcp/cmd/personal-mcp/main.go:151` | `run` · `adminSrv := &http.Server{` | Unverified |
| `projects/personal-mcp/cmd/personal-mcp/main.go:185` | `run` · `shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)` | Unverified |
| `projects/personal-mcp/ha.go:79` | `httpClient` · `func (r *Reader) httpClient() *http.Client {` | Unverified |
| `projects/personal-mcp/ha.go:83` | `httpClient` · `return &http.Client{` | Unverified |
| `projects/personal-mcp/mcp.go:191` | `call` · `ctx, cancel := context.WithTimeout(ctx, 30*time.Second)` | Unverified |
| `projects/scotland-connector/cmd/connector/main.go:280` | `loadUntilReady` · `for backoff := time.Second; ctx.Err() == nil; backoff = min(2*backoff, 30*time.Second) {` | `projects/scotland-connector/cmd/connector/main_test.go:239` |
| `projects/scotland-connector/cmd/connector/main.go:281` | `loadUntilReady` · `rctx, cancel := context.WithTimeout(ctx, 30*time.Second)` | `projects/scotland-connector/cmd/connector/main_test.go:239` |
| `projects/scotland-connector/cmd/connector/main.go:302` | `run` · `a, err := newApp(cfg, log, &http.Client{Timeout: 30 * time.Second})` | Unverified |
| `projects/scotland-connector/cmd/connector/main.go:310` | `run` · `publicSrv := &http.Server{` | Unverified |
| `projects/scotland-connector/cmd/connector/main.go:319` | `run` · `adminSrv := &http.Server{Addr: cfg.adminAddr, Handler: a.admin, ReadHeaderTimeout: 5 * time.Second}` | Unverified |
| `projects/scotland-connector/cmd/connector/main.go:321` | `run` · `for _, srv := range []*http.Server{publicSrv, adminSrv} {` | Unverified |
| `projects/scotland-connector/cmd/connector/main.go:357` | `run` · `sctx, cancel := context.WithTimeout(context.Background(), cfg.shutdownGrace)` | Unverified |
| `projects/scotland-connector/cmd/hikes-writer/main.go:40` | `package initialization` · `var client = &http.Client{Timeout: 30 * time.Second}` | Unverified |
| `projects/scotland-connector/cmd/hikes-writer/roadworks.go:206` | `roadworks` · `hc := &http.Client{Timeout: 5 * time.Minute}` | Unverified |
| `projects/scotland-connector/cmd/hikes-writer/sepa.go:93` | `fetchLevels` · `for attempt := 0; ; attempt++ {` | Unverified |
| `projects/scotland-connector/cmd/hikes-writer/sepa.go:174` | `sepa` · `client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}` | Unverified |
| `projects/scotland-connector/cmd/hikes-writer/transport.go:248` | `publishTransport` · `hc := http.Client{Timeout: 15 * time.Minute}` | Unverified |
| `projects/scotland-connector/cmd/hikes-writer/ukv.go:493` | `ukv` · `hc := &http.Client{Timeout: 2 * time.Minute}` | Unverified |
| `projects/scotland-connector/cmd/stars-aurora/main.go:78` | `run` · `ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)` | `projects/scotland-connector/cmd/stars-aurora/main_test.go:28` |
| `projects/scotland-connector/cmd/stars-aurora/main.go:80` | `run` · `in, err := aurora.Collect(ctx, &http.Client{}, points, time.Now)` | `projects/scotland-connector/cmd/stars-aurora/main_test.go:28` |
| `projects/scotland-connector/cmd/stars-forecast/main.go:374` | `run` · `return importPlaces(ctx, state, &http.Client{Timeout: 15 * time.Minute}, os.Getenv("OS_OPEN_NAMES_LISTING"))` | `projects/scotland-connector/cmd/stars-forecast/forecast_test.go:120` |
| `projects/scotland-connector/cmd/stars-forecast/main.go:409` | `run` · `client := &http.Client{Timeout: 30 * time.Second}` | `projects/scotland-connector/cmd/stars-forecast/forecast_test.go:120` |
| `projects/scotland-connector/cmd/warnings-producer/main.go:63` | `publicationFromEnv` · `}, &http.Client{Timeout: 10 * time.Second})` | `projects/scotland-connector/cmd/warnings-producer/main_test.go:96` |
| `projects/scotland-connector/cmd/warnings-producer/main.go:118` | `main` · `ctx, cancel := context.WithTimeout(context.Background(), 75*time.Second)` | Unverified |
| `projects/scotland-connector/internal/r2/client.go:63` | `New` · `httpClient = &http.Client{Timeout: 30 * time.Second}` | `projects/scotland-connector/internal/r2/client_test.go:67` |
| `projects/scotland-connector/internal/store/access.go:53` | `Run` · `rctx, cancel := context.WithTimeout(ctx, s.interval)` | `projects/scotland-connector/internal/store/store_test.go:231`, `projects/scotland-connector/internal/store/summits_test.go:48` |
| `projects/scotland-connector/internal/store/aurora.go:55` | `Run` · `c, cancel := context.WithTimeout(ctx, 30*time.Second)` | `projects/scotland-connector/internal/store/store_test.go:231`, `projects/scotland-connector/internal/store/summits_test.go:48` |
| `projects/scotland-connector/internal/store/hills.go:45` | `Run` · `rctx, cancel := context.WithTimeout(ctx, s.interval)` | `projects/scotland-connector/internal/store/store_test.go:231`, `projects/scotland-connector/internal/store/summits_test.go:48` |
| `projects/scotland-connector/internal/store/roadworks.go:58` | `Run` · `c, cancel := context.WithTimeout(ctx, 30*time.Second)` | `projects/scotland-connector/internal/store/store_test.go:231`, `projects/scotland-connector/internal/store/summits_test.go:48` |
| `projects/scotland-connector/internal/store/store.go:229` | `Run` · `rctx, cancel := context.WithTimeout(ctx, s.cfg.Interval)` | `projects/scotland-connector/internal/store/store_test.go:231`, `projects/scotland-connector/internal/store/summits_test.go:48` |
| `projects/scotland-connector/internal/store/summits.go:73` | `Run` · `c, cancel := context.WithTimeout(ctx, 30*time.Second)` | `projects/scotland-connector/internal/store/store_test.go:231`, `projects/scotland-connector/internal/store/summits_test.go:48` |
| `projects/scotland-connector/internal/store/walks.go:130` | `refreshLogged` · `rctx, cancel := context.WithTimeout(ctx, s.interval)` | Unverified |
| `projects/scotland-connector/internal/store/warnings.go:72` | `Run` · `c, cancel := context.WithTimeout(ctx, 30*time.Second)` | `projects/scotland-connector/internal/store/store_test.go:231`, `projects/scotland-connector/internal/store/summits_test.go:48` |
| `projects/scotland-connector/internal/warnings/producer.go:143` | `Collect` · `client := &http.Client{Transport: transport, Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}` | `projects/scotland-connector/internal/warnings/warnings_test.go:257` |
| `projects/trips/ingest/main.go:334` | `main` · `server := http.Server{Addr: ":8080", Handler: mux, ReadTimeout: 2 * time.Minute, ReadHeaderTimeout: 10 * time.Second}` | Unverified |
