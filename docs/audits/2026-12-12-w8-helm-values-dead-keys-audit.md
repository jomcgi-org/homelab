# Factory Helm values audit

The route has two names. Either flag enables the same resource when the broker is enabled. The top-level form carries a rollback rationale, while the nested form has no adjacent explanation. Document the alias and retain the two-name test through the supported rollback window. `projects/factory/chart/values.yaml:179-184`, `projects/factory/chart/templates/codex-admin-route.yaml:1`, `projects/factory/chart/chart_test.py:2811-2819`.

The trial image tag is package metadata. The workload uses repository and digest, but the package test explicitly requires the tag. Document that distinction alongside the image defaults and verify both the packaged values and the rendered workload before considering removal. `projects/factory/chart/values.yaml:186-190`, `projects/factory/chart/templates/_binding.tpl:226`, `projects/factory/chart/BUILD:57`, `projects/factory/chart/package_test.py:20-23`, `projects/factory/chart/package_test.py:143-145`.

The Application combines the published chart with the Git override at `projects/factory/deploy/application.yaml:23-36`. The two inventories below use YAML mapping keys, including fields inside list entries. Matching positions inside sequences do not establish an independent Helm override because the overlay supplies the list as a unit (see the empty default in `projects/factory/chart/values.yaml:498` and its binding consumer in `projects/factory/chart/templates/repositories.yaml:9-18`).

## Findings and verification priorities

1. Correct the scope of the placeholder comment. It says all subsequent sections reject configuration, yet the guard rejects nonempty providers and the CI kick switch renders a CronJob. Verify the revised description against both the rejection and enabled/disabled render tests. `projects/factory/chart/values.yaml:2303-2309`, `projects/factory/chart/templates/validate.yaml:12-13`, `projects/factory/chart/templates/ci-kick.yaml:7`, `projects/factory/chart/chart_test.py:660-661`, `projects/factory/chart/ci_kick_test.py:194-200`.
2. Removing all 14 equal scalar overrides outside lists from a temporary copy produced a byte-identical Helm render. Examples include the database mode and port, OTLP port, and Discord rate limits (`projects/factory/deploy/values.yaml:12-18`, `projects/factory/deploy/values.yaml:31`, `projects/factory/deploy/values.yaml:969-972`). Review equal overrides in the inventory for intentional cluster pins. Remove a candidate only after comparing full deploy renders before and after and checking whether it belongs to a replacement list. The deployment selects this file explicitly. `projects/factory/deploy/application.yaml:32-36`.
3. Trace unresolved references through dependency templates, helper arguments, and serialized maps before deleting any field. Verify with a single-value mutation under its enabled feature and an assertion on the affected manifest or validation error. Dependency switches and binding helper dispatch illustrate both boundaries. `projects/factory/chart/Chart.yaml:7-20`, `projects/factory/chart/templates/repositories.yaml:9-18`.

## Inventory conventions

C and D identify `projects/factory/chart/values.yaml:1` and `projects/factory/deploy/values.yaml:1`. Numbers in those columns are source lines. A star denotes an immediately preceding or inline YAML comment, a narrow documentation indicator. An equals sign marks equal scalar tag and content. Reader evidence records a static template expression or a local variable rooted at that path. “Via” cites a containing map read, which alone cannot prove the individual field changes a manifest. A test citation identifies a literal Helm assignment, not exhaustive behavioral coverage. A dash means this search produced no witness. The dependency and validation boundaries are visible at `projects/factory/chart/Chart.yaml:7-20` and `projects/factory/chart/templates/validate.yaml:1-13`.

Schema description numbers refer to `projects/factory/chart/values.schema.json:1`. They identify field-level descriptions reached through properties, array items, or a referenced parent definition. Missing local and schema markers indicate candidates for documentation review, including fields explained collectively by parent comments.

### `kagent`

| Key | C | D | Schema description | Reader | Test assignment |
| --- | --- | --- | --- | --- | --- |
| `kagent` | 10★ | 90 | 111 | Dependency `projects/factory/chart/Chart.yaml:12` | — |
| `kagent.mode` | 18★ | — | — | `projects/factory/chart/templates/_helpers.tpl:16` | `projects/factory/chart/chart_test.py:646` |
| `kagent.enabled` | 19 | — | 120 | `projects/factory/chart/templates/semgrep-sync.yaml:21` | `projects/factory/chart/chart_test.py:646` |
| `kagent.fullnameOverride` | 25★ | — | — | `projects/factory/chart/templates/_connector.tpl:28` | `projects/factory/chart/reviewer_test.py:1614` |
| `kagent.namespaceOverride` | 26 | — | — | `projects/factory/chart/templates/_helpers.tpl:11` | `projects/factory/chart/reviewer_test.py:1613` |
| `kagent.rbac` | 32★ | 106★ | — | `projects/factory/chart/charts/kagent-1.0.1.tgz!kagent/templates/_helpers.tpl:106` | — |
| `kagent.rbac.namespaces` | 33 | 107 | — | `projects/factory/chart/templates/_invariant-agent.tpl:30` | `projects/factory/chart/arbiter_test.py:80` |
| `kagent.kagent-tools` | 37★ | — | — | Dependency `projects/factory/chart/Chart.yaml:12` | — |
| `kagent.kagent-tools.enabled` | 38 | — | — | Dependency `projects/factory/chart/Chart.yaml:12` | — |
| `kagent.providers` | 42★ | — | — | `projects/factory/chart/charts/kagent-1.0.1.tgz!kagent/templates/modelconfig-secret.yaml:1` | — |
| `kagent.config` | 44 | 188★ | — | `projects/factory/chart/templates/connector.yaml:30` | — |
| `kagent.config.server` | 49★ | 214★ | — | Via `projects/factory/chart/templates/connector.yaml:30` | — |
| `kagent.config.server.auth` | 50 | 215 | — | Via `projects/factory/chart/templates/connector.yaml:30` | — |
| `kagent.config.server.auth.mode` | 55★ | — | — | Via `projects/factory/chart/templates/connector.yaml:30` | — |
| `kagent.config.substrate` | 56 | — | — | Via `projects/factory/chart/templates/connector.yaml:30` | — |
| `kagent.config.substrate.apiEndpoint` | 57 | — | — | Via `projects/factory/chart/templates/connector.yaml:30` | — |
| `kagent.config.substrate.routerUrl` | 58 | — | — | Via `projects/factory/chart/templates/connector.yaml:30` | — |
| `kagent.config.substrate.actorJwtIssuer` | 59 | — | — | `projects/factory/chart/templates/broker.yaml:73` | — |
| `kagent.controller` | 61 | 111★ | — | Dependency `projects/factory/chart/Chart.yaml:12` | — |
| `kagent.controller.substrateClientCertificate` | 64★ | — | — | Dependency `projects/factory/chart/Chart.yaml:12` | — |
| `kagent.controller.substrateClientCertificate.enabled` | 65 | — | — | `projects/factory/chart/charts/kagent-1.0.1.tgz!kagent/templates/controller-configmap.yaml:31` | — |
| `kagent.controller.serviceAccount` | 66 | — | — | Dependency `projects/factory/chart/Chart.yaml:12` | — |
| `kagent.controller.serviceAccount.name` | 69★ | — | — | `projects/factory/chart/charts/kagent-1.0.1.tgz!kagent/templates/_helpers.tpl:199` | — |
| `kagent.controller.serviceAccount.annotations` | 72★ | — | — | `projects/factory/chart/charts/kagent-1.0.1.tgz!kagent/templates/controller-serviceaccount.yaml:9` | — |
| `kagent.controller.serviceAccount.annotations.argocd.argoproj.io/sync-wave` | 74★ | — | — | Via `projects/factory/chart/charts/kagent-1.0.1.tgz!kagent/templates/controller-serviceaccount.yaml:9` | — |
| `kagent.controller.serviceAccount.annotations.argocd.argoproj.io/sync-options` | 75 | — | — | Via `projects/factory/chart/charts/kagent-1.0.1.tgz!kagent/templates/controller-serviceaccount.yaml:9` | — |
| `kagent.controller.serviceAccount.annotations.helm.sh/resource-policy` | 76 | — | — | Via `projects/factory/chart/charts/kagent-1.0.1.tgz!kagent/templates/controller-serviceaccount.yaml:9` | — |
| `kagent.controller.image` | 77 | 176★ | — | Dependency `projects/factory/chart/Chart.yaml:12` | — |
| `kagent.controller.image.tag` | 78 | 179 | — | `projects/factory/chart/charts/kagent-1.0.1.tgz!kagent/templates/_helpers.tpl:384` | — |
| `kagent.ui` | 80 | 182★ | — | `projects/factory/chart/charts/kagent-1.0.1.tgz!kagent/templates/_helpers.tpl:367` | — |
| `kagent.ui.image` | 81 | — | — | Via `projects/factory/chart/charts/kagent-1.0.1.tgz!kagent/templates/_helpers.tpl:367` | — |
| `kagent.ui.image.tag` | 82 | — | — | `projects/factory/chart/charts/kagent-1.0.1.tgz!kagent/templates/_helpers.tpl:433` | — |
| `kagent.ui.route` | 85★ | — | — | Via `projects/factory/chart/charts/kagent-1.0.1.tgz!kagent/templates/_helpers.tpl:367` | — |
| `kagent.ui.route.enabled` | 86 | — | — | `projects/factory/chart/charts/kagent-1.0.1.tgz!kagent/templates/openshift-route.yaml:3` | — |
| `kagent.database` | 90★ | — | — | Dependency `projects/factory/chart/Chart.yaml:12` | — |
| `kagent.database.postgres` | 91 | — | — | Dependency `projects/factory/chart/Chart.yaml:12` | — |
| `kagent.database.postgres.ownerConnectionStringSecretRef` | 92 | — | — | `projects/factory/chart/charts/kagent-1.0.1.tgz!kagent/templates/controller-deployment.yaml:5` | — |
| `kagent.database.postgres.ownerConnectionStringSecretRef.name` | 93 | — | — | Via `projects/factory/chart/charts/kagent-1.0.1.tgz!kagent/templates/controller-deployment.yaml:5` | — |
| `kagent.database.postgres.ownerConnectionStringSecretRef.key` | 94 | — | — | Via `projects/factory/chart/charts/kagent-1.0.1.tgz!kagent/templates/controller-deployment.yaml:5` | — |
| `kagent.database.postgres.readWriteConnectionStringSecretRef` | 95 | — | — | `projects/factory/chart/charts/kagent-1.0.1.tgz!kagent/templates/controller-deployment.yaml:1` | — |
| `kagent.database.postgres.readWriteConnectionStringSecretRef.name` | 96 | — | — | Via `projects/factory/chart/charts/kagent-1.0.1.tgz!kagent/templates/controller-deployment.yaml:1` | — |
| `kagent.database.postgres.readWriteConnectionStringSecretRef.key` | 97 | — | — | Via `projects/factory/chart/charts/kagent-1.0.1.tgz!kagent/templates/controller-deployment.yaml:1` | — |
| `kagent.extraObjects` | — | 93★ | — | `projects/factory/chart/templates/semgrep-sync.yaml:22` | — |
| `kagent.extraObjects.[0].apiVersion` | — | 94 | — | Via `projects/factory/chart/templates/semgrep-sync.yaml:22` | — |
| `kagent.extraObjects.[0].kind` | — | 95 | — | Via `projects/factory/chart/templates/semgrep-sync.yaml:22` | — |
| `kagent.extraObjects.[0].metadata` | — | 96 | — | Via `projects/factory/chart/templates/semgrep-sync.yaml:22` | — |
| `kagent.extraObjects.[0].metadata.name` | — | 97 | — | Via `projects/factory/chart/templates/semgrep-sync.yaml:22` | — |
| `kagent.extraObjects.[0].metadata.namespace` | — | 98 | — | Via `projects/factory/chart/templates/semgrep-sync.yaml:22` | — |
| `kagent.extraObjects.[0].spec` | — | 99 | — | Via `projects/factory/chart/templates/semgrep-sync.yaml:22` | — |
| `kagent.extraObjects.[0].spec.accessModes` | — | 100 | — | Via `projects/factory/chart/templates/semgrep-sync.yaml:22` | — |
| `kagent.extraObjects.[0].spec.resources` | — | 101 | — | Via `projects/factory/chart/templates/semgrep-sync.yaml:22` | — |
| `kagent.extraObjects.[0].spec.resources.requests` | — | 102 | — | Via `projects/factory/chart/templates/semgrep-sync.yaml:22` | — |
| `kagent.extraObjects.[0].spec.resources.requests.storage` | — | 103 | — | Via `projects/factory/chart/templates/semgrep-sync.yaml:22` | — |
| `kagent.controller.metrics` | — | 112 | — | Dependency `projects/factory/chart/Chart.yaml:12` | — |
| `kagent.controller.metrics.enabled` | — | 113 | — | `projects/factory/chart/charts/kagent-1.0.1.tgz!kagent/templates/_helpers.tpl:265` | — |
| `kagent.controller.image.registry` | — | 177 | — | `projects/factory/chart/charts/kagent-1.0.1.tgz!kagent/templates/_helpers.tpl:384` | — |
| `kagent.controller.image.repository` | — | 178 | — | `projects/factory/chart/charts/kagent-1.0.1.tgz!kagent/templates/_helpers.tpl:384` | — |
| `kagent.ui.resources` | — | 183 | — | `projects/factory/chart/charts/kagent-1.0.1.tgz!kagent/templates/ui-deployment.yaml:88` | — |
| `kagent.ui.resources.requests` | — | 184 | — | Via `projects/factory/chart/charts/kagent-1.0.1.tgz!kagent/templates/ui-deployment.yaml:88` | — |
| `kagent.ui.resources.requests.memory` | — | 185 | — | Via `projects/factory/chart/charts/kagent-1.0.1.tgz!kagent/templates/ui-deployment.yaml:88` | — |
| `kagent.config.harnessImages` | — | 193★ | — | `projects/factory/chart/charts/kagent-1.0.1.tgz!kagent/templates/_helpers.tpl:7` | — |
| `kagent.config.harnessImages.release` | — | 194 | — | Via `projects/factory/chart/charts/kagent-1.0.1.tgz!kagent/templates/_helpers.tpl:7` | — |
| `kagent.config.harnessImages.codex` | — | 195 | — | Via `projects/factory/chart/charts/kagent-1.0.1.tgz!kagent/templates/_helpers.tpl:7` | — |
| `kagent.config.harnessImages.claude` | — | 196 | — | Via `projects/factory/chart/charts/kagent-1.0.1.tgz!kagent/templates/_helpers.tpl:7` | — |
| `kagent.config.runtimeDefaults` | — | 197 | — | `projects/factory/chart/templates/intsec-audit.yaml:23` | — |
| `kagent.config.runtimeDefaults.cpu` | — | 198 | — | `projects/factory/chart/templates/intsec-audit.yaml:52` | `projects/factory/chart/chart_test.py:668` |
| `kagent.config.runtimeDefaults.memory` | — | 199 | — | `projects/factory/chart/templates/intsec-audit.yaml:52` | `projects/factory/chart/chart_test.py:1144` |
| `kagent.config.runtimeDefaults.traceRelay` | — | 205★ | — | Via `projects/factory/chart/templates/intsec-audit.yaml:23` | — |
| `kagent.config.runtimeDefaults.traceRelay.enabled` | — | 206 | — | Via `projects/factory/chart/templates/intsec-audit.yaml:23` | — |
| `kagent.config.runtimeDefaults.traceRelay.exporter` | — | 207 | — | Via `projects/factory/chart/templates/intsec-audit.yaml:23` | — |
| `kagent.config.runtimeDefaults.traceRelay.exporter.endpoint` | — | 208 | — | Via `projects/factory/chart/templates/intsec-audit.yaml:23` | — |
| `kagent.config.runtimeDefaults.traceRelay.exporter.protocol` | — | 209 | — | Via `projects/factory/chart/templates/intsec-audit.yaml:23` | — |
| `kagent.config.runtimeDefaults.traceRelay.serviceName` | — | 210 | — | Via `projects/factory/chart/templates/intsec-audit.yaml:23` | — |
| `kagent.config.server.auth.serviceAccount` | — | 216 | — | `projects/factory/chart/charts/kagent-1.0.1.tgz!kagent/templates/rbac/invocation-auth.yaml:1` | `projects/factory/chart/connector_test.py:572` |
| `kagent.config.server.auth.serviceAccount.authority` | — | 217 | — | `projects/factory/chart/templates/_runbook.tpl:14` | `projects/factory/chart/broker_admission_test.py:131` |

### `kagent-crds`

| Key | C | D | Schema description | Reader | Test assignment |
| --- | --- | --- | --- | --- | --- |
| `kagent-crds` | 100★ | — | — | Dependency `projects/factory/chart/Chart.yaml:20` | — |
| `kagent-crds.enabled` | 101 | — | — | Dependency `projects/factory/chart/Chart.yaml:20` | — |

### `crdHook`

| Key | C | D | Schema description | Reader | Test assignment |
| --- | --- | --- | --- | --- | --- |
| `crdHook` | 105★ | — | — | — | — |
| `crdHook.image` | 106 | — | — | `projects/factory/chart/templates/crd-hook.yaml:139` | — |
| `crdHook.resources` | 107 | — | — | `projects/factory/chart/templates/crd-hook.yaml:150` | — |
| `crdHook.resources.requests` | 108 | — | — | Via `projects/factory/chart/templates/crd-hook.yaml:150` | — |
| `crdHook.resources.requests.cpu` | 109 | — | — | Via `projects/factory/chart/templates/crd-hook.yaml:150` | — |
| `crdHook.resources.requests.memory` | 110 | — | — | Via `projects/factory/chart/templates/crd-hook.yaml:150` | — |
| `crdHook.resources.limits` | 111 | — | — | Via `projects/factory/chart/templates/crd-hook.yaml:150` | — |
| `crdHook.resources.limits.memory` | 112 | — | — | Via `projects/factory/chart/templates/crd-hook.yaml:150` | — |

### `postgres`

| Key | C | D | Schema description | Reader | Test assignment |
| --- | --- | --- | --- | --- | --- |
| `postgres` | 118★ | 11★ | — | — | — |
| `postgres.mode` | 122★ | 12 = | 155 | `projects/factory/chart/templates/validate.yaml:9` | `projects/factory/chart/chart_test.py:672` |
| `postgres.existing` | 123 | 13 | — | — | — |
| `postgres.existing.endpoints` | 126★ | 14 | — | `projects/factory/chart/templates/network-policy.yaml:123` | — |
| `postgres.existing.port` | 127 | 18 = | — | `projects/factory/chart/templates/network-policy.yaml:128` | — |
| `postgres.existing.endpoints.[0].matchLabels` | — | 15 | — | Via `projects/factory/chart/templates/network-policy.yaml:123` | — |
| `postgres.existing.endpoints.[0].matchLabels.k8s:io.kubernetes.pod.namespace` | — | 16 | — | Via `projects/factory/chart/templates/network-policy.yaml:123` | — |
| `postgres.existing.endpoints.[0].matchLabels.cnpg.io/cluster` | — | 17 | — | Via `projects/factory/chart/templates/network-policy.yaml:123` | — |

### `substrate`

| Key | C | D | Schema description | Reader | Test assignment |
| --- | --- | --- | --- | --- | --- |
| `substrate` | 130★ | — | — | — | — |
| `substrate.namespace` | 131 | — | — | `projects/factory/chart/templates/_binding.tpl:165` | — |
| `substrate.credentialProvider` | 132 | — | — | — | — |
| `substrate.credentialProvider.secretReaderBinding` | 140★ | — | — | `projects/factory/chart/templates/_binding.tpl:124` | `projects/factory/chart/chart_test.py:1539` |
| `substrate.credentialProvider.serviceAccount` | 141 | — | — | `projects/factory/chart/templates/_binding.tpl:164` | — |
| `substrate.credentialProvider.clusterRole` | 142 | — | — | `projects/factory/chart/templates/_binding.tpl:161` | — |

### `networkPolicy`

