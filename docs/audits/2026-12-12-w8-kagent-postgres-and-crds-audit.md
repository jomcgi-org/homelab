# Kagent schemas and PostgreSQL durability

## Schema inventory

All eight definitions serve and store namespaced api.kagent.dev/v1alpha3 objects. The source spans below cover identity, admission and version flags. The parity test checks the complete filename set and bytes against the packaged chart, with a digest exception for Harness. Its separate structural assertions cover selected fork fields and CEL rules. See `projects/factory/chart/chart_test.py:185-247`.

- Agent caps egress references at 16 and selects exactly one inline or referenced template. Inline tools distinguish MCP and sub-agent references. `projects/factory/chart/crds/api.kagent.dev_agents.yaml:17-28,55-84,431-440,485-534,635-638`.

- AgentTemplate bounds source and tool lists, constrains source paths and disallows ambiguous prompt and output schema sources. `projects/factory/chart/crds/api.kagent.dev_agenttemplates.yaml:17-25,174-184,286-297,318-436,441-443`.

- EgressPolicy requires 1–64 destinations, restricts headers and credential sources and forbids wildcard authenticated origins. `projects/factory/chart/crds/api.kagent.dev_egresspolicies.yaml:17-21,77-100,137-164,174-175`.

- Harness selects one runtime adapter. BYO needs a command and image, Hermes needs an image, and idle suspension is bounded at one hour. `projects/factory/chart/crds/api.kagent.dev_harnesses.yaml:17-25,179-188,339-375,379-381`.

- ModelConfig binds provider-specific options to the selected provider and restricts mixing actor JWT, passthrough and API-key credentials. `projects/factory/chart/crds/api.kagent.dev_modelconfigs.yaml:19-30,647-661,712-754,825-828`.

- ModelProviderConfig constrains discovery to OpenAI, validates endpoint form and constrains secret references and authentication alternatives. `projects/factory/chart/crds/api.kagent.dev_modelproviderconfigs.yaml:19-39,97-108,248-286,363-366`.

- RemoteMCPServer bounds headers, requires positive timeouts and restricts TLS and authorization combinations. `projects/factory/chart/crds/api.kagent.dev_remotemcpservers.yaml:19-33,203-235,260-280,360-363`.

- SandboxTemplate requires substrate and workload, a named worker pool and a SHA-256 image reference. `projects/factory/chart/crds/api.kagent.dev_sandboxtemplates.yaml:17-28,136-157,234-237`.

## Install, upgrade and removal

The factory Application skips native CRDs. In install mode a temporary hook applies the files server-side with forced field ownership. Its role scopes get and patch by name and grants create on CRDs. Removing the hook leaves definitions and instances behind. Existing mode expects the APIs to be provided independently. Render tests compare the eight names across manifests, hook payload and RBAC. See `projects/factory/deploy/application.yaml:28-32`, `projects/factory/chart/templates/crd-hook.yaml:1-64,116-145` and `projects/factory/chart/chart_test.py:250-265,643-647`.

## Database inventory and boundaries

- The root package exports the invariant and deployment inputs. Kustomize installs both Applications. Each protects its own deletion while enabling child prune and self-heal. The database app ignores selected credential fields. The client app ignores all Secret data in its destination. `projects/factory/kagent-postgres/BUILD:1-13` and `projects/factory/kagent-postgres/kustomization.yaml:1-6` and `projects/factory/kagent-postgres/application.yaml:13-57` and `projects/factory/kagent-postgres/application-kagent.yaml:10-37`.

- The resource bundle includes network policy, setup and cluster, and generates the script ConfigMap before the Jobs. The separate client bundle retains both URL Secrets and grants the setup identity get/update on those two names. `projects/factory/kagent-postgres/resources/kustomization.yaml:6-19` and `projects/factory/kagent-postgres/kagent/kustomization.yaml:1-5` and `projects/factory/kagent-postgres/kagent/secrets.yaml:7-48`.

- Fresh install requires the CNPG APIs, two schedulable hostnames, local-path provisioning and Garage. Two instances each request 5Gi (10Gi aggregate claim capacity). Node-local replicas protect against a single host loss only while the peer is usable. RAM requests and limits are separate from disk sizing. WAL compression and 15-minute checkpoints reduce expected archive volume. The dated workload estimates are comments, with current free space, growth and WAL backlog unverified. `projects/factory/kagent-postgres/resources/cluster.yaml:10-37,56-78`.

