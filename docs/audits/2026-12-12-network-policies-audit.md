# Home-cluster network policy audit, 12 December 2026

The cluster baseline isolates pod endpoints in both directions. Three details
matter when reviewing an exception: which other policies select the pod, which
identity Cilium assigns the peer, and whether the other end permits the flow.
The findings below describe the manifests at main revision
`e9241b4dd23b78086727b710edad26fb042f83a2`. Live enforcement is unverified.

## Coverage and prerequisites

On a fresh install, Cilium must manage the endpoints, its policy CRDs must
exist, and Argo CD must sync the platform policy application. The
`network-policy` Application selects the resources directory and sets deletion
and prune safeguards on the Application. Its kustomization includes
`baseline.yaml` alongside the kube-system, OnePassword and Argo CD exceptions.
See [projects/home-cluster/platform/network-policy/application.yaml 4-25](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/platform/network-policy/application.yaml#L4-L25) and
[projects/home-cluster/platform/network-policy/resources/kustomization.yaml 4-13](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/platform/network-policy/resources/kustomization.yaml#L4-L13).

In [projects/home-cluster/platform/network-policy/resources/baseline.yaml 9-33](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/platform/network-policy/resources/baseline.yaml#L9-L33),
`default-deny` selects all pod endpoints, including new namespaces and factory
workloads. Both default-deny flags are true. The ingress deny entry matches
the empty peer set. The baseline permits egress to the kube-dns endpoints on
port 53. Workload policies add permissions to that baseline. Host-network
targets require separate review, as documented in
[projects/home-cluster/platform/prometheus/resources/scrape-ingress.yaml 1-8](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/platform/prometheus/resources/scrape-ingress.yaml#L1-L8).
Factory's `kagent-controller` allowlist renders when kagent installation and
Cilium policies are enabled
([projects/factory/chart/templates/network-policy.yaml 3-29](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/chart/templates/network-policy.yaml#L3-L29)).

## Ranked remediation backlog

### High priority: scope the baseline DNS wildcard

Every selected pod can query any name through CoreDNS. A workload-specific
DNS list therefore cannot bound its queries while the baseline wildcard
also selects it. For example, `renovate` enumerates DNS names and separately
allows HTTPS to package sources, including wildcard subdomains. A successful
lookup alone grants no connection to the result.
See [projects/home-cluster/platform/network-policy/resources/baseline.yaml 22-33](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/platform/network-policy/resources/baseline.yaml#L22-L33)
and [projects/home-cluster/platform/renovate/resources/network-policy.yaml 15-30](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/platform/renovate/resources/network-policy.yaml#L15-L30), [lines 70-79](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/platform/renovate/resources/network-policy.yaml#L70-L79), [lines 97-105](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/platform/renovate/resources/network-policy.yaml#L97-L105), [lines 124-127](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/platform/renovate/resources/network-policy.yaml#L124-L127).

Keep bidirectional isolation. Move DNS grants to workload selectors after
inventorying service discovery and external dependencies. Start with Renovate.
Test the union of rules selecting its labels: a required registry name must
match and an unrelated name must fail. Check registry redirects before
replacing a wildcard HTTPS destination with exact names.

### Medium priority: restrict CoreDNS forwarding destinations

The `coredns` policy describes a LAN resolver but permits the world entity on
port 53. A change in resolver configuration could send queries to a different
external resolver without a policy change. Supply the configured resolver
addresses as explicit destinations. Check that both UDP and TCP forwarding
remain possible to each upstream and that an unrelated external address
matches no forwarding rule. Preserve the separate API discovery rule.
See [projects/home-cluster/platform/network-policy/resources/kube-system.yaml 6-29](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/platform/network-policy/resources/kube-system.yaml#L6-L29).

### Medium priority: verify node identity exceptions at admission listeners

When factory renders `runbook-deadline`, its ingress permits the host and
remote-node identities on the same TCP port as the API server. Node identity
covers callers beyond the admission client. The webhook uses failurePolicy
Fail, so removing a required identity could also interrupt matching requests.
Record the source identity for legitimate admission calls on each control-plane
node before narrowing this rule. Test a matching admission request through
each API server and assert the rendered ingress allows only the identities
needed on 8443. See [projects/factory/chart/templates/runbook-deadline.yaml 89-104](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/chart/templates/runbook-deadline.yaml#L89-L104), [lines 105-120](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/chart/templates/runbook-deadline.yaml#L105-L120).

Keep direction and caller purpose in the test. Platform's `metrics-server`
accepts node-originated traffic and also calls kubelets on 10250, while edge's
`proxy` admits node traffic for OIDC discovery on 10443.
See [projects/home-cluster/platform/network-policy/resources/kube-system.yaml 34-57](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/platform/network-policy/resources/kube-system.yaml#L34-L57)
and [projects/home-cluster/platform/edge/chart/templates/network-policy.yaml 104-110](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/platform/edge/chart/templates/network-policy.yaml#L104-L110).

### Low priority: align edge ingress at the controller with the UI route

The factory controller admits both its UI and the edge namespace's configured
gateway selector on the controller port. The platform proxy's kagent backend
targets the UI on TCP 8080. The extra receiver permission would take effect
if proxy egress expanded to the controller. Remove the direct edge peer from
controller ingress after confirming the UI route is the intended consumer.
Render both charts and assert the proxy can reach the UI and the UI can reach
the controller. Assert the controller has no direct edge peer.
See [projects/factory/chart/templates/network-policy.yaml 27-43](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/chart/templates/network-policy.yaml#L27-L43), [lines 84-87](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/chart/templates/network-policy.yaml#L84-L87), [lines 149-160](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/chart/templates/network-policy.yaml#L149-L160),
[projects/factory/chart/values.yaml 144-158](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/factory/chart/values.yaml#L144-L158), and
[projects/home-cluster/platform/edge/chart/templates/network-policy.yaml 274-283](https://github.com/jomcgi-org/homelab/blob/e9241b4dd23b78086727b710edad26fb042f83a2/projects/home-cluster/platform/edge/chart/templates/network-policy.yaml#L274-L283).

## Reproduce the review

List policy-bearing manifests, including policies embedded in workload templates:

```sh
git grep -lE '^kind: (Cilium(Clusterwide)?NetworkPolicy|NetworkPolicy)$' -- \
  projects/home-cluster/platform projects/factory/chart/templates
```

Check baseline selection and direction with
`python3 -m pytest projects/home-cluster/platform/network-policy/baseline_policy_test.py`.
Reverting this document removes the audit. The policy resources have a separate
deployment lifecycle.