| Key | C | D | Schema description | Reader | Test assignment |
| --- | --- | --- | --- | --- | --- |
| `networkPolicy` | 144 | 23★ | — | `projects/factory/chart/templates/broker-network-policy.yaml:12` | — |
| `networkPolicy.cilium` | 147★ | — | — | `projects/factory/chart/templates/_binding.tpl:528` | `projects/factory/chart/connector_test.py:1059` |
| `networkPolicy.edge` | 149★ | — | — | Via `projects/factory/chart/templates/broker-network-policy.yaml:12` | — |
| `networkPolicy.edge.namespace` | 150 | — | — | `projects/factory/chart/templates/itsaplan-network-policy.yaml:14` | — |
| `networkPolicy.edge.matchLabels` | 151 | — | — | `projects/factory/chart/templates/itsaplan-network-policy.yaml:15` | — |
| `networkPolicy.edge.matchLabels.gateway.envoyproxy.io/owning-gateway-name` | 152 | — | — | Via `projects/factory/chart/templates/itsaplan-network-policy.yaml:15` | — |
| `networkPolicy.edge.matchLabels.gateway.envoyproxy.io/owning-gateway-namespace` | 153 | — | — | Via `projects/factory/chart/templates/itsaplan-network-policy.yaml:15` | — |
| `networkPolicy.connector` | 155★ | — | — | `projects/factory/chart/templates/connector.yaml:35` | — |
| `networkPolicy.connector.namespace` | 156 | — | — | `projects/factory/chart/templates/broker-network-policy.yaml:38` | `projects/factory/chart/connector_test.py:970` |
| `networkPolicy.connector.matchLabels` | 157 | — | — | `projects/factory/chart/templates/broker-network-policy.yaml:39` | — |
| `networkPolicy.connector.matchLabels.app.kubernetes.io/name` | 158 | — | — | Via `projects/factory/chart/templates/broker-network-policy.yaml:39` | — |
| `networkPolicy.t3AteBridge` | 161★ | 24 | — | `projects/factory/chart/templates/network-policy.yaml:73` | — |
| `networkPolicy.t3AteBridge.enabled` | 162 | 25 | — | Via `projects/factory/chart/templates/network-policy.yaml:73` | `projects/factory/chart/chart_test.py:4890` |
| `networkPolicy.t3AteBridge.namespace` | 163 | — | — | `projects/factory/chart/templates/network-policy.yaml:76` | — |
| `networkPolicy.t3AteBridge.matchLabels` | 164 | — | — | `projects/factory/chart/templates/network-policy.yaml:77` | — |
| `networkPolicy.t3AteBridge.matchLabels.app.kubernetes.io/name` | 165 | — | — | Via `projects/factory/chart/templates/network-policy.yaml:77` | — |
| `networkPolicy.otlp` | 168★ | 26 | — | Via `projects/factory/chart/templates/broker-network-policy.yaml:12` | — |
| `networkPolicy.otlp.endpoints` | 169 | 27 | — | `projects/factory/chart/templates/factory-run.yaml:348` | — |
| `networkPolicy.otlp.port` | 170 | 31 = | — | `projects/factory/chart/templates/factory-run.yaml:353` | — |
| `networkPolicy.otlp.endpoints.[0].matchLabels` | — | 28 | — | Via `projects/factory/chart/templates/factory-run.yaml:348` | — |
| `networkPolicy.otlp.endpoints.[0].matchLabels.k8s:io.kubernetes.pod.namespace` | — | 29 | — | Via `projects/factory/chart/templates/factory-run.yaml:348` | — |
| `networkPolicy.otlp.endpoints.[0].matchLabels.app.kubernetes.io/name` | — | 30 | — | Via `projects/factory/chart/templates/factory-run.yaml:348` | — |

### `clusterDomain`

| Key | C | D | Schema description | Reader | Test assignment |
| --- | --- | --- | --- | --- | --- |
| `clusterDomain` | 173★ | — | — | `projects/factory/chart/templates/_binding.tpl:35` | — |

### `codexAdminRouteEnabled`

| Key | C | D | Schema description | Reader | Test assignment |
| --- | --- | --- | --- | --- | --- |
| `codexAdminRouteEnabled` | 181★ | — | — | `projects/factory/chart/templates/codex-admin-route.yaml:1` | — |

### `edge`

| Key | C | D | Schema description | Reader | Test assignment |
| --- | --- | --- | --- | --- | --- |
| `edge` | 183 | 1138★ | — | — | — |
| `edge.codexAdminRouteEnabled` | 184 | 1139 | — | `projects/factory/chart/templates/codex-admin-route.yaml:1` | `projects/factory/chart/chart_test.py:2815` |

### `codexTrial`

| Key | C | D | Schema description | Reader | Test assignment |
| --- | --- | --- | --- | --- | --- |
| `codexTrial` | 186 | — | — | — | — |
| `codexTrial.image` | 187 | — | — | — | — |
| `codexTrial.image.repository` | 188 | — | — | `projects/factory/chart/templates/_binding.tpl:226` | — |
| `codexTrial.image.tag` | 189 | — | — | — | — |
| `codexTrial.image.digest` | 190 | — | — | `projects/factory/chart/templates/_binding.tpl:226` | `projects/factory/chart/chart_test.py:172` |

### `broker`

| Key | C | D | Schema description | Reader | Test assignment |
| --- | --- | --- | --- | --- | --- |
| `broker` | 192 | 38★ | 432 | `projects/factory/chart/templates/broker-admission.yaml:12` | — |
| `broker.otlpEndpoint` | 193 | 40★ | — | `projects/factory/chart/templates/broker.yaml:404` | — |
| `broker.accounting` | 196★ | — | — | Via `projects/factory/chart/templates/broker-admission.yaml:12` | — |
| `broker.accounting.secretName` | 197 | — | 453 | `projects/factory/chart/templates/broker.yaml:414` | `projects/factory/chart/connector_test.py:323` |
| `broker.enabled` | 200★ | 41 | — | `projects/factory/chart/templates/_connector.tpl:33` | `projects/factory/chart/broker_admission_test.py:127` |
| `broker.namespace` | 203★ | — | — | `projects/factory/chart/templates/_connector.tpl:23` | `projects/factory/chart/reviewer_test.py:1611` |
| `broker.image` | 206★ | — | — | `projects/factory/chart/templates/_helpers.tpl:46` | — |
| `broker.image.repository` | 207 | — | — | `projects/factory/chart/templates/_helpers.tpl:47` | — |
| `broker.image.tag` | 208 | — | — | `projects/factory/chart/templates/_helpers.tpl:47` | — |
| `broker.image.digest` | 209 | — | — | `projects/factory/chart/templates/_helpers.tpl:47` | `projects/factory/chart/chart_test.py:696` |
| `broker.image.pullPolicy` | 210 | — | — | `projects/factory/chart/templates/broker.yaml:400` | — |
| `broker.relayPort` | 213★ | — | — | `projects/factory/chart/templates/broker-network-policy.yaml:34` | — |
| `broker.adminPort` | 215★ | — | — | `projects/factory/chart/templates/_reviewer.tpl:85` | `projects/factory/chart/reviewer_test.py:1612` |
| `broker.grant` | 218★ | — | — | `projects/factory/chart/templates/_helpers.tpl:121` | — |
| `broker.adminSubjects` | 223★ | — | — | `projects/factory/chart/templates/broker.yaml:63` | `projects/factory/chart/chart_test.py:1504` |
| `broker.connectorSubjects` | 224 | — | — | `projects/factory/chart/templates/broker.yaml:58` | `projects/factory/chart/connector_test.py:522` |
| `broker.operatorServiceAccount` | 230★ | 44★ | — | `projects/factory/chart/templates/broker-admission.yaml:56` | `projects/factory/chart/broker_admission_test.py:36` |
| `broker.githubApp` | 235★ | 45 | — | Via `projects/factory/chart/templates/broker-admission.yaml:12` | — |
| `broker.githubApp.appId` | 236 | — | — | `projects/factory/chart/templates/broker.yaml:109` | `projects/factory/chart/reviewer_test.py:1914` |
| `broker.githubApp.enabled` | 237 | 46 | — | `projects/factory/chart/templates/_connector.tpl:33` | `projects/factory/chart/chart_test.py:696` |
| `broker.githubApp.itemPath` | 238 | 47 | — | `projects/factory/chart/templates/broker.yaml:209` | `projects/factory/chart/chart_test.py:4637` |
| `broker.claude` | 241★ | 68★ | 530 | Via `projects/factory/chart/templates/broker-admission.yaml:12` | — |
| `broker.claude.enabled` | 242 | 69 | — | `projects/factory/chart/templates/_invariant-agent.tpl:27` | `projects/factory/chart/chart_test.py:131` |
| `broker.claude.provisionApiKey` | 244★ | — | — | `projects/factory/chart/templates/broker.yaml:226` | `projects/factory/chart/chart_test.py:4812` |
| `broker.claude.apiKeyItemPath` | 245 | — | — | `projects/factory/chart/templates/broker.yaml:239` | `projects/factory/chart/chart_test.py:4811` |
| `broker.claude.apiKeyMode` | 246 | — | — | `projects/factory/chart/templates/broker.yaml:10` | `projects/factory/chart/chart_test.py:4813` |
| `broker.claude.itemPath` | 247 | — | — | `projects/factory/chart/templates/broker.yaml:224` | — |
| `broker.claude.modelAllowlist` | 250★ | 70 | — | `projects/factory/chart/templates/_invariant-agent.tpl:42` | `projects/factory/chart/arbiter_test.py:82` |
| `broker.claude.shedOnWarningAtespaces` | 253★ | — | 560 | `projects/factory/chart/templates/_reviewer.tpl:41` | `projects/factory/chart/chart_test.py:945` |
| `broker.config` | 257★ | 50★ | 572 | `projects/factory/chart/templates/broker.yaml:95` | — |
| `broker.resources` | 258 | 57★ | — | `projects/factory/chart/templates/broker.yaml:433` | — |
| `broker.resources.requests` | 259 | 58 | — | Via `projects/factory/chart/templates/broker.yaml:433` | — |
| `broker.resources.requests.cpu` | 260 | 59 = | — | Via `projects/factory/chart/templates/broker.yaml:433` | — |
| `broker.resources.requests.memory` | 261 | 60 | — | Via `projects/factory/chart/templates/broker.yaml:433` | — |
| `broker.resources.limits` | 262 | 61 | — | Via `projects/factory/chart/templates/broker.yaml:433` | — |
| `broker.resources.limits.memory` | 263 | 62 | — | Via `projects/factory/chart/templates/broker.yaml:433` | — |
| `broker.config.codex` | — | 51 | — | `projects/factory/chart/templates/_binding.tpl:348` | — |
| `broker.config.codex.reasoningEffort` | — | 52 | — | Via `projects/factory/chart/templates/_binding.tpl:348` | — |
| `broker.claude.modelAllowlist.actor/storyboard-agent/session-*` | — | 71 | — | Via `projects/factory/chart/templates/_invariant-agent.tpl:42` | — |
| `broker.claude.modelAllowlist.actor/discord-explorer/session-*` | — | 73 | — | Via `projects/factory/chart/templates/_invariant-agent.tpl:42` | — |
| `broker.claude.modelAllowlist.actor/factory-intsec/session-*` | — | 77★ | — | Via `projects/factory/chart/templates/_invariant-agent.tpl:42` | — |
| `broker.claude.modelAllowlist.actor/factory-fable/session-*` | — | 82★ | — | Via `projects/factory/chart/templates/_invariant-agent.tpl:42` | — |
| `broker.claude.modelAllowlist.actor/factory-arbiter/session-*` | — | 87★ | — | Via `projects/factory/chart/templates/_invariant-agent.tpl:42` | — |

### `imagePullSecret`

| Key | C | D | Schema description | Reader | Test assignment |
| --- | --- | --- | --- | --- | --- |
| `imagePullSecret` | 269★ | — | 1798 | — | — |
| `imagePullSecret.enabled` | 270 | — | — | `projects/factory/chart/templates/_helpers.tpl:140` | — |
| `imagePullSecret.name` | 271 | — | — | `projects/factory/chart/templates/_helpers.tpl:142` | — |
| `imagePullSecret.itemPath` | 272 | — | — | `projects/factory/chart/templates/_binding.tpl:593` | — |

### `agents`

| Key | C | D | Schema description | Reader | Test assignment |
| --- | --- | --- | --- | --- | --- |
| `agents` | 275★ | 225★ | 1412 | `projects/factory/chart/templates/_autoscaling.tpl:274` | — |
| `agents.codex` | 276 | 226 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:274` | — |
| `agents.codex.harness` | 281★ | — | 1427 | Via `projects/factory/chart/templates/_autoscaling.tpl:274` | `projects/factory/chart/planner_test.py:498` |
| `agents.codex.provider` | 282 | — | 1431 | Via `projects/factory/chart/templates/_autoscaling.tpl:274` | `projects/factory/chart/chart_test.py:671` |
| `agents.codex.model` | 283 | 227 | — | `projects/factory/chart/templates/broker.yaml:71` | — |
| `agents.codex.resources` | 286★ | — | 1443 | Via `projects/factory/chart/templates/_autoscaling.tpl:274` | — |
| `agents.codex.resources.cpu` | 287 | — | — | Via `projects/factory/chart/templates/_autoscaling.tpl:274` | `projects/factory/chart/broker_admission_test.py:129` |
| `agents.codex.resources.memory` | 288 | — | — | Via `projects/factory/chart/templates/_autoscaling.tpl:274` | — |
| `agents.codex.worker` | 292★ | 258★ | — | Via `projects/factory/chart/templates/_autoscaling.tpl:274` | — |
| `agents.codex.worker.resources` | 293 | 259 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:274` | — |
| `agents.codex.worker.resources.requests` | 294 | 260 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:274` | — |
| `agents.codex.worker.resources.requests.cpu` | 295 | 261 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:274` | — |
| `agents.codex.worker.resources.requests.memory` | 296 | 262 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:274` | — |
| `agents.codex.worker.resources.limits` | 297 | — | — | Via `projects/factory/chart/templates/_autoscaling.tpl:274` | — |
| `agents.codex.worker.resources.limits.cpu` | 298 | — | — | Via `projects/factory/chart/templates/_autoscaling.tpl:274` | — |
| `agents.codex.worker.resources.limits.memory` | 299 | — | — | Via `projects/factory/chart/templates/_autoscaling.tpl:274` | — |
| `agents.codex.concurrency` | 301★ | 250★ | — | `projects/factory/chart/templates/connector.yaml:62` | `projects/factory/chart/connector_test.py:630` |
| `agents.codex.autoscaling` | 313★ | 264★ | 1462 | Via `projects/factory/chart/templates/_autoscaling.tpl:274` | — |
| `agents.codex.autoscaling.enabled` | 314 | 265 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:274` | `projects/factory/chart/autoscaling_test.py:117` |
| `agents.codex.autoscaling.minReplicas` | 317★ | 266 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:274` | `projects/factory/chart/autoscaling_test.py:165` |
| `agents.codex.autoscaling.spare` | 319★ | 267 = | — | Via `projects/factory/chart/templates/_autoscaling.tpl:274` | `projects/factory/chart/autoscaling_test.py:166` |
| `agents.codex.autoscaling.scaleDown` | 322★ | — | — | Via `projects/factory/chart/templates/_autoscaling.tpl:274` | — |
| `agents.codex.autoscaling.scaleDown.stabilizationSeconds` | 324★ | — | — | Via `projects/factory/chart/templates/_autoscaling.tpl:274` | `projects/factory/chart/autoscaling_test.py:167` |
| `agents.codex.autoscaling.scaleDown.periodSeconds` | 326★ | — | — | Via `projects/factory/chart/templates/_autoscaling.tpl:274` | `projects/factory/chart/autoscaling_test.py:282` |
| `agents.codex.egress` | 334★ | 232★ | — | Via `projects/factory/chart/templates/_autoscaling.tpl:274` | `projects/factory/chart/chart_test.py:136` |
| `agents.codex.systemPrompt` | 336★ | — | — | Via `projects/factory/chart/templates/_autoscaling.tpl:274` | — |
| `agents.reviewer` | 363 | 287★ | — | `projects/factory/chart/templates/_reviewer.tpl:40` | — |
| `agents.reviewer.harness` | 364 | — | 1427 | `projects/factory/chart/templates/reviewer-validate.yaml:34` | `projects/factory/chart/connector_test.py:94` |
| `agents.reviewer.provider` | 365 | — | 1431 | Via `projects/factory/chart/templates/_reviewer.tpl:40` | — |
| `agents.reviewer.model` | 366 | 288 | — | `projects/factory/chart/templates/broker.yaml:71` | `projects/factory/chart/connector_test.py:96` |
| `agents.reviewer.resources` | 368★ | — | 1443 | Via `projects/factory/chart/templates/_reviewer.tpl:40` | — |
| `agents.reviewer.resources.cpu` | 369 | — | — | `projects/factory/chart/templates/reviewer-validate.yaml:50` | `projects/factory/chart/broker_admission_test.py:130` |
| `agents.reviewer.resources.memory` | 370 | — | — | `projects/factory/chart/templates/reviewer-validate.yaml:50` | `projects/factory/chart/reviewer_test.py:1781` |
| `agents.reviewer.worker` | 371 | 300★ | — | Via `projects/factory/chart/templates/_reviewer.tpl:40` | — |
| `agents.reviewer.worker.agentNodes` | 375★ | — | 1518 | Via `projects/factory/chart/templates/_reviewer.tpl:40` | `projects/factory/chart/chart_test.py:4558` |
| `agents.reviewer.worker.resources` | 376 | 301 | — | Via `projects/factory/chart/templates/_reviewer.tpl:40` | — |
| `agents.reviewer.worker.resources.requests` | 377 | 302 | — | Via `projects/factory/chart/templates/_reviewer.tpl:40` | — |
| `agents.reviewer.worker.resources.requests.cpu` | 378 | 303 | — | Via `projects/factory/chart/templates/_reviewer.tpl:40` | — |
| `agents.reviewer.worker.resources.requests.memory` | 379 | 304 | — | Via `projects/factory/chart/templates/_reviewer.tpl:40` | — |
| `agents.reviewer.worker.resources.limits` | 380 | — | — | Via `projects/factory/chart/templates/_reviewer.tpl:40` | — |
| `agents.reviewer.worker.resources.limits.cpu` | 381 | — | — | Via `projects/factory/chart/templates/_reviewer.tpl:40` | — |
| `agents.reviewer.worker.resources.limits.memory` | 382 | — | — | Via `projects/factory/chart/templates/_reviewer.tpl:40` | — |
| `agents.reviewer.concurrency` | 383 | 294★ | — | Via `projects/factory/chart/templates/_reviewer.tpl:40` | — |
| `agents.reviewer.autoscaling` | 395★ | 312★ | 1462 | Via `projects/factory/chart/templates/_reviewer.tpl:40` | — |
| `agents.reviewer.autoscaling.enabled` | 396 | 313 | — | Via `projects/factory/chart/templates/_reviewer.tpl:40` | `projects/factory/chart/autoscaling_test.py:196` |
| `agents.reviewer.autoscaling.minReplicas` | 403★ | 314 | — | Via `projects/factory/chart/templates/_reviewer.tpl:40` | `projects/factory/chart/autoscaling_test.py:197` |
| `agents.reviewer.autoscaling.spare` | 405★ | 315 = | — | Via `projects/factory/chart/templates/_reviewer.tpl:40` | `projects/factory/chart/autoscaling_test.py:198` |
| `agents.reviewer.autoscaling.scaleDown` | 408★ | — | — | Via `projects/factory/chart/templates/_reviewer.tpl:40` | — |
| `agents.reviewer.autoscaling.scaleDown.stabilizationSeconds` | 410★ | — | — | Via `projects/factory/chart/templates/_reviewer.tpl:40` | — |
| `agents.reviewer.autoscaling.scaleDown.periodSeconds` | 412★ | — | — | Via `projects/factory/chart/templates/_reviewer.tpl:40` | — |
| `agents.reviewer.egress` | 413 | 290★ | — | Via `projects/factory/chart/templates/_reviewer.tpl:40` | `projects/factory/chart/planner_test.py:115` |
| `agents.reviewer.systemPrompt` | 414 | — | — | Via `projects/factory/chart/templates/_reviewer.tpl:40` | — |
| `agents.planner` | 425★ | 275★ | — | `projects/factory/chart/templates/planner-validate.yaml:28` | — |
| `agents.planner.harness` | 426 | 276 = | 1427 | `projects/factory/chart/templates/planner-validate.yaml:40` | `projects/factory/chart/planner_test.py:74` |
| `agents.planner.provider` | 427 | — | 1431 | Via `projects/factory/chart/templates/planner-validate.yaml:28` | — |
| `agents.planner.model` | 428 | 277 | — | Via `projects/factory/chart/templates/planner-validate.yaml:28` | `projects/factory/chart/planner_test.py:76` |
| `agents.planner.resources` | 430★ | — | 1443 | Via `projects/factory/chart/templates/planner-validate.yaml:28` | — |
| `agents.planner.resources.cpu` | 431 | — | — | `projects/factory/chart/templates/planner-validate.yaml:33` | `projects/factory/chart/planner_test.py:484` |
| `agents.planner.resources.memory` | 432 | — | — | `projects/factory/chart/templates/planner-validate.yaml:33` | — |
| `agents.planner.worker` | 433 | — | — | Via `projects/factory/chart/templates/planner-validate.yaml:28` | — |
| `agents.planner.worker.resources` | 434 | — | — | Via `projects/factory/chart/templates/planner-validate.yaml:28` | — |
| `agents.planner.worker.resources.requests` | 435 | — | — | Via `projects/factory/chart/templates/planner-validate.yaml:28` | — |
| `agents.planner.worker.resources.requests.cpu` | 437★ | — | — | Via `projects/factory/chart/templates/planner-validate.yaml:28` | — |
| `agents.planner.worker.resources.requests.memory` | 438 | — | — | Via `projects/factory/chart/templates/planner-validate.yaml:28` | — |
| `agents.planner.worker.resources.limits` | 439 | — | — | Via `projects/factory/chart/templates/planner-validate.yaml:28` | — |
| `agents.planner.worker.resources.limits.cpu` | 440 | — | — | Via `projects/factory/chart/templates/planner-validate.yaml:28` | — |
| `agents.planner.worker.resources.limits.memory` | 441 | — | — | Via `projects/factory/chart/templates/planner-validate.yaml:28` | — |
| `agents.planner.concurrency` | 442 | — | — | Via `projects/factory/chart/templates/planner-validate.yaml:28` | — |
| `agents.planner.egress` | 443 | 279★ | — | `projects/factory/chart/templates/planner-validate.yaml:50` | `projects/factory/chart/planner_test.py:113` |
| `agents.planner.systemPrompt` | 444 | — | — | `projects/factory/chart/templates/tool-guidance.yaml:51` | — |
| `agents.codex.autoscaling.maxReplicas` | — | 268 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:274` | `projects/factory/chart/autoscaling_test.py:293` |
| `agents.reviewer.autoscaling.maxReplicas` | — | 316 | — | Via `projects/factory/chart/templates/_reviewer.tpl:40` | `projects/factory/chart/autoscaling_test.py:199` |