- Garage bootstrap targets the bucket and credential Secret. Wave −2 retains four credential Secrets and limits Garage writes to the archive Secret. Wave −1 has a 30-minute deadline, prepares missing login passwords and waits for just one S3 key. A partial or empty value can pass although CNPG references three keys. PostSync needs both pool identities, client Secret RBAC and the database, then runs owner SQL in one transaction over required TLS. `projects/factory/kagent-postgres/resources/setup.yaml:3-119,121-190,223-251` and `projects/factory/kagent-postgres/resources/secret_init.py:73-97,104-179` and `projects/factory/kagent-postgres/resources/cluster.yaml:99-113` and `projects/home-cluster/platform/garage/resources/garage_init.py:59-73`.

- Cluster traffic includes PostgreSQL, operator endpoints, API access and Garage TCP 3900. Setup has API and database egress, while the waiter targets the API. These selectors and ports do not verify working credentials or archive delivery. `projects/factory/kagent-postgres/resources/network-policy.yaml:5-113` and `projects/factory/kagent-postgres/resources/cluster.yaml:93-113`.

- KAGENT-PG-1 maps disabled superuser access and CNPG role provisioning to a manifest test. The test checks group membership, non-inheritance, password Secret names and database/schema ownership. BUILD wires the fixtures and exports inputs to integration and platform tests. `projects/factory/kagent-postgres/INVARIANTS.yaml:1-8` and `projects/factory/kagent-postgres/resources/setup_test.py:8-41` and `projects/factory/kagent-postgres/resources/BUILD:7-52` and `projects/factory/kagent-postgres/resources/cluster.yaml:37-55,115-132`.

- Setup grants application privileges and exposes filtered metrics through functions with fixed search paths. SQL fixtures exercise empty and populated tables, principal filtering and denial of pending_claims to an unrelated role. These exercise query semantics independently of a recovery. `projects/factory/kagent-postgres/resources/setup.psql:1-35,75-101` and `projects/factory/kagent-postgres/resources/claims_test.sql:1-26,29-74` and `projects/factory/kagent-postgres/resources/cluster.yaml:148-174`.

- Argo prune/delete guards protect Cluster and Database, with database reclaim set to retain. The daily 02:30 schedule starts immediately and sets Backup ownership to the schedule. Removing the schedule can therefore stop future bases and garbage-collect owned Backup objects even while the Cluster survives. Archive objects have a separate one-day Barman policy. Reverting manifests does not undo database grants, rotate retained passwords or clean an old archive prefix. `projects/factory/kagent-postgres/resources/cluster.yaml:15-20,85-113,115-146` and `projects/factory/kagent-postgres/resources/setup.psql:1-30,99-101` and `projects/home-cluster/README.md:915-948`.

## Prioritized remediation and acceptance checks

- P0 — Prove recoverability. Restore an isolated cluster from the designated prefix and replay WAL to a timestamp between two committed markers. Verify only the earlier marker is visible. Repeat using independently stored backups before relying on longer off-site retention. The oldest-point alert tests excess age and cannot establish a successful replay. `projects/factory/kagent-postgres/resources/cluster.yaml:85-113,135-146` and `projects/home-cluster/platform/prometheus/resources/rules/home-cluster/cnpg-backups.yml:25-40`.

- P1 — Quantify disk margin on each host during archive interruption, catch-up and replica rebuild. Record baseline free bytes, peak retained WAL and time to exhaustion. Require sufficient margin for the documented intervention interval before accepting 5Gi. `projects/factory/kagent-postgres/resources/cluster.yaml:56-78` and `projects/factory/kagent-postgres/resources/setup_test.py:8-41`.

- P1 — Test prune and bootstrap in disposable namespaces. Remove the schedule and then the parent from desired state separately. Assert Cluster, Database, credentials and seeded rows survive, record Backup ownership effects, and require a fresh successful backup after reinstating the schedule. Exercise each missing or empty archive credential and require the waiter to stay blocked until all three are populated. `projects/factory/kagent-postgres/resources/cluster.yaml:100-146` and `projects/factory/kagent-postgres/resources/secret_init.py:167-179` and `projects/factory/kagent-postgres/application.yaml:13-22,50-57`.

- P2 — Exercise API admission across upgrade and rollback. Seed one valid object per kind, apply the new definitions, read and update each object and repeat with the prior schemas. Submit an invalid fixture for each boundary in the inventory and require field-specific rejection. Byte parity and hook render checks alone never submit those objects to an API server. `projects/factory/chart/chart_test.py:195-247,250-265` and `projects/factory/chart/templates/crd-hook.yaml:137-145`.
