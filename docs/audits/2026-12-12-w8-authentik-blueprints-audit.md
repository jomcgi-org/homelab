# Authentik blueprint and recovery audit

_The file links of this audit point to the code of its date. To follow them, open the audit [at commit `5df86f1f1f`](https://github.com/jomcgi-org/homelab/blob/5df86f1f1f714ddca46d3d18a16f3e0102df0f7e/docs/audits/2026-12-12-w8-authentik-blueprints-audit.md)._

Source revision `15cab9f2d9594bd45b32e8f6a668b368f22cd896`. Evidence below describes repository configuration and test coverage. Live provider state, administrator access and restore readiness were not verified.

## Boundaries and follow-ups

- **P1 · Reconcile first-run instructions.** The chart guide expects pre-seeded bootstrap fields. The factory initializer generates signing and client keys, while the factory guide directs an operator to set the initial password over a port-forward. Label the instructions by deployment. Verify on an empty factory database that local setup completes, a second session can authenticate with MFA, and the public admin and setup paths return 403. [projects/home-cluster/platform/authentik/chart/README.md:15-42](../../projects/home-cluster/platform/authentik/chart/README.md#L15-L42) · [projects/home-cluster/platform/authentik/resources/secret_init.py:29-38](../../projects/home-cluster/platform/authentik/resources/secret_init.py#L29-L38) · [projects/home-cluster/README.md:493-506](../../projects/home-cluster/README.md#L493-L506) · [projects/home-cluster/platform/edge/chart/templates/authentik-route.yaml:20-67](../../projects/home-cluster/platform/edge/chart/templates/authentik-route.yaml#L20-L67)

- **P1 · Exercise recovery with the original signing and client keys.** Database backups and credential preservation are separate dependencies. The backup tests assert the rendered cluster and archive settings. Run an isolated restore with preserved secrets and verify local admin login and a fresh client authorization. Record the result without secret values. [projects/home-cluster/platform/authentik/chart/values-factory.yaml:9-14](../../projects/home-cluster/platform/authentik/chart/values-factory.yaml#L9-L14) · [projects/home-cluster/platform/authentik/chart/cnpg_backup_test.py:39-90](../../projects/home-cluster/platform/authentik/chart/cnpg_backup_test.py#L39-L90) · [projects/home-cluster/README.md:919-928](../../projects/home-cluster/README.md#L919-L928)

- **P2 · Pin factory outpost behavior in a render test.** Envoy handles OIDC. Factory disables discovery and managed service-account creation. Assert the worker environment, account selection and absence of outpost management role bindings in the merged release. Flip each value independently and require the check to fail. [projects/home-cluster/platform/authentik/chart/values-factory.yaml:3-7](../../projects/home-cluster/platform/authentik/chart/values-factory.yaml#L3-L7) · [projects/home-cluster/platform/authentik/chart/values-factory.yaml:53-56](../../projects/home-cluster/platform/authentik/chart/values-factory.yaml#L53-L56) · [projects/home-cluster/platform/authentik/chart/values-factory.yaml:124-127](../../projects/home-cluster/platform/authentik/chart/values-factory.yaml#L124-L127) · [projects/home-cluster/platform/authentik/application.yaml:14-26](../../projects/home-cluster/platform/authentik/application.yaml#L14-L26)

- **P2 · Check complete provider contracts.** The generic application test discovers top-level blueprints and requires at least one effective group binding. It can pass with an extra unintended grant. Add per-client expected group sets, client type and redirect lists for the rendered release. Include a mutation that adds a group and another that broadens a redirect. Grimoire already checks its single access-policy binding separately. [projects/home-cluster/platform/authentik/chart/factory_group_binding_test.py:24-79](../../projects/home-cluster/platform/authentik/chart/factory_group_binding_test.py#L24-L79) · [projects/home-cluster/platform/authentik/chart/blueprint_tags_test.py:216-249](../../projects/home-cluster/platform/authentik/chart/blueprint_tags_test.py#L216-L249) · [projects/home-cluster/platform/authentik/chart/grimoire_access_test.py:56-75](../../projects/home-cluster/platform/authentik/chart/grimoire_access_test.py#L56-L75)

- **P2 · Include persistent objects in rollback drills.** Removing blueprint entries leaves stored bindings. First verify the reverted worker mount, then check the remaining admin and viewer grants. Social rollback preserves source connections and requires local password login. For Bosun, verify group parents and preserved applicant membership before closing the drill. [projects/home-cluster/platform/authentik/chart/README.md:71-85](../../projects/home-cluster/platform/authentik/chart/README.md#L71-L85) · [projects/home-cluster/platform/authentik/chart/README.md:95-127](../../projects/home-cluster/platform/authentik/chart/README.md#L95-L127)

- **Enrollment collision.** AUTHENTIK-1 selects the lower primary key for a case-insensitive email match. A mocked query verifies deletion, while the executor fixture pauses a real insert to overlap two enrollments. The latter requires the Compose harness. [projects/home-cluster/platform/authentik/chart/INVARIANTS.yaml:1-7](../../projects/home-cluster/platform/authentik/chart/INVARIANTS.yaml#L1-L7) · [projects/home-cluster/platform/authentik/chart/factory-blueprints/factory-social.yaml:147-163](../../projects/home-cluster/platform/authentik/chart/factory-blueprints/factory-social.yaml#L147-L163) · [projects/home-cluster/platform/authentik/chart/factory_resources_test.py:158-162](../../projects/home-cluster/platform/authentik/chart/factory_resources_test.py#L158-L162) · [projects/home-cluster/platform/authentik/chart/runtime/social.py:231-278](../../projects/home-cluster/platform/authentik/chart/runtime/social.py#L231-L278) · [projects/home-cluster/platform/authentik/chart/runtime/check.sh:3-19](../../projects/home-cluster/platform/authentik/chart/runtime/check.sh#L3-L19)

- **Blueprint delivery.** The wrapper copies top-level files into one ConfigMap. Grimoire has independent switches for profile mapping, Discord and enrollment. Factory enables sign-in. The optional-feature tests compare rendered blueprint sets and exercise identity field restrictions. [projects/home-cluster/platform/authentik/chart/templates/blueprints-configmap.yaml:13-47](../../projects/home-cluster/platform/authentik/chart/templates/blueprints-configmap.yaml#L13-L47) · [projects/home-cluster/platform/authentik/chart/values.yaml:2-8](../../projects/home-cluster/platform/authentik/chart/values.yaml#L2-L8) · [projects/home-cluster/platform/authentik/chart/values-factory.yaml:169-174](../../projects/home-cluster/platform/authentik/chart/values-factory.yaml#L169-L174) · [projects/home-cluster/platform/authentik/chart/grimoire_join_enrollment_test.py:56-110](../../projects/home-cluster/platform/authentik/chart/grimoire_join_enrollment_test.py#L56-L110) · [projects/home-cluster/platform/authentik/chart/grimoire_join_enrollment_test.py:197-232](../../projects/home-cluster/platform/authentik/chart/grimoire_join_enrollment_test.py#L197-L232)

## Source and coverage inventory

- Root build targets. [projects/home-cluster/platform/authentik/BUILD:1-12](../../projects/home-cluster/platform/authentik/BUILD#L1-L12)

- Argo CD release sources, ordering and reconciliation. [projects/home-cluster/platform/authentik/application.yaml:1-52](../../projects/home-cluster/platform/authentik/application.yaml#L1-L52)

- Chart build inputs and test targets. [projects/home-cluster/platform/authentik/chart/BUILD:1-134](../../projects/home-cluster/platform/authentik/chart/BUILD#L1-L134)

- Resolved upstream dependency. [projects/home-cluster/platform/authentik/chart/Chart.lock:1-7](../../projects/home-cluster/platform/authentik/chart/Chart.lock#L1-L7)

- Wrapper dependency declaration. [projects/home-cluster/platform/authentik/chart/Chart.yaml:1-11](../../projects/home-cluster/platform/authentik/chart/Chart.yaml#L1-L11)

- Declared enrollment invariant and test target. [projects/home-cluster/platform/authentik/chart/INVARIANTS.yaml:1-7](../../projects/home-cluster/platform/authentik/chart/INVARIANTS.yaml#L1-L7)

- Installation, recovery and rollback procedures. [projects/home-cluster/platform/authentik/chart/README.md:1-168](../../projects/home-cluster/platform/authentik/chart/README.md#L1-L168)

- Blueprint discovery, tag arity and callback checks. [projects/home-cluster/platform/authentik/chart/blueprint_tags_test.py:1-249](../../projects/home-cluster/platform/authentik/chart/blueprint_tags_test.py#L1-L249)

- Vendored worker mounts each configured ConfigMap. Inside `projects/home-cluster/platform/authentik/chart/charts/authentik-2026.5.6.tgz`, see `authentik/templates/worker/deployment.yaml:102-105,232-236`. Dependency pin in [Chart.yaml:7-10](../../projects/home-cluster/platform/authentik/chart/Chart.yaml#L7-L10).

- Replication and archive rendering checks. [projects/home-cluster/platform/authentik/chart/cnpg_backup_test.py:1-100](../../projects/home-cluster/platform/authentik/chart/cnpg_backup_test.py#L1-L100)

- Discord group, token and MFA boundary tests. [projects/home-cluster/platform/authentik/chart/discord_server_groups_test.py:1-223](../../projects/home-cluster/platform/authentik/chart/discord_server_groups_test.py#L1-L223)

- Bosun application flow and Discord stage. [projects/home-cluster/platform/authentik/chart/factory-blueprints/bosun-apply.yaml:1-71](../../projects/home-cluster/platform/authentik/chart/factory-blueprints/bosun-apply.yaml#L1-L71)

- Edge and Argo CD confidential clients, redirect lists and group gates. [projects/home-cluster/platform/authentik/chart/factory-blueprints/factory-auth.yaml:1-352](../../projects/home-cluster/platform/authentik/chart/factory-blueprints/factory-auth.yaml#L1-L352)

- Grafana confidential provider and application grants. [projects/home-cluster/platform/authentik/chart/factory-blueprints/factory-grafana.yaml:1-88](../../projects/home-cluster/platform/authentik/chart/factory-blueprints/factory-grafana.yaml#L1-L88)

- Home Assistant public provider and application grants. [projects/home-cluster/platform/authentik/chart/factory-blueprints/factory-home-assistant.yaml:1-78](../../projects/home-cluster/platform/authentik/chart/factory-blueprints/factory-home-assistant.yaml#L1-L78)

- Itsaplan confidential provider and application grants. [projects/home-cluster/platform/authentik/chart/factory-blueprints/factory-itsaplan.yaml:1-93](../../projects/home-cluster/platform/authentik/chart/factory-blueprints/factory-itsaplan.yaml#L1-L93)

- Device authorization flow and public ACP client. [projects/home-cluster/platform/authentik/chart/factory-blueprints/factory-kagent-acp.yaml:1-109](../../projects/home-cluster/platform/authentik/chart/factory-blueprints/factory-kagent-acp.yaml#L1-L109)

- Public CLI provider, callback URIs and viewer grants. [projects/home-cluster/platform/authentik/chart/factory-blueprints/factory-kubectl.yaml:1-138](../../projects/home-cluster/platform/authentik/chart/factory-blueprints/factory-kubectl.yaml#L1-L138)

- Social enrollment, duplicate identity checks, MFA and external sources. [projects/home-cluster/platform/authentik/chart/factory-blueprints/factory-social.yaml:1-443](../../projects/home-cluster/platform/authentik/chart/factory-blueprints/factory-social.yaml#L1-L443)

- Grimoire access policy, token mappings and provider. [projects/home-cluster/platform/authentik/chart/factory-blueprints/grimoire/grimoire-auth.yaml:1-251](../../projects/home-cluster/platform/authentik/chart/factory-blueprints/grimoire/grimoire-auth.yaml#L1-L251)

- Optional Discord source and authentication stages. [projects/home-cluster/platform/authentik/chart/factory-blueprints/grimoire/optional/grimoire-discord-source.yaml:1-136](../../projects/home-cluster/platform/authentik/chart/factory-blueprints/grimoire/optional/grimoire-discord-source.yaml#L1-L136)

- Optional join-link enrollment and identity write rules. [projects/home-cluster/platform/authentik/chart/factory-blueprints/grimoire/optional/grimoire-link-enrollment.yaml:1-138](../../projects/home-cluster/platform/authentik/chart/factory-blueprints/grimoire/optional/grimoire-link-enrollment.yaml#L1-L138)

- Optional management profile scope mapping. [projects/home-cluster/platform/authentik/chart/factory-blueprints/grimoire/optional/grimoire-management-profile.yaml:1-10](../../projects/home-cluster/platform/authentik/chart/factory-blueprints/grimoire/optional/grimoire-management-profile.yaml#L1-L10)

- Positive and mutated application binding checks. [projects/home-cluster/platform/authentik/chart/factory_group_binding_test.py:1-205](../../projects/home-cluster/platform/authentik/chart/factory_group_binding_test.py#L1-L205)

- Factory release, enrollment logic and credential mount checks. [projects/home-cluster/platform/authentik/chart/factory_resources_test.py:1-259](../../projects/home-cluster/platform/authentik/chart/factory_resources_test.py#L1-L259)

- Grimoire admission and subject-claim checks. [projects/home-cluster/platform/authentik/chart/grimoire_access_test.py:1-158](../../projects/home-cluster/platform/authentik/chart/grimoire_access_test.py#L1-L158)

- Feature switches and join-link identity tests. [projects/home-cluster/platform/authentik/chart/grimoire_join_enrollment_test.py:1-232](../../projects/home-cluster/platform/authentik/chart/grimoire_join_enrollment_test.py#L1-L232)

- Refresh grant and token subject checks. [projects/home-cluster/platform/authentik/chart/grimoire_refresh_test.py:1-49](../../projects/home-cluster/platform/authentik/chart/grimoire_refresh_test.py#L1-L49)

- Runtime fixture entry point and readiness condition. [projects/home-cluster/platform/authentik/chart/runtime/check.sh:1-19](../../projects/home-cluster/platform/authentik/chart/runtime/check.sh#L1-L19)

- Disposable runtime services. [projects/home-cluster/platform/authentik/chart/runtime/compose.yaml:1-21](../../projects/home-cluster/platform/authentik/chart/runtime/compose.yaml#L1-L21)

- Flow executor scenarios against the Authentik runtime. [projects/home-cluster/platform/authentik/chart/runtime/social.py:1-476](../../projects/home-cluster/platform/authentik/chart/runtime/social.py#L1-L476)

- Blueprint selection and optional fragment assembly. [projects/home-cluster/platform/authentik/chart/templates/blueprints-configmap.yaml:1-47](../../projects/home-cluster/platform/authentik/chart/templates/blueprints-configmap.yaml#L1-L47)

- Database cluster and archive configuration. [projects/home-cluster/platform/authentik/chart/templates/cnpg-cluster.yaml:1-77](../../projects/home-cluster/platform/authentik/chart/templates/cnpg-cluster.yaml#L1-L77)

- Database backup schedule. [projects/home-cluster/platform/authentik/chart/templates/cnpg-scheduledbackup.yaml:1-20](../../projects/home-cluster/platform/authentik/chart/templates/cnpg-scheduledbackup.yaml#L1-L20)

- Factory workload, secret and recovery overrides. [projects/home-cluster/platform/authentik/chart/values-factory.yaml:1-174](../../projects/home-cluster/platform/authentik/chart/values-factory.yaml#L1-L174)

- Shared chart settings and feature defaults. [projects/home-cluster/platform/authentik/chart/values.yaml:1-213](../../projects/home-cluster/platform/authentik/chart/values.yaml#L1-L213)

- Application manifest inclusion. [projects/home-cluster/platform/authentik/kustomization.yaml:1-5](../../projects/home-cluster/platform/authentik/kustomization.yaml#L1-L5)

- Resource build and test targets. [projects/home-cluster/platform/authentik/resources/BUILD:1-40](../../projects/home-cluster/platform/authentik/resources/BUILD#L1-L40)

- Backup credential readiness gate. [projects/home-cluster/platform/authentik/resources/backup-key-wait.yaml:1-69](../../projects/home-cluster/platform/authentik/resources/backup-key-wait.yaml#L1-L69)

- Policy direction, backup isolation and ingress tests. [projects/home-cluster/platform/authentik/resources/backup_test.py:1-226](../../projects/home-cluster/platform/authentik/resources/backup_test.py#L1-L226)

- Resource inclusion and secret-init script generation. [projects/home-cluster/platform/authentik/resources/kustomization.yaml:1-21](../../projects/home-cluster/platform/authentik/resources/kustomization.yaml#L1-L21)

- Component ingress and egress allowlists. [projects/home-cluster/platform/authentik/resources/network-policy.yaml:1-223](../../projects/home-cluster/platform/authentik/resources/network-policy.yaml#L1-L223)

- Gateway cross-namespace service reference. [projects/home-cluster/platform/authentik/resources/reference-grant.yaml:1-17](../../projects/home-cluster/platform/authentik/resources/reference-grant.yaml#L1-L17)

- Initializer identity, scoped grants and job. [projects/home-cluster/platform/authentik/resources/secret-init.yaml:1-173](../../projects/home-cluster/platform/authentik/resources/secret-init.yaml#L1-L173)

- Generate missing keys and reconcile consumer copies. [projects/home-cluster/platform/authentik/resources/secret_init.py:1-156](../../projects/home-cluster/platform/authentik/resources/secret_init.py#L1-L156)

- Social credential item projections. [projects/home-cluster/platform/authentik/resources/social-secrets.yaml:1-29](../../projects/home-cluster/platform/authentik/resources/social-secrets.yaml#L1-L29)