### `repositories`

| Key | C | D | Schema description | Reader | Test assignment |
| --- | --- | --- | --- | --- | --- |
| `repositories` | 498★ | 321★ | 1528 | `projects/factory/chart/templates/_autoscaling.tpl:273` | — |
| `repositories.[0].name` | — | 322 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:273` | — |
| `repositories.[0].owner` | — | 328★ | — | Via `projects/factory/chart/templates/_autoscaling.tpl:273` | — |
| `repositories.[0].repo` | — | 329 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:273` | — |
| `repositories.[0].baseBranch` | — | 330 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:273` | — |
| `repositories.[0].namespace` | — | 331 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:273` | — |
| `repositories.[0].agent` | — | 332 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:273` | — |
| `repositories.[0].toolchain` | — | 337★ | 1574 | Via `projects/factory/chart/templates/_autoscaling.tpl:273` | — |
| `repositories.[0].memory` | — | 341★ | 1621 | Via `projects/factory/chart/templates/_autoscaling.tpl:273` | — |
| `repositories.[0].memory.url` | — | 342 | 1627 | Via `projects/factory/chart/templates/_autoscaling.tpl:273` | — |
| `repositories.[0].memory.secret` | — | 343 | 1632 | Via `projects/factory/chart/templates/_autoscaling.tpl:273` | — |
| `repositories.[0].memory.tools` | — | 344 | 1637 | Via `projects/factory/chart/templates/_autoscaling.tpl:273` | — |
| `repositories.[0].guardedPush` | — | 349★ | 1560 | Via `projects/factory/chart/templates/_autoscaling.tpl:273` | — |
| `repositories.[0].harnessImage` | — | 355★ | 1564 | Via `projects/factory/chart/templates/_autoscaling.tpl:273` | — |
| `repositories.[0].ciLog` | — | 358★ | 1578 | Via `projects/factory/chart/templates/_autoscaling.tpl:273` | — |

### `pushGuard`

| Key | C | D | Schema description | Reader | Test assignment |
| --- | --- | --- | --- | --- | --- |
| `pushGuard` | 501★ | 368★ | — | `projects/factory/chart/templates/push-guard.yaml:2` | — |
| `pushGuard.enabled` | 502 | 369 | — | `projects/factory/chart/templates/_binding.tpl:32` | `projects/factory/chart/itsaplan_test.py:203` |
| `pushGuard.image` | 503 | 370 | — | Via `projects/factory/chart/templates/push-guard.yaml:2` | — |
| `pushGuard.image.repository` | 504 | — | — | `projects/factory/chart/templates/push-guard.yaml:16` | — |
| `pushGuard.image.digest` | 505 | 373★ | — | `projects/factory/chart/templates/push-guard.yaml:16` | `projects/factory/chart/reviewer_test.py:1104` |
| `pushGuard.indexSHA256` | 506 | 374 | — | `projects/factory/chart/templates/push-guard.yaml:17` | `projects/factory/chart/reviewer_test.py:1105` |
| `pushGuard.storageClass` | 507 | — | — | `projects/factory/chart/templates/push-guard.yaml:51` | — |
| `pushGuard.storageSize` | 508 | — | — | `projects/factory/chart/templates/push-guard.yaml:54` | — |

### `workers`

| Key | C | D | Schema description | Reader | Test assignment |
| --- | --- | --- | --- | --- | --- |
| `workers` | 512★ | — | — | — | — |
| `workers.drainBeforeScaleDown` | 513 | — | — | `projects/factory/chart/templates/_autoscaling.tpl:62` | `projects/factory/chart/autoscaling_test.py:541` |
| `workers.image` | 514 | — | — | `projects/factory/chart/templates/_binding.tpl:192` | `projects/factory/chart/chart_test.py:1362` |
| `workers.sandboxConfig` | 515 | — | — | `projects/factory/chart/templates/_binding.tpl:196` | — |
| `workers.snapshotLocationPrefix` | 517★ | — | — | `projects/factory/chart/templates/_binding.tpl:274` | — |
| `workers.agentNodeLabel` | 523★ | — | — | `projects/factory/chart/templates/_helpers.tpl:86` | `projects/factory/chart/chart_test.py:4592` |
| `workers.agentNodeLabel.key` | 524 | — | — | Via `projects/factory/chart/templates/_helpers.tpl:86` | `projects/factory/chart/chart_test.py:4573` |
| `workers.agentNodeLabel.value` | 525 | — | — | Via `projects/factory/chart/templates/_helpers.tpl:86` | `projects/factory/chart/chart_test.py:4574` |

### `discordRender`

| Key | C | D | Schema description | Reader | Test assignment |
| --- | --- | --- | --- | --- | --- |
| `discordRender` | 527 | — | — | — | — |
| `discordRender.image` | 528 | — | — | `projects/factory/chart/templates/discord-render.yaml:3` | — |
| `discordRender.image.repository` | 529 | — | — | `projects/factory/chart/templates/discord-render.yaml:65` | — |
| `discordRender.image.tag` | 530 | — | — | `projects/factory/chart/templates/discord-render.yaml:65` | — |
| `discordRender.image.digest` | 531 | — | — | `projects/factory/chart/templates/discord-render.yaml:65` | — |

### `discord`

| Key | C | D | Schema description | Reader | Test assignment |
| --- | --- | --- | --- | --- | --- |
| `discord` | 538★ | 946★ | — | `projects/factory/chart/templates/_discord.tpl:10` | — |
| `discord.agent` | 539 | 947 | — | `projects/factory/chart/templates/discord.yaml:10` | — |
| `discord.agent.enabled` | 543★ | 948 | — | `projects/factory/chart/templates/discord.yaml:9` | `projects/factory/chart/chart_test.py:84` |
| `discord.agent.namespace` | 544 | — | — | `projects/factory/chart/templates/_factory_run.tpl:557` | `projects/factory/chart/chart_test.py:1911` |
| `discord.agent.name` | 545 | — | — | `projects/factory/chart/templates/discord.yaml:404` | — |
| `discord.agent.llmItemPath` | 548★ | — | — | Via `projects/factory/chart/templates/discord.yaml:10` | — |
| `discord.agent.model` | 552★ | — | — | Via `projects/factory/chart/templates/discord.yaml:10` | — |
| `discord.agent.baseUrl` | 553 | — | — | Via `projects/factory/chart/templates/discord.yaml:10` | — |
| `discord.agent.resources` | 556★ | — | — | Via `projects/factory/chart/templates/discord.yaml:10` | — |
| `discord.agent.resources.cpu` | 557 | — | — | Via `projects/factory/chart/templates/discord.yaml:10` | — |
| `discord.agent.resources.memory` | 558 | — | — | Via `projects/factory/chart/templates/discord.yaml:10` | `projects/factory/chart/chart_test.py:1916` |
| `discord.agent.concurrency` | 561★ | — | — | Via `projects/factory/chart/templates/discord.yaml:10` | — |
| `discord.agent.worker` | 562 | — | — | Via `projects/factory/chart/templates/discord.yaml:10` | — |
| `discord.agent.worker.resources` | 563 | — | — | Via `projects/factory/chart/templates/discord.yaml:10` | — |
| `discord.agent.worker.resources.requests` | 564 | — | — | Via `projects/factory/chart/templates/discord.yaml:10` | — |
| `discord.agent.worker.resources.requests.cpu` | 565 | — | — | Via `projects/factory/chart/templates/discord.yaml:10` | — |
| `discord.agent.worker.resources.requests.memory` | 566 | — | — | Via `projects/factory/chart/templates/discord.yaml:10` | — |
| `discord.agent.worker.resources.limits` | 567 | — | — | Via `projects/factory/chart/templates/discord.yaml:10` | — |
| `discord.agent.worker.resources.limits.cpu` | 568 | — | — | Via `projects/factory/chart/templates/discord.yaml:10` | — |
| `discord.agent.worker.resources.limits.memory` | 569 | — | — | Via `projects/factory/chart/templates/discord.yaml:10` | — |
| `discord.agent.systemPrompt` | 570 | — | — | Via `projects/factory/chart/templates/discord.yaml:10` | — |
| `discord.bridge` | 599 | 949 | — | `projects/factory/chart/templates/discord.yaml:201` | — |
| `discord.bridge.escalationButtons` | 600 | — | — | Via `projects/factory/chart/templates/discord.yaml:201` | `projects/factory/chart/chart_test.py:4615` |
| `discord.bridge.enforceAgentPath` | 602★ | 954★ | — | Via `projects/factory/chart/templates/discord.yaml:201` | `projects/factory/chart/chart_test.py:1721` |
| `discord.bridge.enabled` | 605★ | 950 | — | `projects/factory/chart/templates/_binding.tpl:5` | `projects/factory/chart/chart_test.py:86` |
| `discord.bridge.namespace` | 608★ | — | — | `projects/factory/chart/templates/_binding.tpl:63` | — |
| `discord.bridge.tokenItemPath` | 610★ | — | — | Via `projects/factory/chart/templates/discord.yaml:201` | — |
| `discord.bridge.hindsightURL` | 611 | — | — | Via `projects/factory/chart/templates/discord.yaml:201` | — |
| `discord.bridge.hindsightKeySecret` | 612 | — | — | Via `projects/factory/chart/templates/discord.yaml:201` | — |
| `discord.bridge.drainSeconds` | 615★ | — | — | Via `projects/factory/chart/templates/discord.yaml:201` | — |
| `discord.bridge.catchUpWindow` | 618★ | — | — | Via `projects/factory/chart/templates/discord.yaml:201` | — |
| `discord.bridge.policy` | 623★ | 955 | — | Via `projects/factory/chart/templates/discord.yaml:201` | — |
| `discord.bridge.policy.notificationChannels` | 624 | — | — | Via `projects/factory/chart/templates/discord.yaml:201` | — |
| `discord.bridge.policy.guilds` | 625 | 963★ | — | `projects/factory/chart/templates/discord-artifacts.yaml:28` | — |
| `discord.bridge.policy.userLimit` | 626 | 969 | — | Via `projects/factory/chart/templates/discord.yaml:201` | — |
| `discord.bridge.policy.userLimit.count` | 626 | 969 = | — | Via `projects/factory/chart/templates/discord.yaml:201` | — |
| `discord.bridge.policy.userLimit.window` | 626 | 969 = | — | Via `projects/factory/chart/templates/discord.yaml:201` | — |
| `discord.bridge.policy.guildLimit` | 627 | 970 | — | Via `projects/factory/chart/templates/discord.yaml:201` | — |
| `discord.bridge.policy.guildLimit.count` | 627 | 970 = | — | Via `projects/factory/chart/templates/discord.yaml:201` | — |
| `discord.bridge.policy.guildLimit.window` | 627 | 970 = | — | Via `projects/factory/chart/templates/discord.yaml:201` | — |
| `discord.bridge.policy.globalLimit` | 628 | 971 | — | Via `projects/factory/chart/templates/discord.yaml:201` | — |
| `discord.bridge.policy.globalLimit.count` | 628 | 971 = | — | Via `projects/factory/chart/templates/discord.yaml:201` | — |
| `discord.bridge.policy.globalLimit.window` | 628 | 971 = | — | Via `projects/factory/chart/templates/discord.yaml:201` | — |
| `discord.bridge.policy.queueDepth` | 629 | 972 = | — | Via `projects/factory/chart/templates/discord.yaml:201` | — |
| `discord.bridge.policy.sessionEpoch` | 634★ | 983★ | — | Via `projects/factory/chart/templates/discord.yaml:201` | — |
| `discord.bridge.policy.users` | 638★ | 975★ | — | `projects/factory/chart/templates/validate.yaml:169` | `projects/factory/chart/chart_test.py:116` |
| `discord.bridge.resources` | 639 | — | — | Via `projects/factory/chart/templates/discord.yaml:201` | — |
| `discord.bridge.resources.requests` | 640 | — | — | Via `projects/factory/chart/templates/discord.yaml:201` | — |
| `discord.bridge.resources.requests.cpu` | 641 | — | — | Via `projects/factory/chart/templates/discord.yaml:201` | — |
| `discord.bridge.resources.requests.memory` | 642 | — | — | Via `projects/factory/chart/templates/discord.yaml:201` | — |
| `discord.bridge.resources.limits` | 643 | — | — | Via `projects/factory/chart/templates/discord.yaml:201` | — |
| `discord.bridge.resources.limits.memory` | 644 | — | — | Via `projects/factory/chart/templates/discord.yaml:201` | — |
| `discord.operator` | 652★ | 991★ | — | `projects/factory/chart/templates/discord-operator.yaml:7` | — |
| `discord.operator.enabled` | 653 | 992 | — | `projects/factory/chart/templates/_factory_run.tpl:171` | `projects/factory/chart/chart_test.py:90` |
| `discord.operator.namespace` | 656★ | — | — | `projects/factory/chart/templates/_factory_run.tpl:530` | `projects/factory/chart/chart_test.py:2070` |
| `discord.operator.name` | 657 | — | — | `projects/factory/chart/templates/discord-operator.yaml:10` | — |
| `discord.operator.guild` | 660★ | 993 | — | Via `projects/factory/chart/templates/discord-operator.yaml:7` | — |
| `discord.operator.channels` | 661 | 994 | — | Via `projects/factory/chart/templates/discord-operator.yaml:7` | `projects/factory/chart/chart_test.py:2066` |
| `discord.operator.userIdKey` | 665★ | — | — | Via `projects/factory/chart/templates/discord-operator.yaml:7` | — |
| `discord.operator.baseUrl` | 669★ | — | — | `projects/factory/chart/templates/discord-operator.yaml:84` | — |
| `discord.operator.model` | 671★ | — | — | `projects/factory/chart/templates/discord-operator.yaml:82` | — |
| `discord.operator.resources` | 673★ | — | — | Via `projects/factory/chart/templates/discord-operator.yaml:7` | — |
| `discord.operator.resources.cpu` | 674 | — | — | Via `projects/factory/chart/templates/discord-operator.yaml:7` | — |
| `discord.operator.resources.memory` | 675 | — | — | Via `projects/factory/chart/templates/discord-operator.yaml:7` | — |
| `discord.operator.concurrency` | 676 | — | — | `projects/factory/chart/templates/discord-operator.yaml:53` | — |
| `discord.operator.worker` | 677 | — | — | Via `projects/factory/chart/templates/discord-operator.yaml:7` | — |
| `discord.operator.worker.resources` | 678 | — | — | `projects/factory/chart/templates/discord-operator.yaml:66` | — |
| `discord.operator.worker.resources.requests` | 679 | — | — | Via `projects/factory/chart/templates/discord-operator.yaml:66` | — |
| `discord.operator.worker.resources.requests.cpu` | 680 | — | — | Via `projects/factory/chart/templates/discord-operator.yaml:66` | — |
| `discord.operator.worker.resources.requests.memory` | 681 | — | — | Via `projects/factory/chart/templates/discord-operator.yaml:66` | — |
| `discord.operator.worker.resources.limits` | 682 | — | — | Via `projects/factory/chart/templates/discord-operator.yaml:66` | — |
| `discord.operator.worker.resources.limits.cpu` | 683 | — | — | Via `projects/factory/chart/templates/discord-operator.yaml:66` | — |
| `discord.operator.worker.resources.limits.memory` | 684 | — | — | Via `projects/factory/chart/templates/discord-operator.yaml:66` | — |
| `discord.operator.systemPrompt` | 685 | — | — | `projects/factory/chart/templates/discord-operator.yaml:126` | — |
| `discord.explorer` | 702★ | 999★ | — | `projects/factory/chart/templates/discord-explorer.yaml:10` | — |
| `discord.explorer.enabled` | 703 | 1000 | — | `projects/factory/chart/templates/_factory_run.tpl:166` | `projects/factory/chart/chart_test.py:92` |
| `discord.explorer.namespace` | 704 | — | — | `projects/factory/chart/templates/_factory_run.tpl:526` | `projects/factory/chart/chart_test.py:3566` |
| `discord.explorer.name` | 705 | — | — | `projects/factory/chart/templates/discord-explorer.yaml:13` | — |
| `discord.explorer.harnessImage` | 708★ | 1004★ | — | `projects/factory/chart/templates/discord-explorer.yaml:104` | `projects/factory/chart/chart_test.py:3446` |
| `discord.explorer.model` | 709 | — | — | `projects/factory/chart/templates/discord-explorer.yaml:86` | — |
| `discord.explorer.concurrency` | 711★ | — | — | `projects/factory/chart/templates/discord-explorer.yaml:56` | — |
| `discord.explorer.idleSuspendDelay` | 714★ | — | — | `projects/factory/chart/templates/discord-explorer.yaml:121` | — |
| `discord.explorer.limit` | 716★ | — | — | Via `projects/factory/chart/templates/discord-explorer.yaml:10` | — |
| `discord.explorer.limit.count` | 716★ | — | — | Via `projects/factory/chart/templates/discord-explorer.yaml:10` | — |
| `discord.explorer.limit.window` | 716★ | — | — | Via `projects/factory/chart/templates/discord-explorer.yaml:10` | — |
| `discord.explorer.timeout` | 718★ | — | — | Via `projects/factory/chart/templates/discord-explorer.yaml:10` | — |
| `discord.explorer.maxSessions` | 721★ | — | — | Via `projects/factory/chart/templates/discord-explorer.yaml:10` | — |
| `discord.explorer.ttl` | 722 | — | — | Via `projects/factory/chart/templates/discord-explorer.yaml:10` | — |
| `discord.explorer.maxRepoMB` | 724★ | — | — | Via `projects/factory/chart/templates/discord-explorer.yaml:10` | — |
| `discord.explorer.resources` | 726★ | — | — | Via `projects/factory/chart/templates/discord-explorer.yaml:10` | — |
| `discord.explorer.resources.cpu` | 727 | — | — | Via `projects/factory/chart/templates/discord-explorer.yaml:10` | — |
| `discord.explorer.resources.memory` | 728 | — | — | Via `projects/factory/chart/templates/discord-explorer.yaml:10` | — |
| `discord.explorer.worker` | 729 | — | — | Via `projects/factory/chart/templates/discord-explorer.yaml:10` | — |
| `discord.explorer.worker.resources` | 730 | — | — | `projects/factory/chart/templates/discord-explorer.yaml:69` | — |
| `discord.explorer.worker.resources.requests` | 731 | — | — | Via `projects/factory/chart/templates/discord-explorer.yaml:69` | — |
| `discord.explorer.worker.resources.requests.cpu` | 732 | — | — | Via `projects/factory/chart/templates/discord-explorer.yaml:69` | — |
| `discord.explorer.worker.resources.requests.memory` | 733 | — | — | Via `projects/factory/chart/templates/discord-explorer.yaml:69` | — |
| `discord.explorer.worker.resources.limits` | 734 | — | — | Via `projects/factory/chart/templates/discord-explorer.yaml:69` | — |
| `discord.explorer.worker.resources.limits.cpu` | 735 | — | — | Via `projects/factory/chart/templates/discord-explorer.yaml:69` | — |
| `discord.explorer.worker.resources.limits.memory` | 736 | — | — | Via `projects/factory/chart/templates/discord-explorer.yaml:69` | — |
| `discord.explorer.systemPrompt` | 737 | — | — | `projects/factory/chart/templates/discord-explorer.yaml:163` | — |
| `discord.hermesImage` | 758★ | — | — | `projects/factory/chart/templates/discord-server-agents.yaml:23` | — |
| `discord.hermesImage.repository` | 759 | — | — | Via `projects/factory/chart/templates/discord-server-agents.yaml:23` | — |
| `discord.hermesImage.tag` | 760 | — | — | Via `projects/factory/chart/templates/discord-server-agents.yaml:23` | — |
| `discord.hermesImage.digest` | 761 | — | — | Via `projects/factory/chart/templates/discord-server-agents.yaml:23` | `projects/factory/chart/chart_test.py:2081` |
| `discord.serverAgents` | 767★ | 1009★ | — | `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.homelab` | 768 | 1010 | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.homelab.enabled` | 769 | 1011 | — | Via `projects/factory/chart/templates/_discord.tpl:12` | `projects/factory/chart/chart_test.py:108` |
| `discord.serverAgents.homelab.route` | 772★ | 1012 | — | Via `projects/factory/chart/templates/_discord.tpl:12` | `projects/factory/chart/chart_test.py:2350` |
| `discord.serverAgents.homelab.guild` | 774★ | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | `projects/factory/chart/chart_test.py:2804` |
| `discord.serverAgents.homelab.name` | 775 | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.homelab.llmItemPath` | 779★ | 1018★ | — | Via `projects/factory/chart/templates/_discord.tpl:12` | `projects/factory/chart/chart_test.py:2808` |
| `discord.serverAgents.homelab.provider` | 782★ | 1019 | — | Via `projects/factory/chart/templates/_discord.tpl:12` | `projects/factory/chart/chart_test.py:2610` |
| `discord.serverAgents.homelab.model` | 783 | 1020 | — | Via `projects/factory/chart/templates/_discord.tpl:12` | `projects/factory/chart/chart_test.py:2711` |
| `discord.serverAgents.homelab.baseUrl` | 784 | 1021 | — | Via `projects/factory/chart/templates/_discord.tpl:12` | `projects/factory/chart/chart_test.py:2712` |
| `discord.serverAgents.homelab.cacheTTL` | 787★ | 1022 | — | Via `projects/factory/chart/templates/_discord.tpl:12` | `projects/factory/chart/chart_test.py:2611` |
| `discord.serverAgents.homelab.resources` | 789★ | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.homelab.resources.cpu` | 790 | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | `projects/factory/chart/chart_test.py:2806` |
| `discord.serverAgents.homelab.resources.memory` | 791 | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.homelab.concurrency` | 792 | 1027★ | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.homelab.idleSuspendDelay` | 795★ | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.homelab.servers` | 798★ | 1013 | — | Via `projects/factory/chart/templates/_discord.tpl:12` | `projects/factory/chart/chart_test.py:110` |
| `discord.serverAgents.homelab.hindsightRecall` | 800★ | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | `projects/factory/chart/chart_test.py:4463` |
| `discord.serverAgents.homelab.compression` | 805★ | 1023 | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.homelab.compression.thresholdTokens` | 806 | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.homelab.compression.minTailUserMessages` | 807 | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.homelab.compression.model` | 808 | 1024 | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.homelab.serverTools` | 812★ | 1034★ | — | Via `projects/factory/chart/templates/_discord.tpl:12` | `projects/factory/chart/chart_test.py:2590` |
| `discord.serverAgents.homelab.mcpServers` | 819★ | 1040 | — | Via `projects/factory/chart/templates/_discord.tpl:12` | `projects/factory/chart/chart_test.py:2589` |
| `discord.serverAgents.homelab.memory` | 824★ | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | `projects/factory/chart/chart_test.py:3197` |
| `discord.serverAgents.homelab.worker` | 825 | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.homelab.worker.resources` | 826 | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.homelab.worker.resources.requests` | 827 | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.homelab.worker.resources.requests.cpu` | 828 | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.homelab.worker.resources.requests.memory` | 829 | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.homelab.worker.resources.limits` | 830 | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.homelab.worker.resources.limits.cpu` | 831 | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.homelab.worker.resources.limits.memory` | 832 | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.homelab.toolsPrompt` | 835★ | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.homelab.webToolsPrompt` | 870★ | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.homelab.systemPrompt` | 880 | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.unsafe` | 1020★ | 1080★ | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.unsafe.enabled` | 1021 | 1081 | — | Via `projects/factory/chart/templates/_discord.tpl:12` | `projects/factory/chart/chart_test.py:112` |
| `discord.serverAgents.unsafe.route` | 1022 | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | `projects/factory/chart/chart_test.py:3698` |
| `discord.serverAgents.unsafe.guild` | 1023 | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.unsafe.namespace` | 1024 | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | `projects/factory/chart/chart_test.py:3625` |
| `discord.serverAgents.unsafe.name` | 1025 | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.unsafe.description` | 1026 | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.unsafe.llmItemPath` | 1029★ | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.unsafe.provider` | 1030 | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.unsafe.model` | 1031 | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.unsafe.baseUrl` | 1034★ | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.unsafe.cacheTTL` | 1035 | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.unsafe.resources` | 1036 | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.unsafe.resources.cpu` | 1037 | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.unsafe.resources.memory` | 1038 | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.unsafe.concurrency` | 1039 | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.unsafe.idleSuspendDelay` | 1040 | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.unsafe.servers` | 1041 | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.unsafe.toolsFrom` | 1043★ | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.unsafe.serverTools` | 1044 | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.unsafe.mcpServers` | 1045 | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.unsafe.memory` | 1046 | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | `projects/factory/chart/chart_test.py:3699` |
| `discord.serverAgents.unsafe.worker` | 1047 | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.unsafe.worker.resources` | 1048 | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.unsafe.worker.resources.requests` | 1049 | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.unsafe.worker.resources.requests.cpu` | 1050 | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.unsafe.worker.resources.requests.memory` | 1051 | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.unsafe.worker.resources.limits` | 1052 | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.unsafe.worker.resources.limits.cpu` | 1053 | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.unsafe.worker.resources.limits.memory` | 1054 | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.unsafe.toolsPrompt` | 1057★ | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.unsafe.systemPrompt` | 1085 | — | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.unsafe` | 1147★ | 1084★ | — | `projects/factory/chart/templates/_discord.tpl:30` | — |
| `discord.unsafe.enabled` | 1148 | 1085 | — | `projects/factory/chart/templates/validate.yaml:161` | `projects/factory/chart/chart_test.py:114` |
| `discord.unsafe.agent` | 1149 | — | — | `projects/factory/chart/templates/validate.yaml:162` | — |
| `discord.unsafe.duration` | 1150 | — | — | Via `projects/factory/chart/templates/_discord.tpl:30` | — |
| `discord.unsafe.maxDuration` | 1151 | — | — | Via `projects/factory/chart/templates/_discord.tpl:30` | — |
| `discord.artifacts` | 1158★ | 1092★ | — | `projects/factory/chart/templates/discord-artifacts.yaml:21` | — |
| `discord.artifacts.enabled` | 1159 | 1093 | — | `projects/factory/chart/templates/discord.yaml:321` | `projects/factory/chart/chart_test.py:2921` |
| `discord.artifacts.baseURL` | 1160 | — | — | `projects/factory/chart/templates/discord.yaml:473` | — |
| `discord.artifacts.resources` | 1161 | — | — | Via `projects/factory/chart/templates/discord-artifacts.yaml:21` | — |
| `discord.artifacts.resources.requests` | 1162 | — | — | Via `projects/factory/chart/templates/discord-artifacts.yaml:21` | — |
| `discord.artifacts.resources.requests.cpu` | 1163 | — | — | Via `projects/factory/chart/templates/discord-artifacts.yaml:21` | — |
| `discord.artifacts.resources.requests.memory` | 1164 | — | — | Via `projects/factory/chart/templates/discord-artifacts.yaml:21` | — |
| `discord.artifacts.resources.limits` | 1165 | — | — | Via `projects/factory/chart/templates/discord-artifacts.yaml:21` | — |
| `discord.artifacts.resources.limits.memory` | 1166 | — | — | Via `projects/factory/chart/templates/discord-artifacts.yaml:21` | — |
| `discord.notes` | 1174★ | — | — | `projects/factory/chart/templates/discord-artifacts.yaml:22` | — |
| `discord.notes.enabled` | 1175 | — | — | Via `projects/factory/chart/templates/discord-artifacts.yaml:22` | `projects/factory/chart/chart_test.py:2980` |
| `discord.notes.prompt` | 1176 | — | — | Via `projects/factory/chart/templates/discord-artifacts.yaml:22` | — |
| `discord.notes.memoryPrompt` | 1191★ | — | — | Via `projects/factory/chart/templates/discord-artifacts.yaml:22` | — |
| `discord.notes.viewer` | 1206★ | — | — | Via `projects/factory/chart/templates/discord-artifacts.yaml:22` | — |
| `discord.notes.viewer.enabled` | 1207 | — | — | Via `projects/factory/chart/templates/discord-artifacts.yaml:22` | `projects/factory/chart/chart_test.py:3112` |
| `discord.notes.viewer.indexTTL` | 1208 | — | — | Via `projects/factory/chart/templates/discord-artifacts.yaml:22` | — |
| `discord.notes.viewer.resources` | 1209 | — | — | Via `projects/factory/chart/templates/discord-artifacts.yaml:22` | — |
| `discord.notes.viewer.resources.requests` | 1210 | — | — | Via `projects/factory/chart/templates/discord-artifacts.yaml:22` | — |
| `discord.notes.viewer.resources.requests.cpu` | 1211 | — | — | Via `projects/factory/chart/templates/discord-artifacts.yaml:22` | — |
| `discord.notes.viewer.resources.requests.memory` | 1212 | — | — | Via `projects/factory/chart/templates/discord-artifacts.yaml:22` | — |
| `discord.notes.viewer.resources.limits` | 1213 | — | — | Via `projects/factory/chart/templates/discord-artifacts.yaml:22` | — |
| `discord.notes.viewer.resources.limits.memory` | 1214 | — | — | Via `projects/factory/chart/templates/discord-artifacts.yaml:22` | — |
| `discord.archive` | 1224★ | 1095★ | — | `projects/factory/chart/templates/discord-history.yaml:17` | — |
| `discord.archive.enabled` | 1225 | 1096 | — | `projects/factory/chart/templates/discord.yaml:429` | `projects/factory/chart/chart_test.py:3230` |
| `discord.archive.purge` | 1226 | — | — | `projects/factory/chart/templates/discord.yaml:444` | `projects/factory/chart/chart_test.py:3240` |
| `discord.archive.resources` | 1228★ | — | — | Via `projects/factory/chart/templates/discord-history.yaml:17` | — |
| `discord.archive.resources.requests` | 1229 | — | — | Via `projects/factory/chart/templates/discord-history.yaml:17` | — |
| `discord.archive.resources.requests.cpu` | 1230 | — | — | Via `projects/factory/chart/templates/discord-history.yaml:17` | — |
| `discord.archive.resources.requests.memory` | 1231 | — | — | Via `projects/factory/chart/templates/discord-history.yaml:17` | — |
| `discord.archive.resources.limits` | 1232 | — | — | Via `projects/factory/chart/templates/discord-history.yaml:17` | — |
| `discord.archive.resources.limits.memory` | 1233 | — | — | Via `projects/factory/chart/templates/discord-history.yaml:17` | — |
| `discord.browser` | 1242★ | 1089★ | — | `projects/factory/chart/templates/_factory_run.tpl:365` | — |
| `discord.browser.enabled` | 1243 | 1090 | — | Via `projects/factory/chart/templates/_factory_run.tpl:365` | `projects/factory/chart/chart_test.py:2435` |
| `discord.browser.image` | 1246★ | — | — | Via `projects/factory/chart/templates/_factory_run.tpl:365` | — |
| `discord.browser.tools` | 1251★ | — | — | `projects/factory/chart/templates/_factory_run.tpl:369` | `projects/factory/chart/chart_test.py:2555` |
| `discord.browser.deniedCIDRs` | 1268★ | — | — | Via `projects/factory/chart/templates/_factory_run.tpl:365` | — |
| `discord.browser.resources` | 1278 | — | — | Via `projects/factory/chart/templates/_factory_run.tpl:365` | — |
| `discord.browser.resources.requests` | 1279 | — | — | Via `projects/factory/chart/templates/_factory_run.tpl:365` | — |
| `discord.browser.resources.requests.cpu` | 1280 | — | — | Via `projects/factory/chart/templates/_factory_run.tpl:365` | — |
| `discord.browser.resources.requests.memory` | 1281 | — | — | Via `projects/factory/chart/templates/_factory_run.tpl:365` | — |
| `discord.browser.resources.limits` | 1282 | — | — | Via `projects/factory/chart/templates/_factory_run.tpl:365` | — |
| `discord.browser.resources.limits.memory` | 1283 | — | — | Via `projects/factory/chart/templates/_factory_run.tpl:365` | — |
| `discord.browser.prompt` | 1285★ | — | — | Via `projects/factory/chart/templates/_factory_run.tpl:365` | — |
| `discord.requests` | 1302★ | 1101★ | — | `projects/factory/chart/templates/_factory_run.tpl:384` | — |
| `discord.requests.enabled` | 1303 | 1102 | — | `projects/factory/chart/templates/connector.yaml:203` | `projects/factory/chart/chart_test.py:2980` |
| `discord.requests.binding` | 1304 | — | — | `projects/factory/chart/templates/connector.yaml:205` | — |
| `discord.requests.assignee` | 1305 | 1103 | — | `projects/factory/chart/templates/connector.yaml:206` | `projects/factory/chart/chart_test.py:3332` |
| `discord.requests.decisions` | 1314★ | 1106★ | — | `projects/factory/chart/templates/_factory_run.tpl:386` | `projects/factory/chart/chart_test.py:3333` |
| `discord.requests.resources` | 1315 | — | — | Via `projects/factory/chart/templates/_factory_run.tpl:384` | — |
| `discord.requests.resources.requests` | 1316 | — | — | Via `projects/factory/chart/templates/_factory_run.tpl:384` | — |
| `discord.requests.resources.requests.cpu` | 1317 | — | — | Via `projects/factory/chart/templates/_factory_run.tpl:384` | — |
| `discord.requests.resources.requests.memory` | 1318 | — | — | Via `projects/factory/chart/templates/_factory_run.tpl:384` | — |
| `discord.requests.resources.limits` | 1319 | — | — | Via `projects/factory/chart/templates/_factory_run.tpl:384` | — |
| `discord.requests.resources.limits.memory` | 1320 | — | — | Via `projects/factory/chart/templates/_factory_run.tpl:384` | — |
| `discord.github` | 1327★ | — | — | `projects/factory/chart/templates/discord-github.yaml:12` | — |
| `discord.github.enabled` | 1328 | — | — | `projects/factory/chart/templates/_factory_run.tpl:356` | `projects/factory/chart/chart_test.py:2363` |
| `discord.github.image` | 1329 | — | — | Via `projects/factory/chart/templates/discord-github.yaml:12` | — |
| `discord.github.itemPath` | 1330 | — | — | Via `projects/factory/chart/templates/discord-github.yaml:12` | — |
| `discord.github.tools` | 1331 | — | — | `projects/factory/chart/templates/_factory_run.tpl:360` | — |
| `discord.github.resources` | 1348 | — | — | Via `projects/factory/chart/templates/discord-github.yaml:12` | — |
| `discord.github.resources.requests` | 1349 | — | — | Via `projects/factory/chart/templates/discord-github.yaml:12` | — |
| `discord.github.resources.requests.cpu` | 1350 | — | — | Via `projects/factory/chart/templates/discord-github.yaml:12` | — |
| `discord.github.resources.requests.memory` | 1351 | — | — | Via `projects/factory/chart/templates/discord-github.yaml:12` | — |
| `discord.github.resources.limits` | 1352 | — | — | Via `projects/factory/chart/templates/discord-github.yaml:12` | — |
| `discord.github.resources.limits.memory` | 1353 | — | — | Via `projects/factory/chart/templates/discord-github.yaml:12` | — |
| `discord.github.prompt` | 1355★ | — | — | `projects/factory/chart/templates/discord-server-agents.yaml:377` | — |
| `discord.backfill` | 1369★ | 986★ | — | Via `projects/factory/chart/templates/_discord.tpl:10` | — |
| `discord.backfill.enabled` | 1370 | 987 | — | `projects/factory/chart/templates/discord.yaml:417` | `projects/factory/chart/chart_test.py:88` |
| `discord.backfill.interval` | 1371 | — | — | `projects/factory/chart/templates/discord.yaml:423` | `projects/factory/chart/chart_test.py:1941` |
| `discord.backfill.rate` | 1375★ | — | — | `projects/factory/chart/templates/discord.yaml:425` | `projects/factory/chart/chart_test.py:1942` |
| `discord.backfill.includeBots` | 1377★ | — | — | `projects/factory/chart/templates/discord.yaml:427` | — |
| `discord.bridge.policy.guilds.185442367703220224` | — | 964 | — | Via `projects/factory/chart/templates/discord-artifacts.yaml:28` | — |
| `discord.bridge.policy.guilds.185442367703220224.history` | — | 964 | — | Via `projects/factory/chart/templates/discord-artifacts.yaml:28` | — |
| `discord.bridge.policy.guilds.185442367703220224.ingest` | — | 964 | — | Via `projects/factory/chart/templates/discord-artifacts.yaml:28` | — |
| `discord.bridge.policy.guilds.185442367703220224.ingestSince` | — | 964 | — | Via `projects/factory/chart/templates/discord-artifacts.yaml:28` | — |
| `discord.bridge.policy.guilds.1290668195249917964` | — | 965 | — | Via `projects/factory/chart/templates/discord-artifacts.yaml:28` | — |
| `discord.bridge.policy.guilds.1290668195249917964.history` | — | 965 | — | Via `projects/factory/chart/templates/discord-artifacts.yaml:28` | — |
| `discord.bridge.policy.guilds.1290668195249917964.ingest` | — | 965 | — | Via `projects/factory/chart/templates/discord-artifacts.yaml:28` | — |
| `discord.bridge.policy.guilds.1290668195249917964.ingestSince` | — | 965 | — | Via `projects/factory/chart/templates/discord-artifacts.yaml:28` | — |
| `discord.bridge.policy.guilds.1501965852042330302` | — | 966 | — | Via `projects/factory/chart/templates/discord-artifacts.yaml:28` | — |
| `discord.bridge.policy.guilds.1501965852042330302.history` | — | 966 | — | Via `projects/factory/chart/templates/discord-artifacts.yaml:28` | — |
| `discord.bridge.policy.guilds.1501965852042330302.ingest` | — | 966 | — | Via `projects/factory/chart/templates/discord-artifacts.yaml:28` | — |
| `discord.bridge.policy.guilds.1501965852042330302.ingestSince` | — | 966 | — | Via `projects/factory/chart/templates/discord-artifacts.yaml:28` | — |
| `discord.bridge.policy.guilds.1512814732392927463` | — | 967 | — | Via `projects/factory/chart/templates/discord-artifacts.yaml:28` | — |
| `discord.bridge.policy.guilds.1512814732392927463.history` | — | 967 | — | Via `projects/factory/chart/templates/discord-artifacts.yaml:28` | — |
| `discord.bridge.policy.guilds.1512814732392927463.ingest` | — | 967 | — | Via `projects/factory/chart/templates/discord-artifacts.yaml:28` | — |
| `discord.bridge.policy.guilds.1512814732392927463.ingestSince` | — | 967 | — | Via `projects/factory/chart/templates/discord-artifacts.yaml:28` | — |
| `discord.bridge.policy.guilds.1579434484175208529` | — | 968 | — | Via `projects/factory/chart/templates/discord-artifacts.yaml:28` | — |
| `discord.bridge.policy.guilds.1579434484175208529.ingest` | — | 968 | — | Via `projects/factory/chart/templates/discord-artifacts.yaml:28` | — |
| `discord.bridge.policy.guilds.1579434484175208529.ingestSince` | — | 968 | — | Via `projects/factory/chart/templates/discord-artifacts.yaml:28` | — |
| `discord.serverAgents.homelab.serverTools.codeExecution` | — | 1035 | — | Via `projects/factory/chart/templates/_discord.tpl:12` | `projects/factory/chart/chart_test.py:3123` |
| `discord.serverAgents.homelab.serverTools.webSearch` | — | 1036 | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.homelab.serverTools.webSearch.maxUses` | — | 1037 | — | Via `projects/factory/chart/templates/_discord.tpl:12` | `projects/factory/chart/chart_test.py:2566` |
| `discord.serverAgents.homelab.serverTools.webFetch` | — | 1038 | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.homelab.serverTools.webFetch.maxUses` | — | 1039 | — | Via `projects/factory/chart/templates/_discord.tpl:12` | `projects/factory/chart/chart_test.py:2567` |
| `discord.serverAgents.homelab.mcpServers.[0].name` | — | 1042★ | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.homelab.mcpServers.[0].url` | — | 1043 | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.homelab.mcpServers.[0].tools` | — | 1044 | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.homelab.mcpServers.[1].name` | — | 1051★ | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.homelab.mcpServers.[1].url` | — | 1052 | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.homelab.mcpServers.[1].actorJwt` | — | 1053 | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.homelab.mcpServers.[1].actorJwt.audiences` | — | 1054 | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.homelab.mcpServers.[1].tools` | — | 1055 | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.homelab.mcpServers.[2].name` | — | 1061★ | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.homelab.mcpServers.[2].url` | — | 1062 | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.homelab.mcpServers.[2].actorJwt` | — | 1063 | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.homelab.mcpServers.[2].actorJwt.audiences` | — | 1064 | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.homelab.mcpServers.[2].tools` | — | 1065 | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.homelab.mcpServers.[3].name` | — | 1072★ | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.homelab.mcpServers.[3].url` | — | 1073 | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.homelab.mcpServers.[3].actorJwt` | — | 1074 | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.homelab.mcpServers.[3].actorJwt.audiences` | — | 1075 | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |
| `discord.serverAgents.homelab.mcpServers.[3].tools` | — | 1076 | — | Via `projects/factory/chart/templates/_discord.tpl:12` | — |

