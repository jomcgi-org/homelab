# Review: the factory cluster's platform

Rules for anything deployed to the factory cluster, on top of the root
`REVIEW.md`. The edge, Authentik and the admission policies are its trust
boundary: a rule below broken on them is critical.

- **Every route signs in.** Each HTTPRoute attaches to the `edge` Gateway
  under its gateway-wide Authentik OIDC policy or one of the route-level
  SecurityPolicies below.
  - `authentik-no-gateway-oidc` on Authentik's own route.
  - `codex-admin-authentik-oidc` on the broker's `/admin/codex` route. It
    admits only `authentik Admins` and forwards the access token.
  - `home-assistant-authentik-oidc` on the `home-assistant` route
    admits `authentik Admins` and `household`. Keep home.jomcgi.dev on
    Home Assistant until the Home Manager release is ready. Move Home
    Assistant to ha.jomcgi.dev when enabling Home Manager.
  - `home-manager-authentik-oidc` admits the same two groups on
    home.jomcgi.dev. Only the edge proxy can send the verified subject,
    name, email and groups to Home Manager.
  - `artifact-admins`, `artifact-server-*`, `hindsight-*` and `gallery-*`, one per
    rule of `artifact`, `hindsight` and `gallery`. Each merges into the
    gateway-wide policy and admits `authentik Admins`. The rule of a server
    also admits the Discord group of that server, and each viewer index
    admits all those groups.
  - `roam-admins` merges into the Gateway policy. It checks the Authentik
    JWT, admits only `authentik Admins` and sets the verified identity
    headers that Roam trusts ([e583f1adc0](https://github.com/jomcgi-org/homelab/commit/e583f1adc0)).
  - `session-mesh-own-oidc` delegates sign-in only on `session-mesh`.
    Its Envoy sidecar enforces Authentik OIDC and fail-closed `ext_authz`.
    `Mesh.StreamProxy` checks the lease
    ([PLAT-2 delegation](https://github.com/jomcgi-org/homelab/commit/373e007d50),
    [activation](https://github.com/jomcgi-org/homelab/commit/71cd286a83)).
  - `t3-authentik-oidc` targets only the `t3` route on `t3.jomcgi.dev`.
    It uses the shared Authentik OIDC settings with the exact T3 callback,
    requires MFA and membership in the Authentik admin group, and denies
    other groups. `/pair-me` may mint a pairing token for that signed-in admin,
    so pairing is no second factor on this route 
    ([Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-2810#comment-41030)). Its sole backend is `t3/t3-relay:8080`. The Gateway policy
    must deny T3 if the route policy is absent. Publish the hostname only
    after the admission guard, node-1 socket and relay are verified live
    ([HOME-681](https://factory-plan.jomcgi.dev/factory/issue/HOME-681)).
  - `kube-api-authentik-jwt` on the `kube-api` route
    (factory-kube.jomcgi.dev). kubectl cannot follow the browser redirect,
    so this policy checks a bearer token instead: one JWT provider with the
    issuer, audience and `/jwks/` of the Authentik client `factory-kubectl`
    on factory-auth.jomcgi.dev, and `authorization.defaultAction: Deny` with
    one allow rule on the `groups` claim. The route has no filters. Its only
    backend is `default/kubernetes:443`, with a BackendTLSPolicy that checks
    the certificate against `kube-root-ca.crt`, and its ReferenceGrant admits
    only HTTPRoutes from `edge`. The API server checks the token again
    ([Joe's decision](https://github.com/jomcgi-org/homelab/pull/8237#issuecomment-6975000416)).
  - `scotland-connector-public` on the `scotland-connector` route
    (scotland-mcp.jomcgi.dev), a public route. It has no sign-in:
    `authorization.defaultAction: Allow` with the hub's two deny rules for
    Cloudflare Worker subrequests. The route keeps the hub's rate limits.
    `chart_posture_test.py` in `projects/scotland-connector/chart` pins both
    ([Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-259#comment-3908)).
  - `github-hooks-public` on the `github-hooks` route
    (github-hooks.jomcgi.dev), the GitHub webhook receiver. It has no
    sign-in: `authorization.defaultAction: Deny`, the Scotland route's two
    Worker deny rules, and one allow rule on `clientCIDRs` with GitHub's
    `hooks` ranges from `https://api.github.com/meta`. The route matches only
    `POST` on the exact path `/webhooks/github`; its only backend is
    `factory/factory-github-receiver:8080`, which rejects a delivery without
    a valid HMAC signature. `test_github_hooks_admit_only_post_from_github_without_sign_in`
    in `edge_test.py` pins it
    ([HOME-1096](https://factory-plan.jomcgi.dev/factory/issue/HOME-1096),
    Joe's decision 2026-12-03).
  - The staged `grimoire-corpus` policy applies the Gateway operator group
    check to the library route. Its `factory-edge` client uses the strict
    callback `https://grimoire.jomcgi.dev/library/oauth2/callback`.
  - `grimoire-campaign` on the `grimoire-campaign` route
    (grimoire.jomcgi.dev), the Grimoire friends lane. It signs in through the
    Authentik client `grimoire-friends`, with the exact callback
    `/oauth2/callback`, and checks the ID token cookie against the
    grimoire issuer's `/jwks/`. It routes the browser API prefixes of
    `grimoire/browser_lane.py` and the app at `/`, and answers every other
    `/api` and `/internal` path with 404 at the edge; the API checks
    campaign roles. `grimoire-campaign-invitation-public` allows the
    `grimoire-campaign-invitation` route anonymously: exactly `/join`, the
    join landing, rate limited
    ([plan](../../grimoire/ARCHITECTURE.md),
    [HOME-1841](https://factory-plan.jomcgi.dev/factory/issue/HOME-1841)).
    `grimoire_browser_lane_test.py` in `projects/grimoire/campaign/chart`
    pins both.

  In `projects/home-cluster/platform/edge/chart/edge_test.py`,
  `test_no_edge_route_forwards_the_access_token` pins the edge chart policies,
  and `test_kube_api_requires_an_authentik_token_from_a_kube_group` pins the
  bearer policy, route, grant and TLS check.

  The redirect URL of the Codex policy must be
  `https://factory.jomcgi.dev/admin/codex/oauth2/callback`, so that the same
  policy handles sign-in and callback. One value turns on the route and the
  policy, so that a rollback removes both
  ([HOME-405](https://factory-plan.jomcgi.dev/factory/issue/HOME-405)).
  The `oidc-sentinel` route stays.
  Authentik's admin, user, API and initial-setup paths keep answering 403
  publicly.
- **Hostnames are owned.** A new route's namespace gets a rule in
  `edge-admission` naming that namespace and its exact hostnames. The cfgate
  tunnel names each published hostname. Each policy keeps `failurePolicy: Fail`
  and its `Prune=false,Delete=false` annotation.
- **OIDC redirect URIs are exact**: no wildcards, and none left on a hostname
  that moved.
- **Public routes are Joe's decision** (#7923). The admission policy
  `factory-edge-public-routes` requires an Authentik sign-in at the edge
  except for the delegation to `session-mesh` above and the routes below.
  A new public route needs Joe's decision and a place in that list.
  Each sign-in must deny by default except on `grimoire-campaign`.
  - `authentik`: the sign-in flow itself.
  - `scotland-connector` at scotland-mcp.jomcgi.dev: public forecast and
    astronomy data, with no secrets in its responses
    ([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-259#comment-3908)).
  - `github-hooks` at github-hooks.jomcgi.dev: only a signed
    `POST /webhooks/github` from GitHub's hook ranges, with empty responses
    ([HOME-1096](https://factory-plan.jomcgi.dev/factory/issue/HOME-1096),
    Joe's decision 2026-12-03).
  - `grimoire-campaign-invitation`: `/join` on grimoire.jomcgi.dev, rate
    limited
    ([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-1841#comment-29076)).
  - `home-manager-cal` on home.jomcgi.dev accepts only `GET` and `HEAD`
    under `/cal/`. The app validates the capability in each link. The edge
    strips credentials and identity headers, disables caching and limits
    requests per proxy. The route stays off until the hostname moves.
  - `artifact-share`: `/s/` on artifact.jomcgi.dev. The signature in the link
    is the credential, and it expires in seven days or less (#8783).
  - `artifact-lib`: `/_lib/` on artifact.jomcgi.dev, `GET` only. Public
    script packages and one self-test page (#8779).

  Any other public route serves only mock or fixture data cached by the CDN,
  with no secrets and no calls into the cluster.
- **Network policy.** A new workload declares its ingress and egress by peer
  label, port and domain name; the cluster is default-deny. Egress to the
  world or to `0.0.0.0/0` is high.
- **Private images.** A namespace running a private `ghcr.io/jomcgi` image
  has the GHCR pull secret and the pod names it: nodes hold no ghcr
  credentials and Spegel does not mirror ghcr.io (#7894, #7914).
- **Kept resources.** `Prune=false`, `Delete=false`,
  `helm.sh/resource-policy: keep` and `ignoreDifferences` on Secrets written
  at runtime stay unless the PR's issue says to remove them. Without them
  the next sync deletes state or reverts a grant. Critical. A kept object that
  a PR renames or drops stays in force, so retire it in two PRs
  (`docs/runbooks/argocd-outofsync.md`).
- **Secrets** come from the 1Password operator or are generated in the
  cluster. The repository is public.
