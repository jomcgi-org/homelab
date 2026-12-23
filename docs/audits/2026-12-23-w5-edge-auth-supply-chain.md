# Private pages stay behind sign-in, but no alert tests that sign-in

Reviewed `main` at `cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1` and the live cluster on 2026-12-23, from 06:05Z to 09:55Z. The audit followed three paths: from the internet to a workload, from private data to a public place, and from a change to running code. It did not cover accounts and settings outside the cluster and the repository. An independent review after the merge corrected this page.

This page holds no security finding. [security.md](../security.md#findings-and-threat-model) sends each security finding to the private record.

## Findings

| ID | Severity | Finding | Seen | Ticket |
| --- | --- | --- | --- | --- |
| B-01 | Medium | No alert tests the sign-in, so a wrong secret or setting stays silent | 2026-12-15 | [HOME-2555](https://factory-plan.jomcgi.dev/factory/issue/HOME-2555) |

### B-01 No alert tests the sign-in, so a wrong secret or setting stays silent

**What happens.** Ten of the 14 public hostnames send an anonymous visitor to Authentik. The edge proxy and Authentik must agree on a client secret and on the settings of the provider. If they disagree, the pods stay Ready and Argo CD stays Healthy. The operator token ends after 10 minutes, and then the operator pages refuse every user. Discord stays quiet, and Joe sees the fault when he next opens a page. The runbook link in each alert leads to a page with the same sign-in.

This happened on 2026-12-15. Authentik refused the proxy's client secret 13 times between 18:55Z and 19:05Z, with the error `invalid_client`. The refusals ended after Argo CD synced Authentik at 19:07Z. That sync carried no change from Git, but each sync runs the job that copies the secret ([secret-init.yaml:1-3](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/platform/authentik/resources/secret-init.yaml#L1-L3)).

Inferred: a sync of the edge Application at 17:30Z wrote the placeholder back. Its error, `metadata.annotations: Too long`, occurs only with a client-side apply. So it ran without the options that protect the secret ([application.yaml:42-48](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/platform/edge/application.yaml#L42-L48)).

**Evidence.**

| Source | Result |
| --- | --- |
| [prometheus.yml:22-568](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/platform/prometheus/resources/prometheus.yml#L22-L568) | 31 scrape jobs, and 32 on `main` at 09:53Z. One reads Authentik's Postgres, and one tests Cloudflare API tokens. On `main`, the kube-state-metrics job also reads whether cfgate can publish to Cloudflare. None measures whether a sign-in succeeds. |
| Live alert rules at 09:53Z | 100 rules. Three name Authentik, and they read only its Postgres. |
| [workloads.yml:4-14](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/platform/prometheus/resources/rules/home-cluster/workloads.yml#L4-L14) | `WorkloadUnavailable` counts pods that are not Ready for 15 minutes. |
| [argocd.yml:16-27](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/platform/prometheus/resources/rules/home-cluster/argocd.yml#L16-L27) | `ArgoCDAppStuck` fires after one hour when Argo CD sees a rejected policy. |
| [oidc-client-secret.yaml:6-11](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/platform/edge/chart/templates/oidc-client-secret.yaml#L6-L11) | The client secret starts as a placeholder. A policy with a wrong secret is valid, so Argo CD shows it as Healthy. |
| [health.py:79](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory-public/chart/files/health.py#L79) | The public health file checks Argo CD and the site Worker. |

The proxy also reads the signing keys from Authentik about every five minutes. Its log shows about 45,000 failed reads from 2026-12-15 to 2026-12-23. The table shows the period with the most failures, and two periods in which no replica was missing:

| Time (UTC) | Failed key reads | Missing replicas of the proxy, Authentik and the tunnel | New alerts for these three |
| --- | --- | --- | --- |
| 2026-12-21, 12:04 to 13:25 | About 25,700 | Not known, because Prometheus stopped at 12:08Z | None |
| 2026-12-22, 19:25 | 30 | 0 | None |
| 2026-12-23, 09:24 | 117 | 0 | None |

Most other periods came with a restart, or Prometheus had no samples. The proxy keeps the last keys, so a visitor with a valid token kept access.

`ArgoCDAppStuck` counts an Application once, so a standing fault hides the next one. A dangling route kept the edge Application Degraded for at least six days, until [11847d45ee](https://github.com/jomcgi-org/homelab/commit/11847d45ee664701e8097aa5148a5daaaec01e8c) removed it on 2026-12-22.

CI runs the sign-in flow against a test issuer when a pull request changes the edge ([factory-edge-runtime.yml:3-12](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/.github/workflows/factory-edge-runtime.yml#L3-L12)). That test cannot see a live secret or a live setting. The severity is Medium because a lost pod does raise an alert, no data is at risk and the factory keeps running.

**Fix.**

1. Scrape the metrics port of the edge proxy. Add the scrape job, the egress rule and the ingress rule together ([prometheus.yml:1-3](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/platform/prometheus/resources/prometheus.yml#L1-L3)).
2. Add an alert for failed key reads that last 5 minutes. A short period, as in the last two rows of the table, does not fire it.
3. Add an alert for token requests that Authentik refuses while no sign-in succeeds.
4. Put the first repair step in the text of both alerts.
5. Run only the copy step of the secret job on a schedule ([secret_init.py:137-152](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/platform/authentik/resources/secret_init.py#L137-L152)). The full job also makes each key that the source lacks, and a new key causes the same fault.

For step 3, do not use the counter `oauth_failure` alone. It also counts a background request with an expired session.

Rollback: revert the pull request. Check: write rule tests for both alerts. Make the test issuer refuse a wrong client secret, because it accepts each one now ([issuer.py:83-95](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/platform/edge/tests/oidc/issuer.py#L83-L95)). Then set a wrong secret in the edge test cluster and confirm that the refusals rise.

## Trust boundaries as designed

The diagram shows the main path only.

```mermaid
flowchart LR
  browser["Browser"] -- "opens HTTPS" --> tunnel["Cloudflare Tunnel"]
  hook["GitHub webhook"] -- "sends a signed POST" --> tunnel
  tunnel -- "forwards to one port" --> edge["Edge proxy (Envoy)"]
  edge -- "sends for sign-in" --> auth["Authentik"]
  edge -- "adds identity headers" --> app["Published workload"]
  pr["Pull request"] -- "passes two checks and the queue" --> main["Branch main"]
  main -- "Argo CD syncs" --> app
  app -- "supplies data" --> publisher["Publisher job"]
  publisher -- "applies label rule and secret scan" --> mirror["Mirror job"]
  mirror -- "copies to R2" --> data["Public data host"]
  data -- "feeds each site build" --> site["jomcgi.dev"]
```

At the pinned commit, [THREAT-MODEL.md](../THREAT-MODEL.md) still described factory v1. [#10595](https://github.com/jomcgi-org/homelab/pull/10595) (HOME-2505) corrected the page on `main` at 09:48Z.

## Controls that held

Each row is a rule for new work, with the place that enforces it today.

| Rule | Enforced by | What the check showed |
| --- | --- | --- |
| Only named peers reach a published port | [baseline.yaml:8-21](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/platform/network-policy/resources/baseline.yaml#L8-L21) | The cluster denies traffic by default. Live policies give each published port to the edge proxy and named workloads. |
| Only the edge proxy writes an identity header | [_oidc.tpl:45-67](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/platform/edge/chart/templates/_oidc.tpl#L45-L67) | Envoy removes a copy from the client, verifies the token and writes the header. All 25 live security policies are accepted. |
| An operator sign-in at the gateway ends after 10 minutes | [_oidc.tpl:34-39](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/platform/edge/chart/templates/_oidc.tpl#L34-L39), [factory-auth.yaml:119-122](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/platform/authentik/chart/factory-blueprints/factory-auth.yaml#L119-L122) | The operator client has no refresh token, so its sessions go back to Authentik. |
| Edge objects have one owner | [policies.yaml:136-160](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/platform/edge-admission/resources/policies.yaml#L136-L160), [255-431](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/platform/edge-admission/resources/policies.yaml#L255-L431) | Seven live admission policies deny a foreign route or Envoy object. An evaluation error also refuses the change. |
| A webhook needs a valid signature | [github-hooks-route.yaml:30-34](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/platform/edge/chart/templates/github-hooks-route.yaml#L30-L34), [main.go:222-245](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/connector/cmd/github-receiver/main.go#L222-L245) | One path accepts POST only. The receiver checks size, HMAC-SHA256, delivery ID and repository before it stores an event. |
| Caches keep no private answer | [grimoire-route.yaml:57-65](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/platform/edge/chart/templates/grimoire-route.yaml#L57-L65), [nginx.conf:42-43](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/platform/t3/resources/nginx.conf#L42-L43) | The Grimoire API, the T3 relay and the share links send `private, no-store`. |
| A share link needs Joe and ends | [share.go:14-34](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/discord/share.go#L14-L34), [66-90](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/discord/share.go#L66-L90) | Joe confirms the exact message within 10 minutes. A link lives from 1 minute to 7 days. |
| A private or security issue stays off the public site | [rule.json:1-4](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory-storyboard/publishrule/rule.json#L1-L4) | The live manifest had 1,367 issues at 06:33Z. None had a withheld label. No title or description held a private address or a home path. |
| One job identity holds each public bucket credential | [_mirror_admission.tpl:23-60](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/shared/helm/factory-library/chart/templates/_mirror_admission.tpl#L23-L60) | 18 live policies cover six mirrors. They deny every other pod that names the credential. |
| A factory pull request has a fixed text | [activities.go:280-295](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/v2/worker/author/activities.go#L280-L295) | [#10560](https://github.com/jomcgi-org/homelab/pull/10560) is the only pull request of Factory v2. Its title comes from the issue, and its body has the two fixed lines. An app added a badge below them. |
| The broker checks a caller before it gives a GitHub token | [main.go:436](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/broker/cmd/broker/main.go#L436), [458](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/factory/broker/cmd/broker/main.go#L458) | Kubernetes TokenReview names the caller. The broker accepts only the ServiceAccounts in its config. |
| A file, archive, Git or image download names its content | [MODULE.bazel](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/MODULE.bazel), [uv.lock](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/uv.lock), [pnpm-lock.yaml](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/pnpm-lock.yaml) | Each `http_file`, `http_archive`, `new_git_repository` and `oci.pull` in `MODULE.bazel` names a hash, a commit or a digest. Lock files hold a hash for 249 Python files, 519 npm packages and 154 image packages. |
| A new npm package waits and runs no script | [pnpm-workspace.yaml:33](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/pnpm-workspace.yaml#L33), [package.json:12](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/package.json#L12) | The pnpm resolver refuses a version younger than 3 days. Install scripts are off. |
| A workflow uses GitHub's own actions by commit | Repository Actions setting | All 11 uses name a full commit SHA. GitHub refuses other publishers. |
| The sync healer repeats a sync and changes nothing else | [healer-admission.yaml:26-38](https://github.com/jomcgi-org/homelab/blob/cfa9e1880366cc10c6f36b2c8eae3a8f6b6872a1/projects/home-cluster/platform/argocd/chart/templates/healer-admission.yaml#L26-L38) | The live policy needs an unchanged spec, an enrolled Application and no prune. |

## Method and limits

- The audit read the pinned source, live objects, logs, metrics and GitHub settings. It changed nothing and ran no exploit.
- At 07:14Z it sent one anonymous `HEAD /` to each of the 14 hostnames. Ten answered with the sign-in. Authentik opened its login flow, the kube API answered 401, and the webhook receiver and the public weather connector answered 404 on `/`.
- Refused sign-ins and failed key reads come from the proxy log in Honeycomb. Missing replicas come from Prometheus, which keeps seven days.
- Longer periods of failed key reads on 2026-12-15 and 2026-12-20 have no Prometheus samples. This page does not use them as evidence.
- This page gives no all-clear for a part that it does not name.