### `itsaplan`

| Key | C | D | Schema description | Reader | Test assignment |
| --- | --- | --- | --- | --- | --- |
| `itsaplan` | 1382★ | 381★ | 251 | `projects/factory/chart/templates/_itsaplan.tpl:133` | — |
| `itsaplan.enabled` | 1383 | 382 | — | `projects/factory/chart/templates/_helpers.tpl:154` | `projects/factory/chart/chart_test.py:654` |
| `itsaplan.namespace` | 1387★ | — | — | `projects/factory/chart/templates/_binding.tpl:46` | `projects/factory/chart/itsaplan_test.py:1222` |
| `itsaplan.host` | 1391★ | — | — | `projects/factory/chart/templates/_itsaplan.tpl:14` | — |
| `itsaplan.apiPath` | 1392 | — | 260 | `projects/factory/chart/templates/_itsaplan.tpl:15` | — |
| `itsaplan.webImage` | 1394★ | — | — | Via `projects/factory/chart/templates/_itsaplan.tpl:133` | — |
| `itsaplan.webImage.repository` | 1395 | — | — | `projects/factory/chart/templates/itsaplan.yaml:374` | — |
| `itsaplan.webImage.tag` | 1396 | — | — | Via `projects/factory/chart/templates/_itsaplan.tpl:133` | — |
| `itsaplan.webImage.digest` | 1397 | — | — | `projects/factory/chart/templates/image-pull-secret.yaml:1` | `projects/factory/chart/itsaplan_test.py:195` |
| `itsaplan.images` | 1398 | — | — | Via `projects/factory/chart/templates/_itsaplan.tpl:133` | — |
| `itsaplan.images.api` | 1399 | — | — | `projects/factory/chart/templates/itsaplan-jobs.yaml:143` | — |
| `itsaplan.images.web` | 1400 | — | — | `projects/factory/chart/templates/itsaplan-session-forward.yaml:39` | — |
| `itsaplan.images.worker` | 1401 | — | — | `projects/factory/chart/templates/itsaplan.yaml:459` | — |
| `itsaplan.images.jobs` | 1403★ | — | — | `projects/factory/chart/templates/ci-kick.yaml:63` | — |
| `itsaplan.database` | 1408★ | 395 | — | Via `projects/factory/chart/templates/_itsaplan.tpl:133` | — |
| `itsaplan.database.secretName` | 1409 | — | — | `projects/factory/chart/templates/_itsaplan.tpl:165` | — |
| `itsaplan.database.endpoints` | 1410 | 396 | — | `projects/factory/chart/templates/itsaplan-network-policy.yaml:94` | `projects/factory/chart/itsaplan_test.py:35` |
| `itsaplan.database.port` | 1411 | — | — | `projects/factory/chart/templates/itsaplan-network-policy.yaml:99` | — |
| `itsaplan.s3` | 1415★ | 400 | — | Via `projects/factory/chart/templates/_itsaplan.tpl:133` | — |
| `itsaplan.s3.secretName` | 1416 | — | — | `projects/factory/chart/templates/_itsaplan.tpl:154` | — |
| `itsaplan.s3.endpoints` | 1417 | 401 | — | `projects/factory/chart/templates/itsaplan-network-policy.yaml:102` | `projects/factory/chart/itsaplan_test.py:38` |
| `itsaplan.s3.port` | 1418 | — | — | `projects/factory/chart/templates/itsaplan-network-policy.yaml:107` | — |
| `itsaplan.oidc` | 1424★ | — | — | Via `projects/factory/chart/templates/_itsaplan.tpl:133` | — |
| `itsaplan.oidc.discoveryUrl` | 1425 | — | — | `projects/factory/chart/templates/itsaplan-jobs.yaml:53` | — |
| `itsaplan.oidc.clientId` | 1426 | — | — | `projects/factory/chart/templates/itsaplan-jobs.yaml:53` | — |
| `itsaplan.oidc.label` | 1427 | — | — | `projects/factory/chart/templates/itsaplan-jobs.yaml:53` | — |
| `itsaplan.oidc.clientSecretName` | 1428 | — | — | `projects/factory/chart/templates/itsaplan-jobs.yaml:199` | — |
| `itsaplan.admin` | 1431★ | — | — | Via `projects/factory/chart/templates/_itsaplan.tpl:133` | — |
| `itsaplan.admin.email` | 1432 | — | — | `projects/factory/chart/templates/_itsaplan.tpl:198` | — |
| `itsaplan.admin.name` | 1433 | — | — | `projects/factory/chart/templates/itsaplan-jobs.yaml:52` | — |
| `itsaplan.bootstrap` | 1440★ | — | — | Via `projects/factory/chart/templates/_itsaplan.tpl:133` | — |
| `itsaplan.bootstrap.team` | 1441 | — | — | `projects/factory/chart/templates/itsaplan-jobs.yaml:54` | — |
| `itsaplan.bootstrap.team.name` | 1442 | — | — | Via `projects/factory/chart/templates/itsaplan-jobs.yaml:54` | — |
| `itsaplan.bootstrap.team.slug` | 1443 | — | — | Via `projects/factory/chart/templates/itsaplan-jobs.yaml:54` | — |
| `itsaplan.bootstrap.project` | 1444 | — | — | `projects/factory/chart/templates/itsaplan-jobs.yaml:55` | — |
| `itsaplan.bootstrap.project.key` | 1445 | — | — | `projects/factory/chart/templates/_itsaplan.tpl:241` | — |
| `itsaplan.bootstrap.project.name` | 1446 | — | — | Via `projects/factory/chart/templates/itsaplan-jobs.yaml:55` | — |
| `itsaplan.bootstrap.project.description` | 1447 | — | — | Via `projects/factory/chart/templates/itsaplan-jobs.yaml:55` | — |
| `itsaplan.bootstrap.agents` | 1448 | — | — | `projects/factory/chart/templates/_itsaplan.tpl:31` | — |
| `itsaplan.bootstrap.agents.[0].username` | 1452★ | — | — | Via `projects/factory/chart/templates/_itsaplan.tpl:31` | — |
| `itsaplan.bootstrap.agents.[0].name` | 1453 | — | — | Via `projects/factory/chart/templates/_itsaplan.tpl:31` | — |
| `itsaplan.bootstrap.agents.[0].triggerOnAssign` | 1454 | — | — | Via `projects/factory/chart/templates/_itsaplan.tpl:31` | — |
| `itsaplan.bootstrap.agents.[0].triggerOnMention` | 1455 | — | — | Via `projects/factory/chart/templates/_itsaplan.tpl:31` | — |
| `itsaplan.bootstrap.agents.[1].username` | 1458★ | — | — | Via `projects/factory/chart/templates/_itsaplan.tpl:31` | — |
| `itsaplan.bootstrap.agents.[1].name` | 1459 | — | — | Via `projects/factory/chart/templates/_itsaplan.tpl:31` | — |
| `itsaplan.bootstrap.agents.[1].triggerOnAssign` | 1460 | — | — | Via `projects/factory/chart/templates/_itsaplan.tpl:31` | — |
| `itsaplan.bootstrap.agents.[1].triggerOnMention` | 1461 | — | — | Via `projects/factory/chart/templates/_itsaplan.tpl:31` | — |
| `itsaplan.bootstrap.agents.[2].username` | 1464★ | — | — | Via `projects/factory/chart/templates/_itsaplan.tpl:31` | — |
| `itsaplan.bootstrap.agents.[2].name` | 1465 | — | — | Via `projects/factory/chart/templates/_itsaplan.tpl:31` | — |
| `itsaplan.bootstrap.agents.[2].triggerOnAssign` | 1466 | — | — | Via `projects/factory/chart/templates/_itsaplan.tpl:31` | — |
| `itsaplan.bootstrap.agents.[2].triggerOnMention` | 1467 | — | — | Via `projects/factory/chart/templates/_itsaplan.tpl:31` | — |
| `itsaplan.bootstrap.agents.[3].username` | 1470★ | — | — | Via `projects/factory/chart/templates/_itsaplan.tpl:31` | — |
| `itsaplan.bootstrap.agents.[3].name` | 1471 | — | — | Via `projects/factory/chart/templates/_itsaplan.tpl:31` | — |
| `itsaplan.bootstrap.agents.[3].readOnly` | 1472 | — | 373 | Via `projects/factory/chart/templates/_itsaplan.tpl:31` | — |
| `itsaplan.bootstrap.areaLabels` | 1477★ | — | 380 | `projects/factory/chart/templates/itsaplan-jobs.yaml:59` | — |
| `itsaplan.bootstrap.areaLabels.group` | 1478 | — | — | Via `projects/factory/chart/templates/itsaplan-jobs.yaml:59` | — |
| `itsaplan.bootstrap.areaLabels.labels` | 1479 | — | — | Via `projects/factory/chart/templates/itsaplan-jobs.yaml:59` | — |
| `itsaplan.bootstrap.factoryPageField` | 1496★ | — | 394 | `projects/factory/chart/templates/itsaplan-jobs.yaml:60` | — |
| `itsaplan.env` | 1498★ | — | — | `projects/factory/chart/templates/itsaplan.yaml:33` | — |
| `itsaplan.resources` | 1499 | 385★ | — | Via `projects/factory/chart/templates/_itsaplan.tpl:133` | — |
| `itsaplan.resources.api` | 1500 | 386 | — | `projects/factory/chart/templates/itsaplan.yaml:264` | — |
| `itsaplan.resources.api.requests` | 1501 | 387 | — | Via `projects/factory/chart/templates/itsaplan.yaml:264` | — |
| `itsaplan.resources.api.requests.cpu` | 1502 | — | — | Via `projects/factory/chart/templates/itsaplan.yaml:264` | — |
| `itsaplan.resources.api.requests.memory` | 1503 | 388 | — | Via `projects/factory/chart/templates/itsaplan.yaml:264` | — |
| `itsaplan.resources.api.limits` | 1504 | — | — | Via `projects/factory/chart/templates/itsaplan.yaml:264` | — |
| `itsaplan.resources.api.limits.memory` | 1505 | — | — | Via `projects/factory/chart/templates/itsaplan.yaml:264` | — |
| `itsaplan.resources.web` | 1506 | 389 | — | `projects/factory/chart/templates/itsaplan.yaml:402` | — |
| `itsaplan.resources.web.requests` | 1507 | 390 | — | Via `projects/factory/chart/templates/itsaplan.yaml:402` | — |
| `itsaplan.resources.web.requests.cpu` | 1508 | — | — | Via `projects/factory/chart/templates/itsaplan.yaml:402` | — |
| `itsaplan.resources.web.requests.memory` | 1509 | 391 | — | Via `projects/factory/chart/templates/itsaplan.yaml:402` | — |
| `itsaplan.resources.web.limits` | 1510 | — | — | Via `projects/factory/chart/templates/itsaplan.yaml:402` | — |
| `itsaplan.resources.web.limits.memory` | 1511 | — | — | Via `projects/factory/chart/templates/itsaplan.yaml:402` | — |
| `itsaplan.resources.worker` | 1512 | 392 | — | `projects/factory/chart/templates/itsaplan.yaml:453` | — |
| `itsaplan.resources.worker.requests` | 1513 | 393 | — | Via `projects/factory/chart/templates/itsaplan.yaml:453` | — |
| `itsaplan.resources.worker.requests.cpu` | 1514 | — | — | Via `projects/factory/chart/templates/itsaplan.yaml:453` | — |
| `itsaplan.resources.worker.requests.memory` | 1515 | 394 | — | Via `projects/factory/chart/templates/itsaplan.yaml:453` | — |
| `itsaplan.resources.worker.limits` | 1516 | — | — | Via `projects/factory/chart/templates/itsaplan.yaml:453` | — |
| `itsaplan.resources.worker.limits.memory` | 1517 | — | — | Via `projects/factory/chart/templates/itsaplan.yaml:453` | — |
| `itsaplan.resources.jobs` | 1518 | — | — | `projects/factory/chart/templates/_itsaplan.tpl:172` | — |
| `itsaplan.resources.jobs.requests` | 1519 | — | — | Via `projects/factory/chart/templates/_itsaplan.tpl:172` | — |
| `itsaplan.resources.jobs.requests.cpu` | 1520 | — | — | Via `projects/factory/chart/templates/_itsaplan.tpl:172` | — |
| `itsaplan.resources.jobs.requests.memory` | 1521 | — | — | Via `projects/factory/chart/templates/_itsaplan.tpl:172` | — |
| `itsaplan.resources.jobs.limits` | 1522 | — | — | Via `projects/factory/chart/templates/_itsaplan.tpl:172` | — |
| `itsaplan.resources.jobs.limits.memory` | 1523 | — | — | Via `projects/factory/chart/templates/_itsaplan.tpl:172` | — |
| `itsaplan.route` | 1526★ | — | — | Via `projects/factory/chart/templates/_itsaplan.tpl:133` | — |
| `itsaplan.route.enabled` | 1527 | — | — | `projects/factory/chart/templates/itsaplan-route.yaml:1` | — |
| `itsaplan.route.gateway` | 1528 | — | — | Via `projects/factory/chart/templates/_itsaplan.tpl:133` | — |
| `itsaplan.route.gateway.name` | 1529 | — | — | `projects/factory/chart/templates/itsaplan-route.yaml:48` | — |
| `itsaplan.route.gateway.namespace` | 1530 | — | — | `projects/factory/chart/templates/itsaplan-route.yaml:49` | — |
| `itsaplan.database.endpoints.[0].matchLabels` | — | 397 | — | Via `projects/factory/chart/templates/itsaplan-network-policy.yaml:94` | — |
| `itsaplan.database.endpoints.[0].matchLabels.k8s:io.kubernetes.pod.namespace` | — | 398 | — | Via `projects/factory/chart/templates/itsaplan-network-policy.yaml:94` | — |
| `itsaplan.database.endpoints.[0].matchLabels.cnpg.io/cluster` | — | 399 | — | Via `projects/factory/chart/templates/itsaplan-network-policy.yaml:94` | — |
| `itsaplan.s3.endpoints.[0].matchLabels` | — | 402 | — | Via `projects/factory/chart/templates/itsaplan-network-policy.yaml:102` | — |
| `itsaplan.s3.endpoints.[0].matchLabels.k8s:io.kubernetes.pod.namespace` | — | 403 | — | Via `projects/factory/chart/templates/itsaplan-network-policy.yaml:102` | — |
| `itsaplan.s3.endpoints.[0].matchLabels.app.kubernetes.io/name` | — | 404 | — | Via `projects/factory/chart/templates/itsaplan-network-policy.yaml:102` | — |

