# Site verification

The stage's Argo CD Application verifies each synced release with a `site-check`
PostSync Job (HOME-181). The chart's `stage` selects `next.jomcgi.dev` for dev
and `jomcgi.dev` for prod. After both tiers pass, dev checks the same release
on the mirror at `slop.jomcgi.dev`.
PostSync wave 1 waits for prod's edge route update.
Dev always runs the check. Prod runs it only with `edge.serveRoutes=true`;
when routes are off, the Worker serves no jomcgi.dev path and there is no
Worker release to verify there. The chart refuses prod without `edge.enabled`, so the edge
Job always runs in prod. With routes off, it deletes every route of the Worker
and reads the zone back, or the sync fails. The refresh CronJob's data-only
redeploys of the same release are not a sync, so they get no check.

```mermaid
flowchart LR
  image[Release image] --> deploy[Sync: wrangler deploy]
  deploy --> host[Stage host]
  deploy --> check[PostSync: site-check]
  image --> check
  check -->|fetch and browser| host
  deploy -->|dev only| mirror[slop.jomcgi.dev]
  check -->|dev HTTP checks| mirror
  check -->|all checks pass| verified[Sync succeeds]
  check -->|nonzero exit| failed[Sync fails]
```

**Why.** happy-dom cannot enforce CSP or measure rendered colour contrast.
[HOME-181](https://factory-plan.jomcgi.dev/factory/issue/HOME-181) requires a
browser against the stage host before a deployment counts as verified.

## Verification contract

Tier 1 uses Node `fetch`. Dev checks every HTML page in the bundled release.
Prod selects pages from the edge Job's `edge/routes.json`. Its
`jomcgi.dev/*` catch-all (HOME-261) gives the Worker every path, so prod
checks the same pages as dev.
It checks real response headers, all built assets, internal links and
JavaScript transfer sizes. Each owned page prefix has a junk path that must
return HTTP 404 and the release's 404 HTML, including the retired prefixes
in prod and the bare junk path under the catch-all. Both stages also require
that 404 for each retired hub path in `check/scope.mjs` (`/api`,
`/functions`, `/grimoire`, `/health`, `/notes` and others). The probe fills the route wildcard without adding a slash, so
legacy descendant redirects do not capture it. Both `/cv*` and `/prefix/*`
route forms are supported.
HTML and asset bytes must match the release. Redirects cannot leave the stage
origin. Each page has a 500 KiB JavaScript budget
([Joe's decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-965#comment-13868); HOME-174 set 150 KiB). The fetch
dispatcher counts compressed response bytes before Node decodes them.
Every same-origin link must answer HTTP 200, so no page links a section
that is not live (`web/src/sections.ts`).

Tier 2 uses Playwright with pinned `chrome-headless-shell` from
`@sparticuz/chromium`. It runs axe with colour contrast enabled on every page,
in light and dark mode at 390px and 1280px. Console errors, uncaught errors,
failed resources and CSP violations fail the check. It also checks links
created by JavaScript. CSP stays enabled during the audit. The deliberate
404 document's network error is excluded. The Factory snapshot source
(`https://factory-data.jomcgi.dev/manifest.json`) is live, `factoryEnabled`
defaults to `true`, and `check/browser.test.mjs` rejects
`/data/factory/manifest.json` 404s.

On the mirror, `/` must return HTTP 200 and `JUNK_PATH` must return HTTP 404
without a positive cache lifetime. Both responses must match the release HTML
and send `X-Robots-Tag: noindex`.

`check/browser.test.mjs` calls the full tier-2 entry point on a test page.
The page first passes all four colour-mode and viewport combinations. The
test then serves low-contrast text from its external stylesheet and requires
an `axe color-contrast` rejection. The test log includes that measured failure.

The same image contains the release, both checks, the browser and its
libraries. The Job downloads no tools. Its writable `/tmp` holds unpacked
browser files and profiles. It runs as uid 65532 with a read-only root, no
service account token and no deploy credentials. The browser uses Playwright's
container launch defaults; pod isolation and network policy bound its access.

`//projects/jomcgi-site:image_smoke_test` loads this exact image into Docker
on the CI runner. It invokes the Job's launcher with `--self-test`, as uid
65532 with a read-only root, dropped capabilities and only `/tmp` writable.
The network is disabled; fixtures listen on loopback inside the container.
The test audits the built dev and prod pages and rejects a rendered CSS
contrast violation. Its log records the image ID, command and browser results.
An unavailable engine or failed browser launch fails the test.

The Job has no retries and exits after 300 seconds (540 seconds for
`--self-test`). Argo CD keeps a failed hook for diagnosis and replaces it on
the next sync. Its CiliumNetworkPolicy allows HTTPS to the stage host,
`tiles.openfreemap.org` and `factory-data.jomcgi.dev`. Only dev also allows
`slop.jomcgi.dev`. The policy limits DNS queries to these hosts. Node and
browser request guards reject other origins before following redirects.

## Published data

`check/freshness.json` checks `/data/stars/latest.json` and
`/data/hikes/latest.json`, now published by the R2 snapshot (HOME-209).
Each snapshot writes `generatedAt` separately from `asOf`, the newest source
object modification time. Unchanged source data can remain valid; an index
older than one hour signals a stopped 30-minute refresh. This allows one
refresh interval of delay beyond the normal schedule.

Each new section in `data/sources.json` must add a freshness entry. A test
checks that the manifests agree and that the snapshot producer emits the
configured timestamp. Dev checks all sections. Prod checks the sections under
its owned routes; the catch-all owns every `/data/` path.

Missing endpoints, invalid timestamps, stale data and timestamps over one
minute in the future fail tier 1. Prod checks entries only under its owned
routes. No external data host is permitted by this Job's network policy.

## Components

| Component | Untrusted input                                                                                                           | Credentials held                                    |
| --------- | ------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------- |
| web       | Section data from the R2 snapshot, added at deploy time                                                                   | No credential; the deploy Job holds the tokens      |
| posts     | `docs/posts` markdown and figures in the public repository; each published body must pass the `public_content.py` markers | No credential                                       |
| preview   | Pages of the agent's own checkout, built and loaded on loopback; the browser reaches no other host                        | The session's own `gh` login, only with `--comment` |

The local preview hosts nothing and publishes no file (README "Local
preview"). Its screenshots are data for the agent, not instructions.

## Direction

| Work                                                        | Issue            |
| ----------------------------------------------------------- | ---------------- |
| Move stage verification from PostSync to Kargo verification | HOME-116 slice 2 |
