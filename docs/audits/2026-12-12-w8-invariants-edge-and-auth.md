# Edge admission, tunnel publication and authentication

_The file links of this audit point to the code of its date. To follow them, open the audit [at commit `a9c69256f6`](https://github.com/jomcgi-org/homelab/blob/a9c69256f6c3d138fedb5911c98d0c89043bcde8/docs/audits/2026-12-12-w8-invariants-edge-and-auth.md)._

Source review at `15cab9f2d9594bd45b32e8f6a668b368f22cd896`. Evidence below describes repository configuration and test assertions.

## Findings and verification priorities

**P1 · Reconcile anonymous access with PLAT-2.** The stated exceptions cover sign-in, Scotland and GitHub. The chart also replaces gateway OIDC for artifact libraries, signed shares, the Grimoire invitation landing and a legacy redirect. Signed shares delegate authorization to Garage. The discrepancy is in the exception inventory. Approval for the additional exceptions is unverified. Have the policy owner enumerate each allowed route, method, path and downstream check. Verify that adding an exception or widening a match fails an inventory test. [projects/home-cluster/platform/INVARIANTS.yaml:11-18](../../projects/home-cluster/platform/INVARIANTS.yaml#L11-L18), [projects/home-cluster/platform/edge/chart/templates/artifact-route.yaml:103-249](../../projects/home-cluster/platform/edge/chart/templates/artifact-route.yaml#L103-L249), [projects/home-cluster/platform/edge/chart/templates/grimoire-route.yaml:182-280](../../projects/home-cluster/platform/edge/chart/templates/grimoire-route.yaml#L182-L280), [projects/home-cluster/platform/edge/tests/oidc/session.py:185-260](../../projects/home-cluster/platform/edge/tests/oidc/session.py#L185-L260).

**P1 · Verify tunnel admission independently of the published YAML.** Both routes publish to port 80. The admission predicate checks the backend identity and filters when present, while the port and rule cardinality are outside that predicate. The render test fixes the first rule and compares the others to it. Define the required admitted shape and verify valid production objects pass API-server dry-run while each disallowed shape is denied. [projects/home-cluster/platform/edge-admission/resources/policies.yaml:260-287](../../projects/home-cluster/platform/edge-admission/resources/policies.yaml#L260-L287), [projects/home-cluster/platform/edge-tunnel/resources/route.yaml:10-84](../../projects/home-cluster/platform/edge-tunnel/resources/route.yaml#L10-L84), [projects/home-cluster/platform/edge/chart/edge_test.py:951-991](../../projects/home-cluster/platform/edge/chart/edge_test.py#L951-L991).

**P2 · Check the complete publication set.** The test checks uniqueness, per-route capacity and membership of selected hosts. Compare the union to the full intended inventory and assert the exact parent for each route. Acceptance requires a missing hostname, extra hostname or shared wrong parent to fail independently. [projects/home-cluster/platform/edge/chart/edge_test.py:952-991](../../projects/home-cluster/platform/edge/chart/edge_test.py#L952-L991), [projects/home-cluster/platform/edge-admission/resources/route_hostnames_test.py:10-28](../../projects/home-cluster/platform/edge-admission/resources/route_hostnames_test.py#L10-L28), [projects/home-cluster/platform/edge-tunnel/resources/route.yaml:18-41](../../projects/home-cluster/platform/edge-tunnel/resources/route.yaml#L18-L41), [projects/home-cluster/platform/edge-tunnel/resources/route.yaml:65-71](../../projects/home-cluster/platform/edge-tunnel/resources/route.yaml#L65-L71).

**P2 · Exercise namespace ownership through admission.** The hostname test checks CEL text and binding configuration, including a warn-only mutation. Run a create/update matrix against an API server for each allowed namespace, checking its assigned name succeeds and out-of-set or missing hostnames fail. Keep the listener selector mutation as a separate attachment check. [projects/home-cluster/platform/edge-admission/resources/route_hostnames_test.py:31-96](../../projects/home-cluster/platform/edge-admission/resources/route_hostnames_test.py#L31-L96), [projects/home-cluster/platform/edge-admission/resources/policies.yaml:398-452](../../projects/home-cluster/platform/edge-admission/resources/policies.yaml#L398-L452), [projects/home-cluster/platform/edge/chart/edge_test.py:52-85](../../projects/home-cluster/platform/edge/chart/edge_test.py#L52-L85).

## Authentication and network coverage

Gateway default binds operator authorization and OIDC. The rendered test pins issuer, scopes, callback, token handling, runbook policy and sentinel. [projects/home-cluster/platform/edge/chart/templates/security-policy.yaml:1-34](../../projects/home-cluster/platform/edge/chart/templates/security-policy.yaml#L1-L34), [projects/home-cluster/platform/edge/chart/edge_test.py:88-227](../../projects/home-cluster/platform/edge/chart/edge_test.py#L88-L227).

The identity provider serves its own login flow and the completion response. [projects/home-cluster/platform/edge/chart/templates/authentik-route.yaml:1-136](../../projects/home-cluster/platform/edge/chart/templates/authentik-route.yaml#L1-L136), [projects/home-cluster/platform/edge/chart/edge_test.py:197-237](../../projects/home-cluster/platform/edge/chart/edge_test.py#L197-L237).

The kagent UI receives the access token. Tests enumerate route policies and restrict its cross-namespace service grant. [projects/home-cluster/platform/edge/chart/templates/kagent-route.yaml:1-68](../../projects/home-cluster/platform/edge/chart/templates/kagent-route.yaml#L1-L68), [projects/home-cluster/platform/edge/chart/edge_test.py:238-336](../../projects/home-cluster/platform/edge/chart/edge_test.py#L238-L336).

Admins and household members receive host-wide access. The render test searches other policies for household membership. [projects/home-cluster/platform/edge/chart/templates/home-assistant-route.yaml:1-43](../../projects/home-cluster/platform/edge/chart/templates/home-assistant-route.yaml#L1-L43), [projects/home-cluster/platform/edge/chart/edge_test.py:337-375](../../projects/home-cluster/platform/edge/chart/edge_test.py#L337-L375).

Server folders enforce group scope and constrain browser handling of user content. [projects/home-cluster/platform/edge/chart/templates/artifact-route.yaml:1-269](../../projects/home-cluster/platform/edge/chart/templates/artifact-route.yaml#L1-L269), [projects/home-cluster/platform/edge/chart/edge_test.py:376-507](../../projects/home-cluster/platform/edge/chart/edge_test.py#L376-L507).

Library reads and signed share requests use distinct routes. Tests check method, rewrite and bucket boundaries. [projects/home-cluster/platform/edge/chart/templates/artifact-route.yaml:1-269](../../projects/home-cluster/platform/edge/chart/templates/artifact-route.yaml#L1-L269), [projects/home-cluster/platform/edge/chart/edge_test.py:614-745](../../projects/home-cluster/platform/edge/chart/edge_test.py#L614-L745).

Viewer routes bind each server group to its folder. [projects/home-cluster/platform/edge/chart/templates/notes-route.yaml:1-108](../../projects/home-cluster/platform/edge/chart/templates/notes-route.yaml#L1-L108), [projects/home-cluster/platform/edge/chart/edge_test.py:508-613](../../projects/home-cluster/platform/edge/chart/edge_test.py#L508-L613).

The T3 host requires the admin group. [projects/home-cluster/platform/edge/chart/templates/t3-route.yaml:1-43](../../projects/home-cluster/platform/edge/chart/templates/t3-route.yaml#L1-L43), [projects/home-cluster/platform/edge/chart/edge_test.py:746-779](../../projects/home-cluster/platform/edge/chart/edge_test.py#L746-L779).

The API route requires bearer JWT validation and an allowed Kubernetes group. [projects/home-cluster/platform/edge/chart/templates/kube-api-route.yaml:1-116](../../projects/home-cluster/platform/edge/chart/templates/kube-api-route.yaml#L1-L116), [projects/home-cluster/platform/edge/chart/edge_test.py:780-865](../../projects/home-cluster/platform/edge/chart/edge_test.py#L780-L865).

Webhook admission restricts method and source. Receiver-side HMAC validation is a separate dependency of PLAT-2. [projects/home-cluster/platform/edge/chart/templates/github-hooks-route.yaml:1-91](../../projects/home-cluster/platform/edge/chart/templates/github-hooks-route.yaml#L1-L91), [projects/home-cluster/platform/edge/chart/edge_test.py:994-1075](../../projects/home-cluster/platform/edge/chart/edge_test.py#L994-L1075).

Public client IP detection and the internal authentication listener have distinct scopes. [projects/home-cluster/platform/edge/chart/templates/gateway.yaml:1-137](../../projects/home-cluster/platform/edge/chart/templates/gateway.yaml#L1-L137), [projects/home-cluster/platform/edge/chart/edge_test.py:1119-1154](../../projects/home-cluster/platform/edge/chart/edge_test.py#L1119-L1154).

Internal authentication uses PKI and backend TLS. [projects/home-cluster/platform/edge/chart/templates/backend-tls-policy.yaml:1-22](../../projects/home-cluster/platform/edge/chart/templates/backend-tls-policy.yaml#L1-L22), [projects/home-cluster/platform/edge/chart/edge_test.py:1155-1215](../../projects/home-cluster/platform/edge/chart/edge_test.py#L1155-L1215).

The trust sync job has dedicated RBAC and network permissions. [projects/home-cluster/platform/edge/chart/templates/factory-auth-internal-tls.yaml:1-224](../../projects/home-cluster/platform/edge/chart/templates/factory-auth-internal-tls.yaml#L1-L224), [projects/home-cluster/platform/edge/chart/edge_test.py:1216-1273](../../projects/home-cluster/platform/edge/chart/edge_test.py#L1216-L1273).

Proxy traffic reaches the internal authentication service. The network checks complement route authorization. [projects/home-cluster/platform/edge/chart/templates/network-policy.yaml:1-303](../../projects/home-cluster/platform/edge/chart/templates/network-policy.yaml#L1-L303), [projects/home-cluster/platform/edge/chart/edge_test.py:1274-1363](../../projects/home-cluster/platform/edge/chart/edge_test.py#L1274-L1363).

Grimoire separates campaign access, the capability landing and legacy redirection. Its application-side render suite inspects the invitation route. [projects/home-cluster/platform/edge/chart/templates/grimoire-route.yaml:43-299](../../projects/home-cluster/platform/edge/chart/templates/grimoire-route.yaml#L43-L299), [projects/grimoire/campaign/chart/grimoire_browser_lane_test.py:222-258](../../projects/grimoire/campaign/chart/grimoire_browser_lane_test.py#L222-L258).

## Admission controls

Reserve the edge namespace label. [projects/home-cluster/platform/edge-admission/resources/policies.yaml:10-44](../../projects/home-cluster/platform/edge-admission/resources/policies.yaml#L10-L44), [projects/home-cluster/platform/edge/chart/edge_test.py:937-951](../../projects/home-cluster/platform/edge/chart/edge_test.py#L937-L951).

Pin GatewayClass names and controller configuration. [projects/home-cluster/platform/edge-admission/resources/policies.yaml:45-87](../../projects/home-cluster/platform/edge-admission/resources/policies.yaml#L45-L87), [projects/home-cluster/platform/edge/chart/edge_test.py:937-951](../../projects/home-cluster/platform/edge/chart/edge_test.py#L937-L951).

Constrain gateway identity, class overrides and ListenerSets. [projects/home-cluster/platform/edge-admission/resources/policies.yaml:88-130](../../projects/home-cluster/platform/edge-admission/resources/policies.yaml#L88-L130), [projects/home-cluster/platform/edge/chart/edge_test.py:937-951](../../projects/home-cluster/platform/edge/chart/edge_test.py#L937-L951).

Confine Envoy policy resources to edge. [projects/home-cluster/platform/edge-admission/resources/policies.yaml:131-174](../../projects/home-cluster/platform/edge-admission/resources/policies.yaml#L131-L174), [projects/home-cluster/platform/edge/chart/edge_test.py:937-951](../../projects/home-cluster/platform/edge/chart/edge_test.py#L937-L951).

Constrain the Scotland rate-limit patch to its declared shape. [projects/home-cluster/platform/edge-admission/resources/policies.yaml:175-244](../../projects/home-cluster/platform/edge-admission/resources/policies.yaml#L175-L244), [projects/home-cluster/platform/edge/chart/edge_test.py:937-951](../../projects/home-cluster/platform/edge/chart/edge_test.py#L937-L951).

Check tunnel backend identity, exact host ownership, relay route ownership and forbidden bridge backends. [projects/home-cluster/platform/edge-admission/resources/policies.yaml:245-453](../../projects/home-cluster/platform/edge-admission/resources/policies.yaml#L245-L453), [projects/home-cluster/platform/edge/chart/edge_test.py:937-951](../../projects/home-cluster/platform/edge/chart/edge_test.py#L937-L951).

Confine Cloudflare DNS and tunnel resources to cfgate-system. [projects/home-cluster/platform/edge-admission/resources/policies.yaml:454-486](../../projects/home-cluster/platform/edge-admission/resources/policies.yaml#L454-L486), [projects/home-cluster/platform/edge/chart/edge_test.py:937-951](../../projects/home-cluster/platform/edge/chart/edge_test.py#L937-L951).

Restrict relay socket mounts and workload writers. [projects/home-cluster/platform/edge-admission/resources/policies.yaml:487-585](../../projects/home-cluster/platform/edge-admission/resources/policies.yaml#L487-L585), [projects/home-cluster/platform/edge/chart/edge_test.py:937-951](../../projects/home-cluster/platform/edge/chart/edge_test.py#L937-L951).

Restrict bridge socket mounts and workload writers. [projects/home-cluster/platform/edge-admission/resources/policies.yaml:586-683](../../projects/home-cluster/platform/edge-admission/resources/policies.yaml#L586-L683), [projects/home-cluster/platform/edge/chart/edge_test.py:937-951](../../projects/home-cluster/platform/edge/chart/edge_test.py#L937-L951).

The kind suite exercises relay and bridge admission and tests the Scotland patch against the API server. [projects/home-cluster/platform/edge/tests/oidc/run.sh:173-354](../../projects/home-cluster/platform/edge/tests/oidc/run.sh#L173-L354).

Installation uses admission wave 0 and gateway wave 3. k3s supplies Gateway API CRDs. Admission retention annotations affect platform teardown. Reverting this document alone has no cluster resources to remove. [projects/home-cluster/platform/edge-admission/application.yaml:4-18](../../projects/home-cluster/platform/edge-admission/application.yaml#L4-L18), [projects/home-cluster/platform/edge/application.yaml:4-20](../../projects/home-cluster/platform/edge/application.yaml#L4-L20), [projects/home-cluster/platform/edge/chart/Chart.yaml:8-15](../../projects/home-cluster/platform/edge/chart/Chart.yaml#L8-L15), [projects/home-cluster/platform/edge/chart/edge_test.py:937-951](../../projects/home-cluster/platform/edge/chart/edge_test.py#L937-L951).

## Source and fixture inventory

Bazel inputs and targets [projects/home-cluster/platform/edge/BUILD:1-15](../../projects/home-cluster/platform/edge/BUILD#L1-L15).

Application [projects/home-cluster/platform/edge/application.yaml:1-57](../../projects/home-cluster/platform/edge/application.yaml#L1-L57).

Bazel inputs and targets [projects/home-cluster/platform/edge/chart/BUILD:1-85](../../projects/home-cluster/platform/edge/chart/BUILD#L1-L85).

Dependency resolution [projects/home-cluster/platform/edge/chart/Chart.lock:1-9](../../projects/home-cluster/platform/edge/chart/Chart.lock#L1-L9).

Chart settings and dependency configuration [projects/home-cluster/platform/edge/chart/Chart.yaml:1-20](../../projects/home-cluster/platform/edge/chart/Chart.yaml#L1-L20).

Vendored gateway-crds-helm-1.8.3.tgz dependency. Version evidence is in the chart and lockfile. [projects/home-cluster/platform/edge/chart/Chart.yaml:8-15](../../projects/home-cluster/platform/edge/chart/Chart.yaml#L8-L15), [projects/home-cluster/platform/edge/chart/Chart.lock:1-9](../../projects/home-cluster/platform/edge/chart/Chart.lock#L1-L9).

Vendored gateway-helm-1.8.3.tgz dependency. Version evidence is in the chart and lockfile. [projects/home-cluster/platform/edge/chart/Chart.yaml:8-15](../../projects/home-cluster/platform/edge/chart/Chart.yaml#L8-L15), [projects/home-cluster/platform/edge/chart/Chart.lock:1-9](../../projects/home-cluster/platform/edge/chart/Chart.lock#L1-L9).

Rendered Gateway, route policies, network and TLS assertions [projects/home-cluster/platform/edge/chart/edge_test.py:1-1363](../../projects/home-cluster/platform/edge/chart/edge_test.py#L1-L1363).

CA polling, stale ConfigMap reconciliation and ClusterTrustBundle create-conflict coverage [projects/home-cluster/platform/edge/chart/factory_auth_trust_sync_test.py:1-288](../../projects/home-cluster/platform/edge/chart/factory_auth_trust_sync_test.py#L1-L288).

Reconcile issuer CA into the ConfigMap and ClusterTrustBundle [projects/home-cluster/platform/edge/chart/files/factory_auth_trust_sync.py:1-186](../../projects/home-cluster/platform/edge/chart/files/factory_auth_trust_sync.py#L1-L186).

Shared OIDC and authorization helpers [projects/home-cluster/platform/edge/chart/templates/_oidc.tpl:1-107](../../projects/home-cluster/platform/edge/chart/templates/_oidc.tpl#L1-L107).

HTTPRoute, SecurityPolicy [projects/home-cluster/platform/edge/chart/templates/artifact-route.yaml:1-269](../../projects/home-cluster/platform/edge/chart/templates/artifact-route.yaml#L1-L269).

HTTPRouteFilter, HTTPRoute, SecurityPolicy [projects/home-cluster/platform/edge/chart/templates/authentik-route.yaml:1-136](../../projects/home-cluster/platform/edge/chart/templates/authentik-route.yaml#L1-L136).

BackendTLSPolicy [projects/home-cluster/platform/edge/chart/templates/backend-tls-policy.yaml:1-22](../../projects/home-cluster/platform/edge/chart/templates/backend-tls-policy.yaml#L1-L22).

Issuer, Certificate, ConfigMap, ServiceAccount, Role, RoleBinding, ClusterRole, ClusterRoleBinding, Job [projects/home-cluster/platform/edge/chart/templates/factory-auth-internal-tls.yaml:1-224](../../projects/home-cluster/platform/edge/chart/templates/factory-auth-internal-tls.yaml#L1-L224).

GatewayClass, EnvoyProxy, Gateway, ClientTrafficPolicy [projects/home-cluster/platform/edge/chart/templates/gateway.yaml:1-137](../../projects/home-cluster/platform/edge/chart/templates/gateway.yaml#L1-L137).

HTTPRoute, SecurityPolicy, ReferenceGrant [projects/home-cluster/platform/edge/chart/templates/github-hooks-route.yaml:1-91](../../projects/home-cluster/platform/edge/chart/templates/github-hooks-route.yaml#L1-L91).

HTTPRoute, HTTPRouteFilter, SecurityPolicy, BackendTrafficPolicy, ReferenceGrant, Secret [projects/home-cluster/platform/edge/chart/templates/grimoire-route.yaml:1-323](../../projects/home-cluster/platform/edge/chart/templates/grimoire-route.yaml#L1-L323).

HTTPRoute, SecurityPolicy [projects/home-cluster/platform/edge/chart/templates/home-assistant-route.yaml:1-43](../../projects/home-cluster/platform/edge/chart/templates/home-assistant-route.yaml#L1-L43).

HTTPRoute, SecurityPolicy, ReferenceGrant [projects/home-cluster/platform/edge/chart/templates/kagent-route.yaml:1-68](../../projects/home-cluster/platform/edge/chart/templates/kagent-route.yaml#L1-L68).

HTTPRoute, SecurityPolicy, ReferenceGrant, BackendTLSPolicy [projects/home-cluster/platform/edge/chart/templates/kube-api-route.yaml:1-116](../../projects/home-cluster/platform/edge/chart/templates/kube-api-route.yaml#L1-L116).

CiliumNetworkPolicy [projects/home-cluster/platform/edge/chart/templates/network-policy.yaml:1-303](../../projects/home-cluster/platform/edge/chart/templates/network-policy.yaml#L1-L303).

HTTPRoute, SecurityPolicy [projects/home-cluster/platform/edge/chart/templates/notes-route.yaml:1-108](../../projects/home-cluster/platform/edge/chart/templates/notes-route.yaml#L1-L108).

Secret [projects/home-cluster/platform/edge/chart/templates/oidc-client-secret.yaml:1-28](../../projects/home-cluster/platform/edge/chart/templates/oidc-client-secret.yaml#L1-L28).

HTTPRouteFilter, HTTPRoute [projects/home-cluster/platform/edge/chart/templates/oidc-sentinel.yaml:1-45](../../projects/home-cluster/platform/edge/chart/templates/oidc-sentinel.yaml#L1-L45).

SecurityPolicy [projects/home-cluster/platform/edge/chart/templates/security-policy.yaml:1-34](../../projects/home-cluster/platform/edge/chart/templates/security-policy.yaml#L1-L34).

HTTPRoute, SecurityPolicy [projects/home-cluster/platform/edge/chart/templates/t3-route.yaml:1-43](../../projects/home-cluster/platform/edge/chart/templates/t3-route.yaml#L1-L43).

Chart settings and dependency configuration [projects/home-cluster/platform/edge/chart/values-crds.yaml:1-7](../../projects/home-cluster/platform/edge/chart/values-crds.yaml#L1-L7).

Chart settings and dependency configuration [projects/home-cluster/platform/edge/chart/values.yaml:1-244](../../projects/home-cluster/platform/edge/chart/values.yaml#L1-L244).

Kustomization [projects/home-cluster/platform/edge/kustomization.yaml:1-5](../../projects/home-cluster/platform/edge/kustomization.yaml#L1-L5).

Deployment [projects/home-cluster/platform/edge/tests/oidc/fixture.yaml:1-25](../../projects/home-cluster/platform/edge/tests/oidc/fixture.yaml#L1-L25).

Garage fixture storage and endpoint configuration [projects/home-cluster/platform/edge/tests/oidc/garage.toml:1-15](../../projects/home-cluster/platform/edge/tests/oidc/garage.toml#L1-L15).

Deployment, Service [projects/home-cluster/platform/edge/tests/oidc/garage.yaml:1-52](../../projects/home-cluster/platform/edge/tests/oidc/garage.yaml#L1-L52).

Fixture identity provider and token signing [projects/home-cluster/platform/edge/tests/oidc/issuer.py:1-98](../../projects/home-cluster/platform/edge/tests/oidc/issuer.py#L1-L98).

Kind cluster setup [projects/home-cluster/platform/edge/tests/oidc/kind.sh:1-27](../../projects/home-cluster/platform/edge/tests/oidc/kind.sh#L1-L27).

Integration fixture orchestration and admission checks [projects/home-cluster/platform/edge/tests/oidc/run.sh:1-354](../../projects/home-cluster/platform/edge/tests/oidc/run.sh#L1-L354).

ConfigMap [projects/home-cluster/platform/edge/tests/oidc/session-namespace-probe.yaml:1-5](../../projects/home-cluster/platform/edge/tests/oidc/session-namespace-probe.yaml#L1-L5).

Session redirects, group authorization, signed and anonymous artifact requests [projects/home-cluster/platform/edge/tests/oidc/session.py:1-291](../../projects/home-cluster/platform/edge/tests/oidc/session.py#L1-L291).

Application [projects/home-cluster/platform/edge-admission/application.yaml:1-34](../../projects/home-cluster/platform/edge-admission/application.yaml#L1-L34).

Kustomization [projects/home-cluster/platform/edge-admission/kustomization.yaml:1-5](../../projects/home-cluster/platform/edge-admission/kustomization.yaml#L1-L5).

Bazel inputs and targets [projects/home-cluster/platform/edge-admission/resources/BUILD:1-20](../../projects/home-cluster/platform/edge-admission/resources/BUILD#L1-L20).

Kustomization [projects/home-cluster/platform/edge-admission/resources/kustomization.yaml:1-8](../../projects/home-cluster/platform/edge-admission/resources/kustomization.yaml#L1-L8).

ValidatingAdmissionPolicy, ValidatingAdmissionPolicyBinding [projects/home-cluster/platform/edge-admission/resources/policies.yaml:1-683](../../projects/home-cluster/platform/edge-admission/resources/policies.yaml#L1-L683).

route specs, assert enforced [projects/home-cluster/platform/edge-admission/resources/route_hostnames_test.py:1-124](../../projects/home-cluster/platform/edge-admission/resources/route_hostnames_test.py#L1-L124).