### `leaderboard`

| Key | C | D | Schema description | Reader | Test assignment |
| --- | --- | --- | --- | --- | --- |
| `leaderboard` | 1537★ | 408★ | — | — | — |
| `leaderboard.enabled` | 1538 | 409 | — | `projects/factory/chart/templates/broker-network-policy.yaml:40` | `projects/factory/chart/broker_ingress_test.py:87` |

### `connector`

| Key | C | D | Schema description | Reader | Test assignment |
| --- | --- | --- | --- | --- | --- |
| `connector` | 1540 | 413★ | 943 | `projects/factory/chart/templates/connector-network-policy.yaml:7` | — |
| `connector.githubStateWakeups` | 1543★ | 419★ | — | `projects/factory/chart/templates/connector.yaml:386` | `projects/factory/chart/connector_test.py:1574` |
| `connector.githubWakeRepositories` | 1545★ | — | — | `projects/factory/chart/templates/connector.yaml:377` | — |
| `connector.traceEndpoint` | 1547★ | 414 | — | `projects/factory/chart/templates/connector-network-policy.yaml:72` | `projects/factory/chart/connector_test.py:413` |
| `connector.memoryRetainURL` | 1548 | — | — | `projects/factory/chart/templates/connector.yaml:364` | `projects/factory/chart/connector_test.py:179` |
| `connector.notify` | 1550★ | — | — | Via `projects/factory/chart/templates/connector-network-policy.yaml:7` | — |
| `connector.notify.enabled` | 1551 | — | — | `projects/factory/chart/templates/_planner.tpl:58` | `projects/factory/chart/connector_test.py:1004` |
| `connector.notify.secretName` | 1552 | — | — | `projects/factory/chart/templates/connector.yaml:559` | `projects/factory/chart/connector_test.py:1060` |
| `connector.notify.itemPath` | 1553 | — | — | `projects/factory/chart/templates/connector.yaml:643` | `projects/factory/chart/connector_test.py:1061` |
| `connector.triageDigestWebhook` | 1557★ | 448★ | — | Via `projects/factory/chart/templates/connector-network-policy.yaml:7` | — |
| `connector.triageDigestWebhook.enabled` | 1558 | 449 | — | `projects/factory/chart/templates/connector-network-policy.yaml:94` | `projects/factory/chart/connector_test.py:1070` |
| `connector.triageDigestWebhook.secretName` | 1559 | — | — | `projects/factory/chart/templates/connector.yaml:569` | `projects/factory/chart/connector_test.py:1110` |
| `connector.triageDigestWebhook.item` | 1560 | — | — | `projects/factory/chart/templates/connector.yaml:659` | `projects/factory/chart/connector_test.py:1111` |
| `connector.triageQueue` | 1564★ | — | 972 | `projects/factory/chart/templates/connector.yaml:199` | `projects/factory/chart/connector_test.py:229` |
| `connector.enabled` | 1569★ | 415 | — | `projects/factory/chart/templates/_helpers.tpl:154` | `projects/factory/chart/connector_test.py:370` |
| `connector.image` | 1571★ | — | — | `projects/factory/chart/templates/_connector.tpl:17` | — |
| `connector.image.repository` | 1572 | — | — | `projects/factory/chart/templates/_connector.tpl:18` | — |
| `connector.image.tag` | 1573 | — | — | `projects/factory/chart/templates/_connector.tpl:18` | — |
| `connector.image.digest` | 1574 | — | — | `projects/factory/chart/templates/_connector.tpl:18` | `projects/factory/chart/connector_test.py:419` |
| `connector.image.pullPolicy` | 1575 | — | — | `projects/factory/chart/templates/connector.yaml:347` | — |
| `connector.coordinator` | 1580★ | — | — | `projects/factory/chart/templates/connector.yaml:52` | `projects/factory/chart/connector_test.py:953` |
| `connector.agents` | 1581 | 435★ | — | `projects/factory/chart/templates/connector.yaml:55` | — |
| `connector.agents.[0].username` | 1582 | 436 = | — | Via `projects/factory/chart/templates/connector.yaml:55` | — |
| `connector.agents.[0].concurrency` | 1583 | 437 | — | Via `projects/factory/chart/templates/connector.yaml:55` | — |
| `connector.plannerSchedules` | 1601★ | 503★ | — | `projects/factory/chart/templates/_planner.tpl:6` | `projects/factory/chart/arbiter_test.py:69` |
| `connector.plannerSchedules.[0].name` | 1602 | 506★ = | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[0].namespace` | 1603 | 507 = | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[0].ceiling` | 1604 | 508 = | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[0].minInterval` | 1605 | 510★ | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[0].cooldown` | 1606 | 511 = | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[0].perRun` | 1607 | 512 = | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[0].cron` | 1608 | 513 | 1096 | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[0].actions` | 1609 | 514 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[0].prompt` | 1610 | 515 | 1103 | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[0].issueTitle` | 1622 | 549 = | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[0].instructions` | 1623 | 550 = | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[1].name` | 1625★ | 551 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[1].namespace` | 1626 | 552 = | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[1].ceiling` | 1627 | 553 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[1].minInterval` | 1628 | 554 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[1].cooldown` | 1629 | 555 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[1].perRun` | 1630 | 556 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[1].issueTitle` | 1631 | 557 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[1].instructions` | 1632 | 558 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[2].name` | 1636 | 559 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[2].namespace` | 1637 | 560 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[2].ceiling` | 1638 | 561 = | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[2].minInterval` | 1639 | 563★ | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[2].cooldown` | 1640 | 564 = | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[2].perRun` | 1641 | 565 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[2].issueTitle` | 1642 | 583 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[2].instructions` | 1643 | 584 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[3].name` | 1647 | 588 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[3].namespace` | 1648 | 589 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[3].ceiling` | 1649 | 590 = | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[3].minInterval` | 1650 | 592★ | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[3].cooldown` | 1651 | 593 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[3].perRun` | 1652 | 594 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[3].issueTitle` | 1653 | 610 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[3].instructions` | 1654 | 611 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerAgents` | 1666★ | 479★ | 1112 | `projects/factory/chart/templates/_factory_run.tpl:201` | `projects/factory/chart/arbiter_test.py:68` |
| `connector.bindings` | 1681★ | 786 | 1134 | `projects/factory/chart/templates/_autoscaling.tpl:55` | `projects/factory/chart/connector_test.py:935` |
| `connector.intervals` | 1691★ | 450 | — | `projects/factory/chart/templates/connector.yaml:152` | — |
| `connector.links` | 1696★ | 469★ | — | `projects/factory/chart/templates/connector.yaml:146` | — |
| `connector.links.issue` | 1697 | — | — | Via `projects/factory/chart/templates/connector.yaml:146` | — |
| `connector.links.run` | 1698 | 470 | — | Via `projects/factory/chart/templates/connector.yaml:146` | — |
| `connector.links.session` | 1699 | — | — | Via `projects/factory/chart/templates/connector.yaml:146` | — |
| `connector.buildbuddy` | 1708★ | 474★ | 1294 | `projects/factory/chart/templates/ci-kick.yaml:9` | — |
| `connector.buildbuddy.enabled` | 1709 | 475 | — | Via `projects/factory/chart/templates/ci-kick.yaml:9` | `projects/factory/chart/ci_kick_test.py:200` |
| `connector.buildbuddy.host` | 1710 | 476 | — | `projects/factory/chart/templates/ci-kick.yaml:10` | `projects/factory/chart/chart_test.py:3960` |
| `connector.buildbuddy.itemPath` | 1711 | — | — | `projects/factory/chart/templates/ci-kick.yaml:10` | `projects/factory/chart/connector_test.py:1122` |
| `connector.buildbuddy.key` | 1712 | — | — | `projects/factory/chart/templates/ci-kick.yaml:10` | `projects/factory/chart/connector_test.py:1328` |
| `connector.alertTickets` | 1721★ | — | 1311 | `projects/factory/chart/templates/connector-network-policy.yaml:62` | — |
| `connector.alertTickets.enabled` | 1722 | — | — | Via `projects/factory/chart/templates/connector-network-policy.yaml:62` | `projects/factory/chart/connector_test.py:1163` |
| `connector.alertTickets.prometheusURL` | 1723 | — | — | Via `projects/factory/chart/templates/connector-network-policy.yaml:62` | `projects/factory/chart/connector_test.py:1178` |
| `connector.alertTickets.grafanaURL` | 1724 | — | — | Via `projects/factory/chart/templates/connector-network-policy.yaml:62` | — |
| `connector.alertTickets.project` | 1725 | — | — | Via `projects/factory/chart/templates/connector-network-policy.yaml:62` | — |
| `connector.alertTickets.label` | 1726 | — | — | Via `projects/factory/chart/templates/connector-network-policy.yaml:62` | — |
| `connector.alertTickets.interval` | 1727 | — | — | Via `projects/factory/chart/templates/connector-network-policy.yaml:62` | — |
| `connector.alertTickets.minFiring` | 1728 | — | — | Via `projects/factory/chart/templates/connector-network-policy.yaml:62` | — |
| `connector.alertTickets.window` | 1729 | — | — | Via `projects/factory/chart/templates/connector-network-policy.yaml:62` | — |
| `connector.alertTickets.resolveAfter` | 1730 | — | — | Via `projects/factory/chart/templates/connector-network-policy.yaml:62` | — |
| `connector.alertTickets.maxWrites` | 1732★ | — | — | Via `projects/factory/chart/templates/connector-network-policy.yaml:62` | — |
| `connector.fixVerdicts` | 1738★ | 422★ | 1334 | `projects/factory/chart/templates/connector.yaml:662` | — |
| `connector.fixVerdicts.enabled` | 1739 | 423 | — | `projects/factory/chart/templates/connector.yaml:217` | `projects/factory/chart/connector_test.py:1209` |
| `connector.fixVerdicts.argoNamespace` | 1740 | — | — | `projects/factory/chart/templates/connector.yaml:401` | — |
| `connector.fixVerdicts.argoApplication` | 1741 | — | — | `projects/factory/chart/templates/connector.yaml:403` | — |
| `connector.fixVerdicts.chart` | 1742 | — | — | `projects/factory/chart/templates/connector.yaml:219` | — |
| `connector.recoveryAutoAttest` | 1749★ | — | 1379 | `projects/factory/chart/templates/connector-network-policy.yaml:62` | — |
| `connector.recoveryAutoAttest.enabled` | 1750 | — | — | Via `projects/factory/chart/templates/connector-network-policy.yaml:62` | `projects/factory/chart/connector_test.py:1164` |
| `connector.recoveryAutoAttest.prometheusURL` | 1751 | — | — | Via `projects/factory/chart/templates/connector-network-policy.yaml:62` | `projects/factory/chart/connector_test.py:1239` |
| `connector.recoveryAutoAttest.tries` | 1752 | — | — | Via `projects/factory/chart/templates/connector-network-policy.yaml:62` | — |
| `connector.recoveryAutoAttest.interval` | 1753 | — | — | Via `projects/factory/chart/templates/connector-network-policy.yaml:62` | — |
| `connector.sessionMerges` | 1764★ | — | 1364 | `projects/factory/chart/templates/connector.yaml:229` | — |
| `connector.sessionMerges.enabled` | 1765 | — | — | Via `projects/factory/chart/templates/connector.yaml:229` | `projects/factory/chart/connector_test.py:1255` |
| `connector.sessionMerges.project` | 1766 | — | — | Via `projects/factory/chart/templates/connector.yaml:229` | — |
| `connector.sessionMerges.interval` | 1767 | — | — | Via `projects/factory/chart/templates/connector.yaml:229` | — |
| `connector.sessionMerges.lookback` | 1768 | — | — | Via `projects/factory/chart/templates/connector.yaml:229` | — |
| `connector.sessionMerges.stuckAfter` | 1769 | — | — | Via `projects/factory/chart/templates/connector.yaml:229` | — |
| `connector.sessionMerges.sessionUser` | 1770 | — | — | Via `projects/factory/chart/templates/connector.yaml:229` | — |
| `connector.sessionMerges.ownerUser` | 1771 | — | — | Via `projects/factory/chart/templates/connector.yaml:229` | — |
| `connector.sessionMerges.ownerLogin` | 1772 | — | — | Via `projects/factory/chart/templates/connector.yaml:229` | — |
| `connector.holdArbiter` | 1782★ | 428★ | 1354 | `projects/factory/chart/templates/_reviewer.tpl:119` | — |
| `connector.holdArbiter.enabled` | 1783 | 429 | — | Via `projects/factory/chart/templates/_reviewer.tpl:119` | `projects/factory/chart/arbiter_test.py:585` |
| `connector.holdArbiter.timeout` | 1784 | — | — | Via `projects/factory/chart/templates/_reviewer.tpl:119` | — |
| `connector.holdArbiter.maxInFlight` | 1785 | — | — | Via `projects/factory/chart/templates/_reviewer.tpl:119` | — |
| `connector.database` | 1789★ | 823 | — | Via `projects/factory/chart/templates/connector-network-policy.yaml:7` | — |
| `connector.database.secretName` | 1790 | — | — | `projects/factory/chart/templates/connector.yaml:384` | — |
| `connector.database.reaperSecretName` | 1793★ | — | — | `projects/factory/chart/templates/reaper.yaml:122` | — |
| `connector.database.endpoints` | 1794 | 824 | — | `projects/factory/chart/templates/broker-network-policy.yaml:78` | — |
| `connector.database.port` | 1795 | — | — | `projects/factory/chart/templates/broker-network-policy.yaml:84` | — |
| `connector.metricsPort` | 1797★ | — | — | `projects/factory/chart/templates/connector.yaml:429` | — |
| `connector.resources` | 1798 | — | — | `projects/factory/chart/templates/connector.yaml:470` | — |
| `connector.resources.requests` | 1799 | — | — | Via `projects/factory/chart/templates/connector.yaml:470` | — |
| `connector.resources.requests.cpu` | 1800 | — | — | Via `projects/factory/chart/templates/connector.yaml:470` | — |
| `connector.resources.requests.memory` | 1801 | — | — | Via `projects/factory/chart/templates/connector.yaml:470` | — |
| `connector.resources.limits` | 1802 | — | — | Via `projects/factory/chart/templates/connector.yaml:470` | — |
| `connector.resources.limits.memory` | 1803 | — | — | Via `projects/factory/chart/templates/connector.yaml:470` | — |
| `connector.agents.[1].username` | — | 438 | — | Via `projects/factory/chart/templates/connector.yaml:55` | — |
| `connector.agents.[1].drain` | — | 439 | — | Via `projects/factory/chart/templates/connector.yaml:55` | — |
| `connector.intervals.reviewPoll` | — | 451 | — | Via `projects/factory/chart/templates/connector.yaml:152` | — |
| `connector.intervals.workerWait` | — | 458★ | 1278 | Via `projects/factory/chart/templates/connector.yaml:152` | `projects/factory/chart/autoscaling_test.py:315` |
| `connector.intervals.toolLease` | — | 465★ | — | Via `projects/factory/chart/templates/connector.yaml:152` | `projects/factory/chart/connector_test.py:688` |
| `connector.intervals.forceDelete` | — | 466 | — | Via `projects/factory/chart/templates/connector.yaml:152` | — |
| `connector.plannerAgents.tool-guidance` | — | 480 | — | Via `projects/factory/chart/templates/_factory_run.tpl:201` | — |
| `connector.plannerAgents.tool-guidance.kagentNamespace` | — | 481 | — | Via `projects/factory/chart/templates/_factory_run.tpl:201` | — |
| `connector.plannerAgents.tool-guidance.kagentAgent` | — | 482 | — | Via `projects/factory/chart/templates/_factory_run.tpl:201` | — |
| `connector.plannerAgents.memory-audit` | — | 483 | — | Via `projects/factory/chart/templates/_factory_run.tpl:201` | — |
| `connector.plannerAgents.memory-audit.kagentNamespace` | — | 484 | — | Via `projects/factory/chart/templates/_factory_run.tpl:201` | — |
| `connector.plannerAgents.memory-audit.kagentAgent` | — | 485 | — | Via `projects/factory/chart/templates/_factory_run.tpl:201` | — |
| `connector.plannerAgents.fable` | — | 486 | — | Via `projects/factory/chart/templates/_factory_run.tpl:201` | — |
| `connector.plannerAgents.fable.kagentNamespace` | — | 487 | — | Via `projects/factory/chart/templates/_factory_run.tpl:201` | — |
| `connector.plannerAgents.fable.kagentAgent` | — | 488 | — | Via `projects/factory/chart/templates/_factory_run.tpl:201` | — |
| `connector.plannerSchedules.[2].maxPerDay` | — | 570★ | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[2].maxPerWeek` | — | 571 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[2].maxDelegatedPerDay` | — | 572 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[2].cron` | — | 573 | 1096 | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[2].prompt` | — | 574 | 1103 | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[3].maxPerDay` | — | 595 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[3].maxPerWeek` | — | 596 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[3].maxDelegatedPerDay` | — | 597 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[3].cron` | — | 598 | 1096 | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[3].prompt` | — | 599 | 1103 | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[4].name` | — | 615 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[4].namespace` | — | 616 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[4].ceiling` | — | 617 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[4].minInterval` | — | 619★ | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[4].cooldown` | — | 620 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[4].perRun` | — | 621 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[4].maxPerDay` | — | 622 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[4].maxPerWeek` | — | 623 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[4].maxDelegatedPerDay` | — | 624 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[4].cron` | — | 625 | 1096 | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[4].prompt` | — | 626 | 1103 | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[4].issueTitle` | — | 634 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[4].instructions` | — | 635 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[5].name` | — | 642★ | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[5].namespace` | — | 643 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[5].ceiling` | — | 644 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[5].minInterval` | — | 646★ | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[5].cooldown` | — | 647 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[5].perRun` | — | 648 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[5].maxPerDay` | — | 650★ | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[5].maxPerWeek` | — | 651 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[5].maxDelegatedPerDay` | — | 652 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[5].cron` | — | 653 | 1096 | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[5].inputs` | — | 654 | 1065 | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[5].fixVerdicts` | — | 657★ | 1082 | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[5].prompt` | — | 658 | 1103 | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[5].issueTitle` | — | 708 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[5].instructions` | — | 709 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[6].name` | — | 720★ | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[6].namespace` | — | 721 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[6].ceiling` | — | 722 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[6].agent` | — | 723 | 1073 | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[6].inputs` | — | 724 | 1065 | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[6].reproGate` | — | 725 | 1078 | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[6].minInterval` | — | 727★ | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[6].cooldown` | — | 728 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[6].perRun` | — | 729 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[6].maxPerDay` | — | 730 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[6].maxPerWeek` | — | 731 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[6].maxDelegatedPerDay` | — | 732 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[6].cron` | — | 733 | 1096 | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[6].prompt` | — | 734 | 1103 | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[6].issueTitle` | — | 743 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[6].instructions` | — | 744 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[7].name` | — | 748 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[7].namespace` | — | 749 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[7].ceiling` | — | 750 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[7].perRun` | — | 751 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[7].cooldown` | — | 752 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[7].minInterval` | — | 753 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[7].cron` | — | 754 | 1096 | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[7].prompt` | — | 755 | 1103 | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[7].issueTitle` | — | 766 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[7].instructions` | — | 767 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[8].name` | — | 775★ | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[8].namespace` | — | 776 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[8].ceiling` | — | 777 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[8].minInterval` | — | 778 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[8].cooldown` | — | 779 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[8].perRun` | — | 780 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[8].cron` | — | 781 | 1096 | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[8].prompt` | — | 782 | 1103 | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[8].issueTitle` | — | 783 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.plannerSchedules.[8].instructions` | — | 784 | — | Via `projects/factory/chart/templates/_planner.tpl:6` | — |
| `connector.bindings.homelab` | — | 787 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:55` | — |
| `connector.bindings.homelab.arms` | — | 789★ | — | Via `projects/factory/chart/templates/_autoscaling.tpl:55` | — |
| `connector.bindings.homelab.arms.[0].name` | — | 790 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:55` | — |
| `connector.bindings.homelab.arms.[0].model` | — | 790 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:55` | — |
| `connector.bindings.homelab.arms.[0].reasoningEffort` | — | 790 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:55` | — |
| `connector.bindings.homelab.arms.[0].weight` | — | 790 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:55` | — |
| `connector.bindings.homelab.arms.[1].name` | — | 791 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:55` | — |
| `connector.bindings.homelab.arms.[1].model` | — | 791 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:55` | — |
| `connector.bindings.homelab.arms.[1].reasoningEffort` | — | 791 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:55` | — |
| `connector.bindings.homelab.arms.[1].weight` | — | 791 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:55` | — |
| `connector.bindings.homelab.arms.[2].name` | — | 792 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:55` | — |
| `connector.bindings.homelab.arms.[2].model` | — | 792 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:55` | — |
| `connector.bindings.homelab.arms.[2].reasoningEffort` | — | 792 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:55` | — |
| `connector.bindings.homelab.arms.[2].weight` | — | 792 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:55` | — |
| `connector.bindings.homelab.arms.[3].name` | — | 793 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:55` | — |
| `connector.bindings.homelab.arms.[3].model` | — | 793 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:55` | — |
| `connector.bindings.homelab.arms.[3].reasoningEffort` | — | 793 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:55` | — |
| `connector.bindings.homelab.arms.[3].weight` | — | 793 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:55` | — |
| `connector.bindings.homelab.arms.[4].name` | — | 794 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:55` | — |
| `connector.bindings.homelab.arms.[4].model` | — | 794 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:55` | — |
| `connector.bindings.homelab.arms.[4].reasoningEffort` | — | 794 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:55` | — |
| `connector.bindings.homelab.arms.[4].weight` | — | 794 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:55` | — |
| `connector.bindings.homelab.arms.[5].name` | — | 795 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:55` | — |
| `connector.bindings.homelab.arms.[5].model` | — | 795 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:55` | — |
| `connector.bindings.homelab.arms.[5].reasoningEffort` | — | 795 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:55` | — |
| `connector.bindings.homelab.arms.[5].weight` | — | 795 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:55` | — |
| `connector.bindings.homelab.itsaplanProject` | — | 796 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:55` | — |
| `connector.bindings.homelab.agents` | — | 797 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:55` | `projects/factory/chart/connector_test.py:941` |
| `connector.bindings.homelab.trustedReviewers` | — | 803★ | — | Via `projects/factory/chart/templates/_autoscaling.tpl:55` | `projects/factory/chart/connector_test.py:679` |
| `connector.bindings.homelab.maxReviewRounds` | — | 808★ | — | Via `projects/factory/chart/templates/_autoscaling.tpl:55` | — |
| `connector.bindings.homelab.deferAtReviewCap` | — | 809 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:55` | — |
| `connector.bindings.homelab.maxRebaseRounds` | — | 810 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:55` | `projects/factory/chart/connector_test.py:682` |
| `connector.bindings.homelab.stoppedPRGrace` | — | 811 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:55` | `projects/factory/chart/connector_test.py:683` |
| `connector.bindings.homelab.reviewerCheck` | — | 812 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:55` | — |
| `connector.bindings.homelab.reviewerCheck.name` | — | 813 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:55` | `projects/factory/chart/connector_test.py:680` |
| `connector.bindings.homelab.reviewerCheck.appId` | — | 814 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:55` | `projects/factory/chart/connector_test.py:681` |
| `connector.bindings.homelab.requiredChecks` | — | 820★ | — | Via `projects/factory/chart/templates/_autoscaling.tpl:55` | — |
| `connector.bindings.homelab.requiredChecks.[0].name` | — | 821 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:55` | — |
| `connector.bindings.homelab.requiredChecks.[0].statusCreator` | — | 822 | — | Via `projects/factory/chart/templates/_autoscaling.tpl:55` | — |
| `connector.database.endpoints.[0].matchLabels` | — | 825 | — | Via `projects/factory/chart/templates/broker-network-policy.yaml:78` | — |
| `connector.database.endpoints.[0].matchLabels.k8s:io.kubernetes.pod.namespace` | — | 826 | — | Via `projects/factory/chart/templates/broker-network-policy.yaml:78` | — |
| `connector.database.endpoints.[0].matchLabels.cnpg.io/cluster` | — | 827 | — | Via `projects/factory/chart/templates/broker-network-policy.yaml:78` | — |

