# Factory landing

Joe's factory front page at `factory.jomcgi.dev`: tasks needing him, work
in flight, the ten latest merges, then tool links. The factory edge performs
Authentik sign-in before serving it. ArgoCD lives at
`factory-argocd.jomcgi.dev` and keeps its own OIDC sign-in behind the edge.

`web/` is an independent Vite/React package, with Astryx core and the neutral
theme pinned to 0.7.11. `web/src/palette.generated.css` is a copy of the
[generated site palette](../shared/design-system/tokens/survey/astryx-palette.css),
and `palette_test` fails when the two differ. `web/src/palette.css` has the
font, corner and shadow values. The app and image have no monolith build
inputs. From `web/`:

```sh
pnpm build
pnpm typecheck
pnpm test
```

Bazel builds `//projects/factory-landing/web:build` and layers the static
output into `//projects/factory-landing:image`. `apko.yaml` and its lock
own the nonroot Node runtime. `GET /api/status` proxies the connector's fixed
`CONNECTOR_STATUS_URL` without credentials or visitor headers (two-second
timeout, generic 503). The page refreshes every 30 seconds; tool links work if
status fails. CI publishes the image and chart and pins the chart version.
The [factory chart](../factory/chart/templates/connector-status.yaml) owns the
`factory-connector-status` Service and the `factory-landing-status` Cilium ingress
policy. The landing chart supplies the egress policy that lets landing pods reach
the connector on TCP port 8082. Its [render test](chart/landing_test.py) checks
that both factory-owned resources are absent and verifies the private route.

Validate with `ci`; PR CI covers factory guests without the local toolchain.
Live acceptance after rollout: an anonymous `/` redirects to Authentik;
sign-in shows HOME-20 to HOME-23 (assigned to member `joe`, no delegate) under
Needs you, live work under In flight, recent merges under Shipped recently, and
the five tools; the ArgoCD link signs in at its hostname. See
[the factory architecture](../factory/ARCHITECTURE.md#factory-front-page).
Keep the Authentik admin/setup 403/404 probes and the edge's
`/oauth2-sentinel` 404 unchanged.

The CSP allows `connect-src 'self'` and keeps `style-src 'self'`. The app uses
the neutral theme's `/built` export and imports its `theme.css` into the Vite stylesheet. In
[Astryx 0.7.11's Theme](https://github.com/facebook/astryx/blob/v0.7.11/packages/core/src/theme/Theme.tsx),
`useThemeStyleInjection` returns immediately for `__built` themes. The
`csp.test.tsx` regression test checks that rendering this page creates no
inline style elements or attributes, so no inline hashes or
`'unsafe-inline'` exception is needed.

## Transferring connector status ownership (HOME-363)

Both Applications automatically sync the chart pins from CI writeback.
During the transfer, factory-landing has automated pruning disabled. If it
syncs first, the live Service and ingress grant survive removal from its
desired manifests. The factory sync adopts both in place. If factory syncs
first, the new landing chart relinquishes the objects when its pin advances.
Avoid a manual pruning sync during the handoff.

After software-factory syncs the new factory chart, inspect the live objects:

```sh
kubectl -n factory get service/factory-connector-status \
  ciliumnetworkpolicy/factory-landing-status -o yaml
```

On **both** objects, verify that the Argo CD tracking ID names software-factory
and that the sync options include Prune=false. Verify the signed-in landing page
loads /api/status. After both Applications reconcile at their new pins and the checks
pass, remove the handoff patch from `deploy/kustomization.yaml` so Argo CD
can resume cleaning up obsolete landing resources. Recheck the signed-in `/api/status`
after the root Application applies that change.

With automated pruning restored, rolling back to a landing pin that omits the
disruption budget removes it on sync.

For rollback, pause software-factory auto-sync first. Restore and sync the
previous landing chart that renders both objects. Verify factory-landing owns
both live objects before restoring the previous factory pin and resuming its
sync. If the factory pin is lowered first, the live Prune=false annotations
keep the Service and ingress grant available while the landing chart resumes
ownership. Check /api/status again after both Applications reconcile.

Needs you displays five tasks per page. For tasks with choices, the server
accepts a confirmed same-origin decision and sends the displayed revision to
the connector with a projected `factory-decide` token. Set the landing chart
value `joeAuthentikSubject` to Joe's verified `sub` for the factory-edge OIDC
client. The gateway supplies that claim in `X-Runbook-User`. An empty value
disables decision submissions.