### `reviewer`

| Key | C | D | Schema description | Reader | Test assignment |
| --- | --- | --- | --- | --- | --- |
| `reviewer` | 1809★ | 837★ | 623 | `projects/factory/chart/templates/_reviewer.tpl:39` | — |
| `reviewer.githubStateWakeups` | 1810 | 857★ | — | `projects/factory/chart/templates/reviewer-network-policy.yaml:38` | `projects/factory/chart/reviewer_test.py:1919` |
| `reviewer.traceEndpoint` | 1811 | 838 | — | `projects/factory/chart/templates/reviewer-network-policy.yaml:53` | `projects/factory/chart/reviewer_test.py:1875` |
| `reviewer.enabled` | 1812 | 839 | — | `projects/factory/chart/templates/_autoscaling.tpl:281` | `projects/factory/chart/chart_test.py:82` |
| `reviewer.image` | 1814★ | — | — | `projects/factory/chart/templates/_reviewer.tpl:28` | — |
| `reviewer.image.repository` | 1815 | — | — | `projects/factory/chart/templates/_reviewer.tpl:29` | — |
| `reviewer.image.tag` | 1816 | — | — | `projects/factory/chart/templates/_reviewer.tpl:29` | — |
| `reviewer.image.digest` | 1817 | — | — | `projects/factory/chart/templates/_reviewer.tpl:29` | `projects/factory/chart/reviewer_test.py:361` |
| `reviewer.image.pullPolicy` | 1818 | — | — | `projects/factory/chart/templates/reviewer-audit.yaml:61` | — |
| `reviewer.githubApp` | 1819 | — | — | Via `projects/factory/chart/templates/_reviewer.tpl:39` | — |
| `reviewer.githubApp.itemPath` | 1821★ | — | — | `projects/factory/chart/templates/review-broker.yaml:71` | — |
| `reviewer.appId` | 1822 | — | — | `projects/factory/chart/templates/_reviewer.tpl:92` | — |
| `reviewer.checkName` | 1823 | — | — | `projects/factory/chart/templates/_reviewer.tpl:93` | — |
| `reviewer.commentAuthor` | 1828★ | 881★ | — | `projects/factory/chart/templates/_reviewer.tpl:109` | `projects/factory/chart/reviewer_test.py:302` |
| `reviewer.commentContentsWrite` | 1834★ | 860★ | — | `projects/factory/chart/templates/review-broker.yaml:16` | `projects/factory/chart/reviewer_test.py:332` |
| `reviewer.reuseUnchangedTree` | 1840★ | 887★ | — | `projects/factory/chart/templates/_reviewer.tpl:115` | `projects/factory/chart/reviewer_test.py:354` |
| `reviewer.modelChecks` | 1841 | 852★ | — | `projects/factory/chart/templates/_reviewer.tpl:112` | `projects/factory/chart/reviewer_test.py:361` |
| `reviewer.modelVerifierImage` | 1845★ | 853★ | — | `projects/factory/chart/templates/reviewer.yaml:262` | `projects/factory/chart/reviewer_test.py:1061` |
| `reviewer.harnessImage` | 1850★ | 845★ | — | `projects/factory/chart/templates/_reviewer.tpl:80` | `projects/factory/chart/connector_test.py:98` |
| `reviewer.mandolineCallBudget` | 1851 | — | — | `projects/factory/chart/templates/_provenance.tpl:7` | `projects/factory/chart/reviewer_test.py:1059` |
| `reviewer.semgrep` | 1854★ | — | — | `projects/factory/chart/templates/_reviewer.tpl:125` | — |
| `reviewer.arbiter` | 1866★ | 907★ | 694 | `projects/factory/chart/templates/_reviewer.tpl:129` | `projects/factory/chart/arbiter_test.py:73` |
| `reviewer.semgrepTriageEnabled` | 1868★ | — | — | `projects/factory/chart/templates/reviewer-network-policy.yaml:111` | `projects/factory/chart/reviewer_test.py:1804` |
| `reviewer.concurrency` | 1869 | 867★ | — | `projects/factory/chart/templates/_autoscaling.tpl:20` | `projects/factory/chart/autoscaling_test.py:208` |
| `reviewer.enqueueAuthors` | 1870 | — | — | `projects/factory/chart/templates/_reviewer.tpl:58` | — |
| `reviewer.humanApprovers` | 1871 | — | — | `projects/factory/chart/templates/_reviewer.tpl:59` | — |
| `reviewer.bindings` | 1878★ | 911 | — | `projects/factory/chart/templates/_reviewer.tpl:34` | — |
| `reviewer.intervals` | 1885★ | 873★ | — | `projects/factory/chart/templates/_reviewer.tpl:95` | — |
| `reviewer.ruleIds` | 1886 | — | — | `projects/factory/chart/templates/_reviewer.tpl:96` | — |
| `reviewer.metricsPort` | 1888★ | — | — | `projects/factory/chart/templates/_reviewer.tpl:91` | `projects/factory/chart/reviewer_test.py:1733` |
| `reviewer.goalReasons` | 1894★ | 877★ | — | `projects/factory/chart/templates/_helpers.tpl:152` | — |
| `reviewer.goalReasons.enabled` | 1895 | 878 | — | `projects/factory/chart/templates/_helpers.tpl:153` | `projects/factory/chart/connector_test.py:372` |
| `reviewer.goalReasons.port` | 1896 | — | — | `projects/factory/chart/templates/_reviewer.tpl:123` | — |
| `reviewer.goalAudit` | 1908★ | — | — | Via `projects/factory/chart/templates/_reviewer.tpl:39` | — |
| `reviewer.goalAudit.storage` | 1909 | — | — | `projects/factory/chart/templates/_reviewer.tpl:15` | `projects/factory/chart/reviewer_test.py:487` |
| `reviewer.resources` | 1910 | — | — | `projects/factory/chart/templates/reviewer.yaml:222` | — |
| `reviewer.resources.requests` | 1911 | — | — | Via `projects/factory/chart/templates/reviewer.yaml:222` | — |
| `reviewer.resources.requests.cpu` | 1912 | — | — | Via `projects/factory/chart/templates/reviewer.yaml:222` | — |
| `reviewer.resources.requests.memory` | 1913 | — | — | Via `projects/factory/chart/templates/reviewer.yaml:222` | — |
| `reviewer.resources.limits` | 1914 | — | — | Via `projects/factory/chart/templates/reviewer.yaml:222` | — |
| `reviewer.resources.limits.memory` | 1915 | — | — | Via `projects/factory/chart/templates/reviewer.yaml:222` | — |
| `reviewer.intervals.poll` | — | 874 | — | Via `projects/factory/chart/templates/_reviewer.tpl:95` | `projects/factory/chart/reviewer_test.py:622` |
| `reviewer.arbiter.enabled` | — | 908 | — | Via `projects/factory/chart/templates/_reviewer.tpl:129` | `projects/factory/chart/arbiter_test.py:383` |
| `reviewer.arbiter.proposerIssueAuthors` | — | 909 | — | Via `projects/factory/chart/templates/_reviewer.tpl:129` | `projects/factory/chart/arbiter_test.py:392` |
| `reviewer.bindings.homelab` | — | 912 | — | Via `projects/factory/chart/templates/_reviewer.tpl:34` | — |
| `reviewer.bindings.homelab.authorApproved` | — | 915★ | — | Via `projects/factory/chart/templates/_reviewer.tpl:34` | — |
| `reviewer.bindings.homelab.reviewAuthors` | — | 919★ | — | Via `projects/factory/chart/templates/_reviewer.tpl:34` | — |
| `reviewer.bindings.homelab.reviewAfterChecks` | — | 925★ | — | Via `projects/factory/chart/templates/_reviewer.tpl:34` | — |
| `reviewer.bindings.homelab.generatedPaths` | — | 929★ | — | Via `projects/factory/chart/templates/_reviewer.tpl:34` | — |
| `reviewer.bindings.homelab.enqueueAuthors` | — | 940 | — | Via `projects/factory/chart/templates/_reviewer.tpl:34` | `projects/factory/chart/reviewer_test.py:1659` |
| `reviewer.bindings.homelab.requiredChecks` | — | 942★ | — | Via `projects/factory/chart/templates/_reviewer.tpl:34` | `projects/factory/chart/reviewer_test.py:1778` |
| `reviewer.bindings.homelab.requiredChecks.[0].name` | — | 943 | — | Via `projects/factory/chart/templates/_reviewer.tpl:34` | — |
| `reviewer.bindings.homelab.requiredChecks.[0].statusCreator` | — | 944 | — | Via `projects/factory/chart/templates/_reviewer.tpl:34` | — |

### `planner`

| Key | C | D | Schema description | Reader | Test assignment |
| --- | --- | --- | --- | --- | --- |
| `planner` | 1931★ | 1196★ | 596 | — | — |
| `planner.enabled` | 1932 | 1197 | — | `projects/factory/chart/templates/_factory_run.tpl:196` | `projects/factory/chart/chart_test.py:129` |
| `planner.repository` | 1934★ | — | 603 | `projects/factory/chart/templates/_planner.tpl:31` | `projects/factory/chart/planner_test.py:472` |
| `planner.namespace` | 1937★ | — | 608 | `projects/factory/chart/templates/_planner.tpl:42` | `projects/factory/chart/planner_test.py:473` |
| `planner.runTimeout` | 1940★ | — | — | `projects/factory/chart/templates/connector.yaml:177` | `projects/factory/chart/planner_test.py:476` |
| `planner.harnessImage` | 1945★ | 1205★ | 616 | `projects/factory/chart/templates/planner-validate.yaml:39` | `projects/factory/chart/planner_test.py:78` |

### `intsecAudit`

| Key | C | D | Schema description | Reader | Test assignment |
| --- | --- | --- | --- | --- | --- |
| `intsecAudit` | 1963★ | 1152★ | — | `projects/factory/chart/templates/intsec-audit.yaml:17` | — |
| `intsecAudit.enabled` | 1964 | 1153 | — | `projects/factory/chart/templates/_factory_run.tpl:206` | `projects/factory/chart/chart_test.py:94` |
| `intsecAudit.workersAI` | 1970★ | 1154 | 1820 | `projects/factory/chart/templates/intsec-audit.yaml:213` | `projects/factory/chart/intsec_audit_test.py:55` |
| `intsecAudit.namespace` | 1971 | — | — | `projects/factory/chart/templates/_factory_run.tpl:534` | `projects/factory/chart/intsec_audit_test.py:388` |
| `intsecAudit.name` | 1972 | — | — | `projects/factory/chart/templates/intsec-audit.yaml:21` | — |
| `intsecAudit.model` | 1973 | — | — | `projects/factory/chart/templates/intsec-audit.yaml:62` | — |
| `intsecAudit.harnessImage` | 1976★ | 1155★ | — | `projects/factory/chart/templates/intsec-audit.yaml:55` | `projects/factory/chart/intsec_audit_test.py:69` |
| `intsecAudit.schedule` | 1978★ | — | — | `projects/factory/chart/templates/intsec-audit.yaml:407` | — |
| `intsecAudit.runTimeoutSeconds` | 1980★ | — | — | `projects/factory/chart/templates/intsec-audit.yaml:72` | — |
| `intsecAudit.project` | 1982★ | — | — | `projects/factory/chart/templates/intsec-audit.yaml:33` | `projects/factory/chart/intsec_audit_test.py:387` |
| `intsecAudit.label` | 1983 | — | — | `projects/factory/chart/templates/intsec-audit.yaml:385` | — |
| `intsecAudit.repository` | 1984 | — | — | `projects/factory/chart/templates/intsec-audit.yaml:386` | — |
| `intsecAudit.branch` | 1985 | — | — | `projects/factory/chart/templates/intsec-audit.yaml:387` | — |
| `intsecAudit.maxNewIssues` | 1988★ | — | — | `projects/factory/chart/templates/intsec-audit.yaml:392` | — |
| `intsecAudit.diffRoots` | 1990★ | — | — | `projects/factory/chart/templates/intsec-audit.yaml:389` | — |
| `intsecAudit.rotation` | 1993★ | — | — | `projects/factory/chart/templates/intsec-audit.yaml:390` | — |
| `intsecAudit.resources` | 2013★ | — | — | Via `projects/factory/chart/templates/intsec-audit.yaml:17` | — |
| `intsecAudit.resources.cpu` | 2014 | — | — | `projects/factory/chart/templates/intsec-audit.yaml:52` | `projects/factory/chart/intsec_audit_test.py:389` |
| `intsecAudit.resources.memory` | 2015 | — | — | `projects/factory/chart/templates/intsec-audit.yaml:52` | — |
| `intsecAudit.worker` | 2016 | — | — | Via `projects/factory/chart/templates/intsec-audit.yaml:17` | — |
| `intsecAudit.worker.resources` | 2017 | — | — | `projects/factory/chart/templates/intsec-audit.yaml:131` | — |
| `intsecAudit.worker.resources.requests` | 2018 | — | — | Via `projects/factory/chart/templates/intsec-audit.yaml:131` | — |
| `intsecAudit.worker.resources.requests.cpu` | 2020★ | — | — | Via `projects/factory/chart/templates/intsec-audit.yaml:131` | — |
| `intsecAudit.worker.resources.requests.memory` | 2021 | — | — | Via `projects/factory/chart/templates/intsec-audit.yaml:131` | — |
| `intsecAudit.worker.resources.limits` | 2022 | — | — | Via `projects/factory/chart/templates/intsec-audit.yaml:131` | — |
| `intsecAudit.worker.resources.limits.cpu` | 2023 | — | — | Via `projects/factory/chart/templates/intsec-audit.yaml:131` | — |
| `intsecAudit.worker.resources.limits.memory` | 2024 | — | — | Via `projects/factory/chart/templates/intsec-audit.yaml:131` | — |
| `intsecAudit.bashTimeoutMs` | 2027★ | — | — | `projects/factory/chart/templates/intsec-audit.yaml:72` | — |
| `intsecAudit.job` | 2028 | — | — | Via `projects/factory/chart/templates/intsec-audit.yaml:17` | — |
| `intsecAudit.job.resources` | 2029 | — | — | `projects/factory/chart/templates/intsec-audit.yaml:459` | — |
| `intsecAudit.job.resources.requests` | 2030 | — | — | Via `projects/factory/chart/templates/intsec-audit.yaml:459` | — |
| `intsecAudit.job.resources.requests.cpu` | 2031 | — | — | Via `projects/factory/chart/templates/intsec-audit.yaml:459` | — |
| `intsecAudit.job.resources.requests.memory` | 2032 | — | — | Via `projects/factory/chart/templates/intsec-audit.yaml:459` | — |
| `intsecAudit.job.resources.limits` | 2033 | — | — | Via `projects/factory/chart/templates/intsec-audit.yaml:459` | — |
| `intsecAudit.job.resources.limits.memory` | 2034 | — | — | Via `projects/factory/chart/templates/intsec-audit.yaml:459` | — |
| `intsecAudit.systemPrompt` | 2035 | — | — | `projects/factory/chart/templates/intsec-audit.yaml:275` | — |

### `intsecTriage`

| Key | C | D | Schema description | Reader | Test assignment |
| --- | --- | --- | --- | --- | --- |
| `intsecTriage` | 2049★ | 1162★ | — | `projects/factory/chart/templates/_itsaplan.tpl:220` | — |
| `intsecTriage.enabled` | 2050 | 1163 | — | `projects/factory/chart/templates/_factory_run.tpl:211` | `projects/factory/chart/chart_test.py:96` |
| `intsecTriage.name` | 2051 | — | — | `projects/factory/chart/templates/intsec-triage.yaml:28` | `projects/factory/chart/intsec_triage_test.py:338` |
| `intsecTriage.schedule` | 2054★ | — | — | `projects/factory/chart/templates/intsec-triage.yaml:244` | — |
| `intsecTriage.runTimeoutSeconds` | 2056★ | — | — | `projects/factory/chart/templates/intsec-triage.yaml:228` | — |
| `intsecTriage.maxIssues` | 2058★ | — | — | `projects/factory/chart/templates/intsec-triage.yaml:229` | — |
| `intsecTriage.fixProject` | 2060★ | — | — | `projects/factory/chart/templates/intsec-triage.yaml:34` | `projects/factory/chart/intsec_triage_test.py:336` |
| `intsecTriage.assignee` | 2062★ | — | — | `projects/factory/chart/templates/intsec-triage.yaml:224` | — |
| `intsecTriage.dismissLabel` | 2066★ | — | — | `projects/factory/chart/templates/_itsaplan.tpl:76` | `projects/factory/chart/intsec_triage_test.py:305` |
| `intsecTriage.dependabot` | 2071★ | 1166★ | — | Via `projects/factory/chart/templates/_itsaplan.tpl:220` | — |
| `intsecTriage.dependabot.enabled` | 2072 | 1167 | — | `projects/factory/chart/templates/_itsaplan.tpl:221` | `projects/factory/chart/intsec_triage_test.py:393` |
| `intsecTriage.semgrepSecret` | 2076★ | — | — | `projects/factory/chart/templates/intsec-triage.yaml:30` | `projects/factory/chart/intsec_triage_test.py:339` |
| `intsecTriage.semgrepSecretKey` | 2077 | — | — | `projects/factory/chart/templates/intsec-triage.yaml:43` | — |
| `intsecTriage.worker` | 2078 | — | — | Via `projects/factory/chart/templates/_itsaplan.tpl:220` | — |
| `intsecTriage.worker.resources` | 2079 | — | — | `projects/factory/chart/templates/intsec-triage.yaml:85` | — |
| `intsecTriage.worker.resources.requests` | 2080 | — | — | Via `projects/factory/chart/templates/intsec-triage.yaml:85` | — |
| `intsecTriage.worker.resources.requests.cpu` | 2082★ | — | — | Via `projects/factory/chart/templates/intsec-triage.yaml:85` | — |
| `intsecTriage.worker.resources.requests.memory` | 2083 | — | — | Via `projects/factory/chart/templates/intsec-triage.yaml:85` | — |
| `intsecTriage.worker.resources.limits` | 2084 | — | — | Via `projects/factory/chart/templates/intsec-triage.yaml:85` | — |
| `intsecTriage.worker.resources.limits.cpu` | 2085 | — | — | Via `projects/factory/chart/templates/intsec-triage.yaml:85` | — |
| `intsecTriage.worker.resources.limits.memory` | 2086 | — | — | Via `projects/factory/chart/templates/intsec-triage.yaml:85` | — |
| `intsecTriage.job` | 2087 | — | — | Via `projects/factory/chart/templates/_itsaplan.tpl:220` | — |
| `intsecTriage.job.resources` | 2088 | — | — | `projects/factory/chart/templates/intsec-triage.yaml:304` | — |
| `intsecTriage.job.resources.requests` | 2089 | — | — | Via `projects/factory/chart/templates/intsec-triage.yaml:304` | — |
| `intsecTriage.job.resources.requests.cpu` | 2090 | — | — | Via `projects/factory/chart/templates/intsec-triage.yaml:304` | — |
| `intsecTriage.job.resources.requests.memory` | 2091 | — | — | Via `projects/factory/chart/templates/intsec-triage.yaml:304` | — |
| `intsecTriage.job.resources.limits` | 2092 | — | — | Via `projects/factory/chart/templates/intsec-triage.yaml:304` | — |
| `intsecTriage.job.resources.limits.memory` | 2093 | — | — | Via `projects/factory/chart/templates/intsec-triage.yaml:304` | — |
| `intsecTriage.systemPrompt` | 2094 | — | — | `projects/factory/chart/templates/intsec-triage.yaml:147` | — |

### `fable`

| Key | C | D | Schema description | Reader | Test assignment |
| --- | --- | --- | --- | --- | --- |
| `fable` | 2113★ | 1176★ | 1708 | `projects/factory/chart/templates/fable.yaml:8` | — |
| `fable.enabled` | 2114 | 1177 | — | `projects/factory/chart/templates/_factory_run.tpl:216` | `projects/factory/chart/arbiter_test.py:68` |
| `fable.model` | 2115 | — | 1716 | `projects/factory/chart/templates/arbiter.yaml:11` | `projects/factory/chart/arbiter_test.py:255` |
| `fable.harnessImage` | 2118★ | 1179★ | 1721 | Via `projects/factory/chart/templates/fable.yaml:8` | `projects/factory/chart/fable_test.py:99` |
| `fable.workersAI` | 2123★ | 1178 | 1726 | Via `projects/factory/chart/templates/fable.yaml:8` | `projects/factory/chart/fable_test.py:65` |
| `fable.worker` | 2126★ | — | — | Via `projects/factory/chart/templates/fable.yaml:8` | — |
| `fable.worker.resources` | 2127 | — | — | Via `projects/factory/chart/templates/fable.yaml:8` | — |
| `fable.worker.resources.requests` | 2128 | — | — | Via `projects/factory/chart/templates/fable.yaml:8` | — |
| `fable.worker.resources.requests.cpu` | 2129 | — | — | Via `projects/factory/chart/templates/fable.yaml:8` | — |
| `fable.worker.resources.requests.memory` | 2130 | — | — | Via `projects/factory/chart/templates/fable.yaml:8` | — |
| `fable.worker.resources.limits` | 2131 | — | — | Via `projects/factory/chart/templates/fable.yaml:8` | — |
| `fable.worker.resources.limits.cpu` | 2132 | — | — | Via `projects/factory/chart/templates/fable.yaml:8` | — |
| `fable.worker.resources.limits.memory` | 2133 | — | — | Via `projects/factory/chart/templates/fable.yaml:8` | — |
| `fable.systemPrompt` | 2134 | — | — | Via `projects/factory/chart/templates/fable.yaml:8` | — |

### `arbiter`

| Key | C | D | Schema description | Reader | Test assignment |
| --- | --- | --- | --- | --- | --- |
| `arbiter` | 2163★ | 1188★ | 1751 | `projects/factory/chart/templates/arbiter.yaml:9` | — |
| `arbiter.enabled` | 2164 | 1189 | — | `projects/factory/chart/templates/_factory_run.tpl:221` | `projects/factory/chart/arbiter_test.py:70` |
| `arbiter.model` | 2165 | — | 1759 | `projects/factory/chart/templates/arbiter.yaml:11` | `projects/factory/chart/arbiter_test.py:95` |
| `arbiter.effort` | 2168★ | — | 1764 | Via `projects/factory/chart/templates/arbiter.yaml:9` | `projects/factory/chart/arbiter_test.py:279` |
| `arbiter.harnessImage` | 2170★ | 1190★ | 1768 | Via `projects/factory/chart/templates/arbiter.yaml:9` | `projects/factory/chart/arbiter_test.py:93` |
| `arbiter.workersAI` | 2172★ | 1191 | 1773 | Via `projects/factory/chart/templates/arbiter.yaml:9` | `projects/factory/chart/arbiter_test.py:73` |
| `arbiter.worker` | 2173 | — | — | Via `projects/factory/chart/templates/arbiter.yaml:9` | — |
| `arbiter.worker.replicas` | 2178★ | — | 1781 | Via `projects/factory/chart/templates/arbiter.yaml:9` | `projects/factory/chart/arbiter_test.py:293` |
| `arbiter.worker.resources` | 2179 | — | — | Via `projects/factory/chart/templates/arbiter.yaml:9` | — |
| `arbiter.worker.resources.requests` | 2180 | — | — | Via `projects/factory/chart/templates/arbiter.yaml:9` | — |
| `arbiter.worker.resources.requests.cpu` | 2181 | — | — | Via `projects/factory/chart/templates/arbiter.yaml:9` | — |
| `arbiter.worker.resources.requests.memory` | 2182 | — | — | Via `projects/factory/chart/templates/arbiter.yaml:9` | — |
| `arbiter.worker.resources.limits` | 2183 | — | — | Via `projects/factory/chart/templates/arbiter.yaml:9` | — |
| `arbiter.worker.resources.limits.cpu` | 2184 | — | — | Via `projects/factory/chart/templates/arbiter.yaml:9` | — |
| `arbiter.worker.resources.limits.memory` | 2185 | — | — | Via `projects/factory/chart/templates/arbiter.yaml:9` | — |
| `arbiter.systemPrompt` | 2186 | — | — | Via `projects/factory/chart/templates/arbiter.yaml:9` | — |

### `observe`

| Key | C | D | Schema description | Reader | Test assignment |
| --- | --- | --- | --- | --- | --- |
| `observe` | 2215★ | 1110★ | — | `projects/factory/chart/templates/_factory_run.tpl:246` | — |
| `observe.traces` | 2216 | — | — | Via `projects/factory/chart/templates/_factory_run.tpl:246` | — |
| `observe.traces.enabled` | 2217 | — | — | `projects/factory/chart/templates/_factory_run.tpl:375` | `projects/factory/chart/chart_test.py:4688` |
| `observe.enabled` | 2218 | 1113 | — | `projects/factory/chart/templates/_binding.tpl:5` | `projects/factory/chart/chart_test.py:3812` |
| `observe.prometheusNamespace` | 2221★ | — | — | `projects/factory/chart/templates/observe.yaml:267` | — |
| `observe.tools` | 2225★ | — | — | `projects/factory/chart/templates/_factory_run.tpl:375` | — |
| `observe.sql` | 2235★ | — | — | `projects/factory/chart/templates/observe.yaml:62` | — |
| `observe.sql.host` | 2236 | — | — | Via `projects/factory/chart/templates/observe.yaml:62` | — |
| `observe.sql.databases` | 2237 | — | — | Via `projects/factory/chart/templates/observe.yaml:62` | `projects/factory/chart/chart_test.py:4083` |
| `observe.factoryAgents` | 2245★ | — | — | `projects/factory/chart/templates/_factory_sql.tpl:12` | — |
| `observe.factoryAgents.enabled` | 2246 | — | — | Via `projects/factory/chart/templates/_factory_sql.tpl:12` | `projects/factory/chart/chart_test.py:3823` |
| `observe.buildbuddy` | 2250★ | 1115★ | — | `projects/factory/chart/templates/_binding.tpl:59` | — |
| `observe.buildbuddy.enabled` | 2251 | 1116 | — | Via `projects/factory/chart/templates/_binding.tpl:59` | `projects/factory/chart/chart_test.py:122` |
| `observe.argocdNamespace` | 2252 | — | — | `projects/factory/chart/templates/observe.yaml:48` | — |
| `observe.namespaces` | 2256★ | — | — | `projects/factory/chart/templates/observe.yaml:48` | `projects/factory/chart/chart_test.py:4101` |
| `observe.resources` | 2270 | — | — | `projects/factory/chart/templates/observe.yaml:339` | — |
| `observe.resources.requests` | 2271 | — | — | Via `projects/factory/chart/templates/observe.yaml:339` | — |
| `observe.resources.requests.cpu` | 2272 | — | — | Via `projects/factory/chart/templates/observe.yaml:339` | — |
| `observe.resources.requests.memory` | 2273 | — | — | Via `projects/factory/chart/templates/observe.yaml:339` | — |
| `observe.resources.limits` | 2274 | — | — | Via `projects/factory/chart/templates/observe.yaml:339` | — |
| `observe.resources.limits.memory` | 2275 | — | — | Via `projects/factory/chart/templates/observe.yaml:339` | — |
| `observe.prompt` | 2277★ | — | — | `projects/factory/chart/templates/discord-server-agents.yaml:383` | — |
| `observe.repositoryReads` | — | 1111 | — | `projects/factory/chart/templates/_binding.tpl:5` | — |
| `observe.repositoryReads.homelab` | — | 1112 | — | Via `projects/factory/chart/templates/_binding.tpl:5` | `projects/factory/chart/chart_test.py:124` |

### `providers`

| Key | C | D | Schema description | Reader | Test assignment |
| --- | --- | --- | --- | --- | --- |
| `providers` | 2309★ | — | — | `projects/factory/chart/templates/validate.yaml:12` | — |

### `ciKick`

| Key | C | D | Schema description | Reader | Test assignment |
| --- | --- | --- | --- | --- | --- |
| `ciKick` | 2322★ | 1120★ | — | — | — |
| `ciKick.enabled` | 2323 | 1121 | — | `projects/factory/chart/templates/ci-kick.yaml:7` | `projects/factory/chart/ci_kick_test.py:194` |
| `ciKick.schedule` | 2324 | — | — | `projects/factory/chart/templates/ci-kick.yaml:44` | — |
| `ciKick.repo` | 2325 | — | — | `projects/factory/chart/templates/ci-kick.yaml:71` | — |
| `ciKick.action` | 2326 | — | — | `projects/factory/chart/templates/ci-kick.yaml:73` | — |
| `ciKick.statusCreator` | 2327 | — | — | `projects/factory/chart/templates/ci-kick.yaml:75` | — |
| `ciKick.quietMinutes` | 2328 | — | — | `projects/factory/chart/templates/ci-kick.yaml:77` | — |
| `ciKick.maxAgeHours` | 2329 | — | — | `projects/factory/chart/templates/ci-kick.yaml:79` | — |
| `ciKick.maxKicks` | 2330 | — | — | `projects/factory/chart/templates/ci-kick.yaml:81` | — |
| `ciKick.dryRun` | 2331 | — | — | `projects/factory/chart/templates/ci-kick.yaml:83` | — |

### `semgrepSync`

| Key | C | D | Schema description | Reader | Test assignment |
| --- | --- | --- | --- | --- | --- |
| `semgrepSync` | 2335★ | 1123 | — | — | — |
| `semgrepSync.enabled` | 2336 | 1124 | — | `projects/factory/chart/templates/_itsaplan.tpl:68` | `projects/factory/chart/itsaplan_test.py:251` |
| `semgrepSync.deployment` | 2338★ | — | — | `projects/factory/chart/templates/intsec-triage.yaml:227` | — |
| `semgrepSync.dependabot` | 2348★ | 1128★ | — | `projects/factory/chart/templates/_itsaplan.tpl:230` | — |
| `semgrepSync.dependabot.enabled` | 2349 | 1129 | — | `projects/factory/chart/templates/_itsaplan.tpl:231` | `projects/factory/chart/intsec_triage_test.py:438` |
| `semgrepSync.dependabot.appId` | 2351★ | 1130 | — | `projects/factory/chart/templates/_itsaplan.tpl:231` | `projects/factory/chart/itsaplan_test.py:1355` |
| `semgrepSync.dependabot.installationId` | 2352 | 1131 | — | `projects/factory/chart/templates/_itsaplan.tpl:231` | `projects/factory/chart/itsaplan_test.py:1356` |

### `runbookRevert`

| Key | C | D | Schema description | Reader | Test assignment |
| --- | --- | --- | --- | --- | --- |
| `runbookRevert` | 2354 | 1134★ | — | — | — |
| `runbookRevert.enabled` | 2355 | 1135 | — | `projects/factory/chart/templates/connector-network-policy.yaml:54` | `projects/factory/chart/admission/worker_name_test.py:24` |
| `runbookRevert.heal` | 2359★ | — | — | `projects/factory/chart/templates/_runbook.tpl:16` | — |

### `githubReceiver`

| Key | C | D | Schema description | Reader | Test assignment |
| --- | --- | --- | --- | --- | --- |
| `githubReceiver` | 2361 | 1210★ | — | `projects/factory/chart/templates/github-receiver.yaml:2` | — |
| `githubReceiver.enabled` | 2362 | 1211 | — | `projects/factory/chart/templates/github-receiver.yaml:1` | `projects/factory/chart/chart_test.py:4365` |
| `githubReceiver.image` | 2363 | — | — | Via `projects/factory/chart/templates/github-receiver.yaml:2` | — |
| `githubReceiver.image.repository` | 2364 | — | — | `projects/factory/chart/templates/github-receiver.yaml:42` | — |
| `githubReceiver.image.tag` | 2365 | — | — | `projects/factory/chart/templates/github-receiver.yaml:42` | — |
| `githubReceiver.image.digest` | 2366 | — | — | `projects/factory/chart/templates/github-receiver.yaml:43` | `projects/factory/chart/chart_test.py:4368` |
| `githubReceiver.repositoryIds` | 2367 | 1212 | — | `projects/factory/chart/templates/github-receiver.yaml:3` | — |
| `githubReceiver.webhookItem` | 2371★ | 1213 | — | `projects/factory/chart/templates/github-receiver.yaml:12` | `projects/factory/chart/chart_test.py:4366` |

### `coderExplorer`

| Key | C | D | Schema description | Reader | Test assignment |
| --- | --- | --- | --- | --- | --- |
| `coderExplorer` | 2373 | — | — | — | — |
| `coderExplorer.enabled` | 2374 | — | — | `projects/factory/chart/templates/_binding.tpl:241` | `projects/factory/chart/chart_test.py:4606` |
| `coderExplorer.url` | 2375 | — | — | `projects/factory/chart/templates/_binding.tpl:243` | `projects/factory/chart/chart_test.py:4606` |

### `grimoireFeedback`

| Key | C | D | Schema description | Reader | Test assignment |
| --- | --- | --- | --- | --- | --- |
| `grimoireFeedback` | 2382★ | 1220★ | — | `projects/factory/chart/templates/_itsaplan.tpl:90` | — |
| `grimoireFeedback.enabled` | 2383 | 1221 | — | `projects/factory/chart/templates/_itsaplan.tpl:89` | `projects/factory/chart/itsaplan_test.py:1004` |
| `grimoireFeedback.namespace` | 2384 | — | — | `projects/factory/chart/templates/_itsaplan.tpl:91` | — |
| `grimoireFeedback.secret` | 2385 | — | — | `projects/factory/chart/templates/_itsaplan.tpl:91` | — |
| `grimoireFeedback.serviceAccount` | 2387★ | — | — | `projects/factory/chart/templates/itsaplan-network-policy.yaml:55` | — |

### `tlaChecks`

| Key | C | D | Schema description | Reader | Test assignment |
| --- | --- | --- | --- | --- | --- |
| `tlaChecks` | 2389 | 1223 | — | `projects/factory/chart/templates/tla-checks.yaml:2` | — |
| `tlaChecks.enabled` | 2390 | 1224 | — | `projects/factory/chart/templates/_itsaplan.tpl:85` | `projects/factory/chart/itsaplan_test.py:1083` |
| `tlaChecks.hourly` | 2391 | — | — | Via `projects/factory/chart/templates/tla-checks.yaml:2` | — |
| `tlaChecks.daily` | 2392 | — | — | Via `projects/factory/chart/templates/tla-checks.yaml:2` | — |
| `tlaChecks.memory` | 2393 | — | — | `projects/factory/chart/templates/tla-checks.yaml:57` | — |
| `tlaChecks.dailyMemory` | 2397★ | — | — | `projects/factory/chart/templates/tla-checks.yaml:57` | — |
| `tlaChecks.dailySeeds` | 2398 | — | — | `projects/factory/chart/templates/tla-checks.yaml:60` | — |
| `tlaChecks.image` | 2399 | — | — | `projects/factory/chart/templates/tla-checks.yaml:50` | — |
| `tlaChecks.trackerSecret` | 2403★ | — | — | `projects/factory/chart/templates/tla-checks.yaml:82` | — |
| `tlaChecks.seedFailure` | 2406★ | — | — | `projects/factory/chart/templates/tla-checks.yaml:61` | — |
| `tlaChecks.metricsURL` | 2408★ | — | — | `projects/factory/chart/templates/tla-checks.yaml:78` | — |
| `tlaChecks.fetchHosts` | 2409 | — | — | `projects/factory/chart/templates/tla-checks.yaml:121` | — |

### `homelabGitToken`

| Key | C | D | Schema description | Reader | Test assignment |
| --- | --- | --- | --- | --- | --- |
| `homelabGitToken` | 2436★ | — | — | — | — |
| `homelabGitToken.enabled` | 2437 | — | — | `projects/factory/chart/templates/dependabot-token.yaml:179` | `projects/factory/chart/chart_test.py:4636` |
| `homelabGitToken.injectable` | 2438 | — | — | `projects/factory/chart/templates/homelab-git-token.yaml:145` | `projects/factory/chart/chart_test.py:4633` |

### `factoryRun`

| Key | C | D | Schema description | Reader | Test assignment |
| --- | --- | --- | --- | --- | --- |
| `factoryRun` | 2447★ | 1232★ | 1826 | `projects/factory/chart/templates/_factory_run.tpl:139` | — |
| `factoryRun.enabled` | 2448 | 1234 | — | `projects/factory/chart/templates/_factory_run.tpl:161` | `projects/factory/chart/arbiter_test.py:74` |
| `factoryRun.image` | 2451★ | — | — | `projects/factory/chart/templates/_factory_run.tpl:11` | — |
| `factoryRun.image.repository` | 2452 | — | — | `projects/factory/chart/templates/_factory_run.tpl:12` | — |
| `factoryRun.image.tag` | 2453 | — | — | `projects/factory/chart/templates/_factory_run.tpl:12` | — |
| `factoryRun.image.digest` | 2454 | — | — | `projects/factory/chart/templates/_factory_run.tpl:12` | — |
| `factoryRun.image.pullPolicy` | 2455 | — | — | `projects/factory/chart/templates/factory-run.yaml:168` | — |
| `factoryRun.audience` | 2457★ | — | — | `projects/factory/chart/templates/_factory_run.tpl:27` | — |
| `factoryRun.atespace` | 2459★ | — | — | `projects/factory/chart/templates/factory-run.yaml:26` | — |
| `factoryRun.template` | 2460 | 1235 | — | `projects/factory/chart/templates/factory-run.yaml:181` | — |
| `factoryRun.apiEndpoint` | 2462★ | — | — | `projects/factory/chart/templates/factory-run.yaml:173` | — |
| `factoryRun.apiServerName` | 2463 | — | — | `projects/factory/chart/templates/factory-run.yaml:174` | — |
| `factoryRun.apiTokenAudience` | 2464 | — | — | `projects/factory/chart/templates/factory-run.yaml:244` | — |
| `factoryRun.routerURL` | 2466★ | — | — | `projects/factory/chart/templates/factory-run.yaml:176` | — |
| `factoryRun.routerServerName` | 2467 | — | — | `projects/factory/chart/templates/factory-run.yaml:177` | — |
| `factoryRun.otlpEndpoint` | 2469★ | 1233 | — | `projects/factory/chart/templates/factory-run.yaml:198` | — |
| `factoryRun.runTimeout` | 2470 | — | — | `projects/factory/chart/templates/factory-run.yaml:182` | — |
| `factoryRun.callTimeout` | 2471 | — | — | `projects/factory/chart/templates/factory-run.yaml:183` | — |
| `factoryRun.discoverTTL` | 2472 | — | — | `projects/factory/chart/templates/factory-run.yaml:184` | — |
| `factoryRun.prometheusNamespace` | 2474★ | — | — | `projects/factory/chart/templates/factory-run.yaml:322` | — |
| `factoryRun.resources` | 2475 | — | — | `projects/factory/chart/templates/factory-run.yaml:220` | — |
| `factoryRun.resources.requests` | 2476 | — | — | Via `projects/factory/chart/templates/factory-run.yaml:220` | — |
| `factoryRun.resources.requests.cpu` | 2477 | — | — | Via `projects/factory/chart/templates/factory-run.yaml:220` | — |
| `factoryRun.resources.requests.memory` | 2478 | — | — | Via `projects/factory/chart/templates/factory-run.yaml:220` | — |
| `factoryRun.resources.limits` | 2479 | — | — | Via `projects/factory/chart/templates/factory-run.yaml:220` | — |
| `factoryRun.resources.limits.memory` | 2480 | — | — | Via `projects/factory/chart/templates/factory-run.yaml:220` | — |
| `factoryRun.callers` | 2485★ | 1238 | — | `projects/factory/chart/templates/_factory_run.tpl:160` | — |
| `factoryRun.callers.discordServerAgents` | 2489★ | 1239 | — | `projects/factory/chart/templates/_factory_run.tpl:161` | — |
| `factoryRun.callers.discordExplorer` | 2492★ | 1242 | — | `projects/factory/chart/templates/_factory_run.tpl:166` | `projects/factory/chart/chart_test.py:5118` |
| `factoryRun.callers.discordOperator` | 2496★ | 1243 | — | `projects/factory/chart/templates/_factory_run.tpl:171` | `projects/factory/chart/chart_test.py:5119` |
| `factoryRun.callers.coders` | 2498★ | — | — | `projects/factory/chart/templates/_factory_run.tpl:178` | `projects/factory/chart/binding_credentials_test.py:133` |
| `factoryRun.callers.coderArms` | 2502★ | 1244 | — | `projects/factory/chart/templates/_factory_run.tpl:177` | — |
| `factoryRun.callers.reviewers` | 2505★ | 1246 | — | `projects/factory/chart/templates/_factory_run.tpl:191` | `projects/factory/chart/binding_credentials_test.py:135` |
| `factoryRun.callers.planner` | 2507★ | 1248 | — | `projects/factory/chart/templates/_factory_run.tpl:196` | `projects/factory/chart/binding_credentials_test.py:137` |
| `factoryRun.callers.memoryAudit` | 2509★ | 1249 | — | `projects/factory/chart/templates/_factory_run.tpl:201` | `projects/factory/chart/chart_test.py:5123` |
| `factoryRun.callers.intsecAudit` | 2511★ | 1250 | — | `projects/factory/chart/templates/_factory_run.tpl:206` | `projects/factory/chart/chart_test.py:5124` |
| `factoryRun.callers.intsecTriage` | 2513★ | 1251 | — | `projects/factory/chart/templates/_factory_run.tpl:211` | `projects/factory/chart/chart_test.py:5125` |
| `factoryRun.callers.fable` | 2515★ | 1252 | — | `projects/factory/chart/templates/_factory_run.tpl:216` | `projects/factory/chart/chart_test.py:5126` |
| `factoryRun.callers.arbiter` | 2517★ | 1253 | — | `projects/factory/chart/templates/_factory_run.tpl:221` | `projects/factory/chart/chart_test.py:5127` |
| `factoryRun.catalog` | 2521★ | — | — | `projects/factory/chart/templates/_factory_run.tpl:549` | — |
| `factoryRun.hideDirectMCP` | 2526★ | 1236 | — | `projects/factory/chart/templates/_binding.tpl:329` | `projects/factory/chart/chart_test.py:4274` |
| `factoryRun.excludeStaticSecretEndpoints` | 2530★ | 1237 | — | `projects/factory/chart/templates/_factory_run.tpl:347` | — |
| `factoryRun.prompt` | 2532★ | — | — | `projects/factory/chart/templates/_factory_run.tpl:148` | — |
| `factoryRun.workersAiPrompt` | 2544★ | — | — | `projects/factory/chart/templates/_factory_run.tpl:154` | — |
| `factoryRun.browserPrompt` | 2555★ | — | — | `projects/factory/chart/templates/_factory_run.tpl:150` | — |
| `factoryRun.callers.discordServerAgents.homelab` | — | 1240 | — | Via `projects/factory/chart/templates/_factory_run.tpl:161` | `projects/factory/chart/chart_test.py:4762` |
| `factoryRun.callers.discordServerAgents.unsafe` | — | 1241 | — | Via `projects/factory/chart/templates/_factory_run.tpl:161` | `projects/factory/chart/chart_test.py:4763` |
| `factoryRun.callers.coderArms.homelab` | — | 1245 | — | Via `projects/factory/chart/templates/_factory_run.tpl:177` | `projects/factory/chart/chart_test.py:5334` |
