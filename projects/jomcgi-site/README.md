# jomcgi.dev site

The public jomcgi.dev site as static files on Cloudflare (HOME-174). An
assets-only Worker serves the pages, so no script runs for any request.
Serving costs nothing, a crawler cannot cause per-request charges, and no
public request reaches a cluster. Sections move here one path at a time.

```
web/ (Astryx pages) ──vite, pre-render──► dist ──┐
wrangler/ (pinned CLI) ──────────────────────────┤
data/ (R2 snapshot) ─────────────────────────────┤
wrangler.jsonc, run.sh ──────────────────────────┴─► image
image ─► run.sh (Sync hook Job, and refresh CronJob every 30 min):
           copy site to /tmp ─► snapshot R2 into dist/data ─► wrangler deploy --env <stage>
  dev  → Worker jomcgi-site-dev on next.jomcgi.dev
  prod → Worker jomcgi-site, then the edge Job (PostSync):
         edge/routes.json + edge/cache-rules.json ─► zone jomcgi.dev
```

## Layout

| Path             | What                                                                                                                          |
| ---------------- | ----------------------------------------------------------------------------------------------------------------------------- |
| `web/`           | The Astryx app: one HTML entry per page, the nav and section list in `src/sections.ts`, hosting headers in `public/_headers`. |
| `wrangler.jsonc` | The Worker, its assets and the dev host. Prod lists no routes.                                                                |
| `data/`          | The data snapshot: `sources.json` and the tool that copies them into the site before each deploy (HOME-209).                  |
| `edge/`          | The prod Worker's routes and the zone's cache rules, and `apply`, which makes Cloudflare match them (HOME-192).               |
| `wrangler/`      | The pinned `wrangler` CLI, packaged as image layers by rules_js.                                                              |
| `check/`         | The two verification tiers, bundled browser and regression tests (HOME-181).                                                  |
| `apko.yaml`      | The deploy image: bash and busybox for the rules_js launcher, CA roots, and Node's C++ runtime.                               |
| `chart/`         | The Sync deploy Job and PostSync verification Job, with separate network policies and credentials.                            |
| `deploy/`        | The stages' Argo CD Applications: `application.yaml` (dev) and `application-prod.yaml` (prod).                                |

## Contracts

- **URLs.** A section has one top-level prefix (`/hikes`). No page links it
  until it goes live here (`live: true` in `src/sections.ts`).
  `jomcgi.dev/*` in `edge/routes.json` sends every apex path to the Worker
  (see "Catch-all" below). The section patterns beside it are older and add
  nothing now. The edge Job deletes each route of Worker `jomcgi-site` that
  is not in the file.
  `wrangler` cannot do this: with a zone-scoped token it adds routes but never
  deletes them, so the prod env lists none. Cloudflare matches a route against the
  whole URL, query string included, so a pattern ends in `*` (`jomcgi.dev/cv*`
  also serves `/cv?ref=x`). An exact pattern is allowed only with a reason in
  `exactBecause`. A test keeps every pattern on the apex host, because the
  zone's other hostnames belong to other services.
- **Rollback.** Lower `targetRevision` in `deploy/application-prod.yaml` to a
  chart that prod served before, and change nothing else. The deploy Job
  publishes the older Worker, then the edge Job applies the older routes. A
  section that the older Worker lacks answers 404. A chart with this change
  (HOME-2714) can keep its last good Factory story while it is live ("Kept
  Factory story" below). A chart without it cannot. No chart brings an older
  story back in a rollback, so the older build must be able to read the story of
  today. If it cannot, the Overview and Metrics pages say "Story not available." On a chart
  with this change, the sync passes, and each refresh then fails. So first turn
  off the flag of each field that the older build does not know, in
  `projects/factory-storyboard/chart/values.yaml`. Below 0.275.13, the flags are
  `PUBLISH_ISSUE_INDEX` and `PUBLISH_USAGE_STATS`. When the storyboard chart
  with these values is live, wait for one publisher cycle and one site copy,
  about 40 minutes from that time. Never go below 0.165.6. While
  the Scotland API cache is on, go to its staged image first (see "Scotland
  API cache" below).
  Leave `edge.serveRoutes` on: with it off, the edge Job deletes all routes of
  `jomcgi-site`, and every jomcgi.dev path fails, because its old origin, the
  hub, is retired (HOME-262). Removing the Application does not delete the
  routes.
- **Zone rules.** `edge/cache-rules.json` is the whole cache-settings
  entrypoint. A live rule that is not in the file blocks the cache-rules
  write, so a dashboard rule is never lost; import it by PR. Routes and cache
  rules are independent halves: a blocked half changes nothing, the other half
  still applies, and then the edge Job fails and names what it skipped. Only
  the prod stage runs the edge Job (`edge.enabled`), because zone config is
  not per stage. The chart refuses prod without it, because only the edge Job
  deletes the Worker's routes. The "Monolith" rule must not set
  `respect_strong_etags`: Cloudflare does not compress a response whose strong
  ETag it keeps, so every page, script and data file on jomcgi.dev went out
  uncompressed, and the prod site-check failed the JS budget (HOME-437).
- **Scotland API cache.** The first merged image ships with `scotlandRollbackDigest: null`. Sync its published chart, verify the production Job pulled the image and completed read-back, and retain the chart pin. Record that image’s pullable SHA-256 digest in `edge/cache-rules.json` in a subsequent release to activate caching. Lowering the pin to the retained chart restores the Job that removes the managed rule by ID. The active Job needs zone WAF and rate-limit write access as well as cache-rule write access. The zone must support counting cached requests, including a shared 120-per-minute host counter per Cloudflare location in addition to the selector-specific limits. The Job installs the Scotland Worker denial and rate limits at the start of their respective phases and checks both before publishing cache eligibility. After PostSync succeeds, run these
  GETs from the same location. The second OpenAPI response should show
  `cf-cache-status: HIT`. With warnings enabled, the plan response should
  show `DYNAMIC` or `BYPASS`.

  ```sh
  base=https://scotland-mcp.jomcgi.dev/v1
  for path in openapi.json openapi.json 'plan?lat=57.19&lon=-3.83'; do
    curl -fsS -D - -o /dev/null "$base/$path" | grep -i '^cf-cache-status:'
  done
  ```

  To roll back, sync the staged image. Its Job deletes the matching Scotland rule by ID and preserves unrelated rules. After confirming cache removal, the Job deletes the three managed Scotland rate limits by ID and verifies their absence. Rollback needs zone rate-limit read and write access. The Worker denial and Envoy controls remain in force.
- **Pre-render.** `build.mjs` runs the Vite build, then renders each page
  with React at build time into its HTML entry, in place of `<!--ssr-->`.
  A page reads fully, with its preview tags, before any script runs, and the
  browser hydrates the same tree (`src/root.tsx`). `:prerendered_test` fails a
  built page whose root is empty, and a unit test fails a page whose
  hydration does not match its HTML. Each entry imports only its own page.
- **Data.** A section that shows changing data reads
  `/data/<section>/latest.json` on the site's own origin, then the
  content-named files it lists (`/data/<section>/v/<name>-<sha256:12>.json`).
  `data/sources.json` names each section's source objects in R2. Each index
  records snapshot time as `generatedAt` and source modification time as
  `asOf`; site-check rejects a snapshot older than one hour. For `stars`, the
  snapshot writes a six-site summary (`files.summary`) and stamps it into
  `stars.html` when that page exists (`data/stars-summary.mjs`, HOME-333).
  Site-check compares that page outside the summary markers and checks the
  stamped summary on its own.
  `run.sh` copies the site to `/tmp`, runs the snapshot (`data/`) to fill
  `web/dist/data`, then deploys the copy. The Sync-hook Job runs it on every
  sync and the `jomcgi-site-refresh` CronJob every 30 minutes, so data is at
  most one refresh interval plus one deploy behind R2. A kept Factory story is
  the exception (see "Kept Factory story" below). Each deploy carries its
  release (chart version and image digest) as its deployment message. A
  refresh deploys only while the live deployment is its own release: it
  checks at the start and just before deploying, and every step runs under
  `timeout -k`, so it ends within 240 seconds plus a 5-second kill grace. The hook re-checks for 300 seconds after its deploy and deploys
  again if a refresh replaced it, so the hook always deploys last and an
  older refresh never leaves an older release live; it then confirms its
  release is live (only its own label counts; "no deployment" does not),
  or fails the sync so Argo CD retries. Every check runs
  under a timeout. A failed check fails the refresh Job. A Worker with another
  release or with no deployment is a skip.
  A failed refresh has no retry: it waits for the next run of the schedule.
  A wrong digest or an invalid manifest of the new Factory data ends the run
  before the deploy, and the site stays as it is.
  Same-origin static assets need no
  CORS and cost nothing per request. HOME-178 planned a public bucket on
  `data.jomcgi.dev`; until it exists, this is the data path, and moving to it
  changes only the base path pages read.
- **Grimoire replay.** `/grimoire/chat` plays one recorded chat and calls no
  API (HOME-397). The page reads the transcript file only when the reader
  presses Play. `REPLAY_TRANSCRIPT` in `web/src/grimoire-data.ts` holds the
  file's same-origin address; while it is `null` the page says a replay is
  coming. `web/src/components/chat-replay-transcript.ts` states the file
  format (speaker label, display text and the delay before each turn) and
  rejects any other field. Both Grimoire pages are entries of a section that
  is not live, so the build skips them.
- **Caching.** `/assets/*` files are named by content hash and cached forever.
  A deploy serves new files at once, so routine releases need no cache purge.
  `factory-data.jomcgi.dev` is an R2 custom domain, not this Worker. Cloudflare
  caches by file extension and skips `.json`, so the "Factory data" cache rule
  (`edge/cache-rules.json`) makes its objects cacheable by their own
  `Cache-Control`: `immutable` for content-named files, 60 s for `manifest.json`.
- **Performance.** Each page's initial JavaScript must stay under 500 KiB
  gzipped. `budget.mjs` measures it, `:budget_test` runs it on the build, and
  a unit test proves it fails an over-budget page.
- **Accessibility.** Pages have no axe violations in happy-dom, and the colour
  tokens in `src/palette.generated.css` and `src/palette.css` meet WCAG
  contrast in light and dark modes.
  The PostSync check runs axe with colour contrast enabled in a real browser,
  with the deployed CSS and CSP, in both colour modes (HOME-181).

## Kept Factory story

The snapshot checks each new Factory object against the schema of its own build
(HOME-2714). When one does not fit, the release can keep all the Factory data
that the site has. The job reads that data from the site (`/data/factory/`):
first the manifest, then its objects. Stars and Hikes refresh in the same run,
but a run that deploys nothing leaves them old too. "Names" are the goals,
issues and sessions of the manifest that the site has, and its age is the time
of the run minus its `generatedAt`:

| New data | Data of the site                   | Names in the new manifest | Age                                 | Factory data of the release | Sync     | Refresh                 |
| -------- | ---------------------------------- | ------------------------- | ----------------------------------- | --------------------------- | -------- | ----------------------- |
| fits     | not read                           |                           |                                     | new                         | as usual | as usual                |
| misfit   | fits                               | all                       | 23 h or less                        | kept                        | as usual | fails after the deploy  |
| misfit   | fits                               | one or more gone          | any                                 | new                         | as usual | fails after the deploy  |
| misfit   | fits                               | all                       | over 23 h                           | new                         | as usual | fails after the deploy  |
| misfit   | fits                               | all                       | dated more than 5 min after the run | new                         | as usual | fails after the deploy  |
| misfit   | none, or this build cannot read it |                           |                                     | new                         | as usual | fails after the deploy  |
| misfit   | the read of the manifest fails     |                           |                                     | new                         | as usual | fails after the deploy  |
| misfit   | the read of an object fails        | all                       | 23 h or less                        | sync: new. Refresh: none    | as usual | fails before the deploy |

- **Refresh.** "Fails after the deploy" is exit code 20. When another release
  became live during the run, the check just before the deploy stops the
  refresh: it deploys nothing and ends with 0.
- **Age.** The job keeps a story only while it is 23 hours old or less at the
  time of the run. With a refresh each 30 minutes, a kept story leaves the site
  about 24 hours after its `generatedAt`.
- **Withdrawal.** A name that the publisher withdraws leaves the site with the
  next copy that a run deploys. This is also true during a misfit, and when the
  job cannot read the manifest of the site. A text that changed inside an object
  that keeps its name can stay while the story is kept.
- **Log.** One line starts with `factory:`. It gives the kinds, the counts, the
  first rule of the schema and what the release got. It has no name and no value.
- **Repair.** Promote a chart that reads the new field, or turn off the flag of
  that field in the publisher. Until then each refresh fails, so that the alert
  stays.
- **Before a new field.** A chart without this check copies a story that its
  pages cannot read. So before the publisher adds a field, promote a chart that
  has the check or reads the field.

## Blog

The HOME-198 migration serves the index and every manifest post as static
HTML at its existing URL. The [post manifest](web/hub/src/lib/public/posts/posts-manifest.json)
is the content source; markdown, titles, summaries, dates and tags are
read from it without a runtime request.
[`posts/gen_posts_manifest.py`](posts/gen_posts_manifest.py) writes it from
the `public: true` posts in `docs/posts`; the Format stage runs it.
`web/hub/` keeps the files that this site took from the retired hub frontend
(HOME-262), at their hub paths.

```text
hub manifest + shared markdown renderer + original Svelte figures
  -> web/blog-content.mjs (build-time HTML and figure CSS)
  -> virtual:blog/<slug> -> each registered page
  -> web/build.mjs -> dist/blog.html and dist/blog/<slug>.html
```

[blog-content.mjs](web/blog-content.mjs) calls the shared `renderDoc` and
server-renders all nine original inference figures. It moves their numeric
inline dimensions into CSS. [vite.config.ts](web/vite.config.ts) takes an
HTML input for every manifest slug; [build.mjs](web/build.mjs) fills each
entry from [pages.tsx](web/src/pages.tsx) before it is shipped.

| URL                       | HTML entry                                                | Page module                                                                |
| ------------------------- | --------------------------------------------------------- | -------------------------------------------------------------------------- |
| `/blog`                     | [blog.html](web/blog.html)                                      | [blog-page.tsx](web/src/blog-page.tsx)                                           |
| `/blog/homelab-walkthrough` | [homelab-walkthrough.html](web/blog/homelab-walkthrough.html)   | [blog-homelab-walkthrough-page.tsx](web/src/blog-homelab-walkthrough-page.tsx)   |
| `/blog/ember-conformance`   | [ember-conformance.html](web/blog/ember-conformance.html)       | [blog-ember-conformance-page.tsx](web/src/blog-ember-conformance-page.tsx)       |
| `/blog/125b-on-a-4090`      | [125b-on-a-4090.html](web/blog/125b-on-a-4090.html)             | [blog-125b-on-a-4090-page.tsx](web/src/blog-125b-on-a-4090-page.tsx)             |

Each entry script imports its own page. The browser hydrates the rendered
HTML; the index applies `?tag=` and follows browser history. Add an HTML
entry, entry script and registered page when adding a manifest post.

The index is a list with one row for each post. Its tag filter shows only when
at least three tags each have two posts or more and fewer than all posts
(`filterTags` in [blog-shared.tsx](web/src/blog-shared.tsx)). An address with
`?tag=` works with no filter too.

A post ([blog-post.tsx](web/src/blog-post.tsx)) has the hero and the foot of
the house package. Its text is at most 68 characters wide, and a figure, a
table or a recording takes the full width. The list of its sections is a fold on
a phone and is open on a wide page, also with no script. The foot has the date,
the source file, the next older post, and Factory for a post with the tag
`factory` or Homelab for each other post. The walkthrough puts its four
figures after the text they explain. Its old section addresses still work.

[blog-embed.tsx](web/src/blog-embed.tsx) starts imports only after its Load
button is activated. Conformance loads `ConformanceReplay`; research and
coding load `QwenReplay` with their respective `qwen-replay.json` and
`agent-replay.json` recordings. The latter includes `CodeOutput` and
`DraftTrace`; research includes `IncidentGraph`. The components and recording
files are shared with the hub, without copied datasets. Playback, scrubbing,
graph interaction and the coding trace run locally after loading.

The automated checks below are wired in [web/BUILD](web/BUILD); target names
are relative to `//projects/jomcgi-site/web`.

| Contract                                                                                           | Evidence in the checkout                                                                                                                         | Bazel target        |
| -------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------ | ------------------- |
| Every manifest post has an emitted page, title, sections and index link                            | [prerendered.mjs](web/prerendered.mjs) opens the built HTML and compares it with the manifest                                                    | `:prerendered_test` |
| Original content, figures, tags and preview metadata; tag history navigation                       | [blog.test.tsx](web/src/blog.test.tsx), including all nine figures and the original title, description, canonical, Open Graph and Twitter values | `:test`             |
| The first screen of a phone has three titles; a row is one link; Back returns to the tag            | [blog-browser.mjs](web/blog-browser.mjs) opens the built index in Chromium                                                                       | `:blog_browser_test` |
| The words of each post stay as they are; its hero, its foot and the rule for the way on              | [blog.test.tsx](web/src/blog.test.tsx) has one digest for the words of each post                                                                  | `:test`             |
| A line of a post is short; section links, Back and a reload keep the place; the fold needs no script | [blog-browser.mjs](web/blog-browser.mjs) opens the built posts in Chromium                                                                        | `:blog_browser_test` |
| Intent loading, retries, disposal, play, scrub and graph interaction                               | The replay tests in [blog.test.tsx](web/src/blog.test.tsx) mount the shared components and run axe on the loaded embeds                          | `:test`             |
| Every route has its own entry and passes structural axe checks                                     | [a11y.test.tsx](web/src/a11y.test.tsx) enumerates all HTML entries and registered pages                                                          | `:test`             |
| Light/dark contrast, distinct replay keys, no inline styles or colour literals outside the palette | [contrast.test.tsx](web/src/contrast.test.tsx) checks the site, shared replay styles and generated figure CSS                                    | `:test`             |
| Every route stays under 500 KiB initial gzipped JavaScript                                         | [budget.mjs](web/budget.mjs) follows each built entry's initial imports, excluding deferred imports                                              | `:budget_test`      |

`edge/routes.json` includes the blog and shared asset patterns. The prod
edge apply job owns these routes; `wrangler.jsonc` lists no prod routes.
[sections.ts](web/src/sections.ts) marks Blog live. The `jomcgi.dev/blog*`
pattern covers the index, posts and `?tag=` queries under the route contract
above, and the catch-all covers them too. [apply.test.mjs](edge/apply.test.mjs)
checks these URLs.

## LLM leaderboard

`/llm-leaderboard` pre-renders the hub report. Its selector, charts and
sortable tables hydrate on intent or a linked `?m=` selection.
`/app/llm-leaderboard` and its descendants redirect with 301 responses.
The deploy image serves `web:build` through an assets-only Worker.

`hub-final:projects/model-bench` (deleted; tag `hub-final` keeps it) wrote the frozen snapshot at
`web/hub/src/lib/public/llm-leaderboard/leaderboard.json`.
The site imports it and the hub model through `web:hub_site_inputs`.

| Contract                                                        | Checks in `web/`                                                                                                                                                      |
| --------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Static HTML, redirects, deferred snapshot and 500 KiB JS budget | `:leaderboard_built_test` reads emitted files; `:budget_test` measures every route.                                                                                   |
| Content, metadata, hydration and input replay                   | `leaderboard.test.tsx` and `leaderboard-intent.test.tsx`.                                                                                                             |
| Palette-only paint and accessibility                            | `contrast.test.tsx`, component axe tests and emitted-HTML axe. `leaderboard-browser.mjs` adds full browser axe, including contrast, after selection and axis changes. |

`:leaderboard_browser_test` runs in PR CI against `:build`. The lockfile pins
Playwright and `@sparticuz/chromium`, including its browser, libraries and fonts.
From `web/`, run `pnpm build` and `pnpm test:browser` on Linux x64 with glibc.
No browser download is needed. `SITE_CHROMIUM_EXECUTABLE` optionally selects
a local browser. The check uses the production CSP at 390/1280 px in both
themes, delays the report chunk, checks hydration, and scans selections.
After dev deploy, verify the page, both legacy redirects and a linked
selection on `https://next.jomcgi.dev` before prod promotion.

## Build and test

From `web/`: `pnpm build`, `pnpm test`, `pnpm typecheck`, `pnpm budget`,
`node leaderboard-built.mjs dist`, `node prerendered.mjs dist`, `node marketplace.test.mjs dist`, and
`node scotland-built.test.mjs dist`, plus `node factory-built.test.mjs dist`.
The catalog check compares the built
file with the hub handler byte for byte. The Scotland build check reads the
emitted HTML with scripts disabled and compares its content and metadata
with the hub sources, runs structural axe checks, checks linked assets and
headers, and checks that all six exact routes have files in the build output.

After building the pages, run `pnpm test` from `check/` for both verification
tiers and their failure cases. On Linux with glibc, the tests use the bundled
headless shell. `SITE_CHECK_BROWSER` can name a local Chromium executable.
Run `ci test -- //projects/jomcgi-site/...` for Bazel checks. The
`image_smoke_test` target runs the release image under the Job's restrictions
and writes its image ID, command and browser results to the test log.

`/homelab` is one page, written by hand in `web/src/homelab-data.ts` and
rendered by `web/src/homelab-page.tsx`. It replaced the rendered Docs section:
per-project detail stays in the repository, and the page says what runs, how a
threat is contained and where to read more. It speaks at that altitude only.
It lists no findings, hostnames or tracker ids, and `src/homelab.test.tsx`
applies the markers that `public_content.py` rejects, plus a ban on tracker ids
and em-dashes, to every sentence the page prints. A test also checks each
project row has a known status and a repository link.

The data file holds the date someone last read the page against the repository
(`REVIEWED`). The built HTML never claims to be fresh: the browser reads the
age at view time and shows a notice after 90 days. A date-based test would block
unrelated pull requests, so the notice is the only check on age.

`/docs` and everything under it redirect to `/homelab` with 301
(`web/public/_redirects`). `jomcgi.dev/docs*` stays in `edge/routes.json` beside
the catch-all, so the Worker answers old links with the redirect. A blog post tagged with a retired project (`embervm`)
shows a notice that the project was retired, and the home page leaves such
posts out. `site-inputs.mjs` and `src/blog-shared.tsx` keep the same tag list,
and `src/blog.test.tsx` checks they agree.

From `web/`, `node homelab-built.test.mjs dist` (`web:homelab_built_test`) checks
the emitted page's headings and metadata, that no docs page is built, that the
sitemap lists `/homelab`, and that the redirects and routes are in place.
`node homelab-browser.mjs dist` (`web:homelab_browser_test`) checks the first
screen of a phone, the marks of the stages and the page with no script.

After building, `node browser.test.mjs` (`web:browser_test`) checks every HTML
entry at mobile and desktop widths in both colour modes, under the published
CSP. It runs axe including contrast, checks hydration and horizontal overflow,
and checks that each section address of `/homelab` is there. The browser
uses only local assets. Linux builds use the pinned browser and native
libraries, with fontconfig pointing at the actual `TMPDIR` extraction path;
set `CHROMIUM_PATH` to use an installed browser on another platform.

## House page check (HOME-2653)

`web:house_browser_test` opens the main pages of the built site in Chromium and
measures them with the [shared page check](../shared/design-system/check/README.md):
text size, touch size, contrast, dead space, clipped text and more, at 390 and
1360 px, light and dark. A page runs offline, under its policy in `_headers`,
with the factory fixtures and an invented forecast.

```mermaid
flowchart LR
  B[Built site and fixtures] --> C[Shared page check]
  C -->|faults of today| D{Equal to house-faults.json?}
  C -->|84 PNG files| O[Undeclared test outputs]
  D -->|a new fault| F[Fails: fix the page]
  D -->|a listed fault is gone| R[Fails: remove the line]
  D -->|yes| P[Passes]
```

[house-faults.json](web/house-faults.json) has one line for each fault that the
site had when the test began. It can only become shorter. A line has the page,
the width, the theme, the check, the kind of element and the value. It has no
count and no words, so a new post does not change it. These parts are cut from a
line ([house-faults.mjs](web/house-faults.mjs)):

| Part | Reason |
| --- | --- |
| The width of a touch target that is too low | The words of a link decide it |
| The start of a blank band, and the length of a cut | The words before it, or in it, decide them |
| StyleX and Svelte classes, and the hash of a `figure-` class | A build makes them from the CSS, and an element can have 40 |

When the test fails, it prints each difference and then the full new list. Copy
that list to the file only when it lost lines. Take it from a hosted run: the
fonts or the browser of another machine can give other heights.

The page list is in [house-browser.mjs](web/house-browser.mjs). Each chapter of
the homelab walkthrough has a line there, with its `#` address. A line can also
press a control first: Work with an issue in the sheet has one.
`web:walkthrough_browser_test` opens each state of each chapter at 320, 390 and
1360 px, and it allows no fault except the size of the brand link. It also
fails when a label of the service map lies over another mark, or when the active
box is out of view. The page of a dead link has a line at its own address,
`/404`. `web:small_pages_browser_test` opens it at an unknown address, also with
no script, and it prints the CV. It also proves that five pages have the ground
and the ink of their scheme before the script starts. These pages are not in the
list:

| Page | Reason |
| --- | --- |
| `/hikes`, `/trips`, `/scotland`, `/grimoire` | Other work owns their design |
| `/slop` | It is an unindexed drafts note, outside the move to the house design |
| `/blog/ember-conformance` and a later post | Two posts by name show the parts of a post, so a new post changes nothing here |

`web:house_pages_test` proves that the check can fail. It plants faults in an
invented site, and it tests the rules of the list.

## Stars (HOME-210)

`/stars` serves `web/stars.html` with the hub page's title and description.
`/app/stars` and its old probe subroutes redirect there with 301. The page,
the redirects and `/data/stars/*` move together in `edge/routes.json`. The
`/stars` rule in `_headers` allows the base map and blob workers
([header check](validation/stars-headers.md)). MapLibre's worker takes its CSP
from its own response, so the `/assets/maplibre-gl-worker-*.js` rule gives it
the tile host ([deployed maps](validation/maps-live.md)).

Forecast `asOf` is `fetched_at`. History `asOf` is the `lastModified` of
`history-map.json` in `latest.json` `sources`, read again at each refresh.
Both are stale after nine hours, three 3-hourly `stars-refresh` runs. Site
`generatedAt` is stale after 90 minutes. `data/stars-summary.mjs` writes the
six-site summary that `stars.html` shows before scripts run. The forecast,
MapLibre and its style load on arrival. History loads with the Historical
view. `web:stars_browser_test` runs
the compiled page in Chromium under the `/stars` policy, with full axe.

## HOME-206 acceptance checks

`:prerendered_test` checks the emitted home, crawler files and copied assets
through [home-built.mjs](web/home-built.mjs). Seven exact edge routes serve
them after promotion.

| Criterion | Requirement                                                                                                                                         | Evidence                                                                                                                                                                                                                                                                                                                                                                          |
| --------- | --------------------------------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| 1         | Same home text, portrait and clock; the links of the Key use `hrefFor`, and only a live section has a row (HOME-261).                       | [home-built.mjs](web/home-built.mjs) compares the emitted text and the order of the Key to the hub source, without the retired sections, checks the page structure, clock placeholder and original portrait bytes. [home.test.tsx](web/src/home.test.tsx) checks link migration and the clock across daylight saving.                                                                   |
| 7         | Copy the content, title, description, canonical URL, Open Graph and Twitter tags.                                                                   | [home-built.mjs](web/home-built.mjs) compares the emitted HTML with the original hub page and shared public origin. The latest post titles, dates and URLs must match the manifest.                                                                                                                                                                                               |
| 8         | Interactive parts hydrate. Large data or heavy code loads on intent through a dynamic import. Each route stays under the 500 KiB JavaScript budget. | [home-browser.mjs](web/home-browser.mjs) holds the built entry while checking static content, then proves hydration retains the original DOM. It checks the clock, the answers of the title block and the rows to a mouse, a touch and keys, the saved scheme, actual portrait network requests and canvas startup on keyboard/pointer intent, plus reduced motion. [budget.mjs](web/budget.mjs) measures every built entry for `:budget_test`. |
| 9         | No inline styles, colour literals or named colours outside the palette. No axe violations.                                                          | [contrast.test.tsx](web/src/contrast.test.tsx) checks source colours and tokens. [home-browser.mjs](web/home-browser.mjs) runs full axe, including colour contrast and visible labels, against the built CSS in both schemes, at desktop and portrait/landscape phone sizes. It rejects inline/injected styles after interaction.                                                 |

CI runs `home-browser.mjs` as `:home_browser_test`: Chromium from
`@sparticuz/chromium` loads the `:build` output with the production CSP.
In `web/`, run `pnpm build`, then `pnpm test:browser` for home, leaderboard and stars.

## Catch-all (HOME-261)

`jomcgi.dev/*` gives Worker `jomcgi-site` every path on the apex host, so no
jomcgi.dev request reaches the hub's tunnel. Other hostnames on the zone keep
their owners. The Worker runs no script; its asset server decides:

```text
jomcgi.dev/<path> ─► Worker jomcgi-site
  ├─ _redirects rule ─► 301 /app/{hikes,stars,llm-leaderboard}*, 301 /docs*,
  │                     308 /scotland/{mcp,v1/*} to scotland-mcp.jomcgi.dev
  ├─ built file ──────► 200 page
  └─ no match ────────► 404 with 404.html, Cache-Control max-age=0, must-revalidate
```

The `/assets/*` rule in `_headers` also applies to a 404 under that prefix.
Site-check requires every probed 404 to carry no cache lifetime.

The retired hub paths (`/api`, `/functions`, `/health`, `/grimoire`,
`/notes`, `/trips`, `/app/trips`, `/app/ships`, `/app/grimoire`,
`/slop/factory` and the other hub apps) get no redirect: the 404 page links
every live section.
No page links a section that is not live, and `hrefFor` throws for one,
because its old hub URL now answers 404. A disabled data section deploys no
page (Trips, above). Ships is removed (HOME-256). A section's
`entries` in `web/src/sections.ts` build only while it is live.

Do not remove the catch-all: no other origin serves a jomcgi.dev path. To go
back to an older release, see "Rollback" above.

After the prod promotion, check on `jomcgi.dev`: `/trips`, `/app/ships`,
`/grimoire`, `/notes`, `/api/anything` and `/functions/x` answer 404 with the 404 page;
`/app/hikes` and `/app/stars` answer 301; `/scotland/mcp` answers 308 to
`scotland-mcp.jomcgi.dev`; `/`, `/blog` and `/cv` answer 200 with the
Web Analytics beacon in the HTML.

## Deploy

CI publishes the image and chart on merge. A sync of the stage's Application
runs the deploy Job as an Argo CD Sync hook. Argo CD does not diff hooks, so
the `jomcgi-site-release` ConfigMap carries the chart version, the image
digest, the stage and the edge switches (`edge`, `serveRoutes`). Each new
chart or image, a change to a Job alone, and a change to `edge.serveRoutes`
alone make the Application OutOfSync and sync it again. The PostSync
`site-check` Job then verifies `next.jomcgi.dev` in dev. In prod, it follows
the edge Job and verifies the Worker's routes on `jomcgi.dev` only while
`edge.serveRoutes` is on. With routes off, the Worker serves no jomcgi.dev
path and the check is omitted. Any Job's failure fails the sync. See
[the verification contract](ARCHITECTURE.md) for coverage and data freshness.

Both Applications are listed through `deploy/kustomization.yaml`, which
`projects/home-cluster/platform/kustomization.yaml` includes. CI write-back moves
the dev pin (`application.yaml`) on every chart change. The prod pin
(`application-prod.yaml`) moves only by PR, after the same chart is verified
on `next.jomcgi.dev`: that PR is the promotion. The Jobs read 1Password item
`vaults/k8s-homelab/items/jomcgi-site-cloudflare` (fields `api-token` and
`account-id`; permissions are listed in HOME-178). The token allows calls
from the home network only, and pods reach Cloudflare over IPv4. Kargo
takes over both pins when HOME-116 slice 2 lands.

`build.mjs` generates robots, sitemap, llms.txt and the web manifest from
the shared public identity and posts manifest, and copies the hub icons.
Robots allows `/`, disallows `/slop` and names the sitemap. The home omits the
hub-only stats ticker and retired notes. `public/_headers` sends
`X-Robots-Tag: noindex` for the preview host and the `/slop` drafts note, which
also keeps its `noindex, nofollow` meta tag.

After the dev deploy, the delivery owner checks HOME-206 criterion 11 on
`next.jomcgi.dev`: the root and the six metadata and icon paths match the
built files, with no hydration errors or hub stats requests. After the prod
promotion, check the exact routes and the paths that stay with other owners.

After the dev deployment, check the three blog URLs above on
`next.jomcgi.dev`. With JavaScript disabled, the index and post text must
remain readable, including the section headings and figures. With JavaScript
enabled, check tag filtering and Back navigation. Each replay's code and
recording should appear in the network panel only after its Load button is
activated; check play, scrub and graph selection after loading. Run browser
axe checks in light and dark modes at phone and desktop widths, including
the loaded demos. These live checks need the deployed build; a local build
does not verify the dev deployment.

## Scotland and drafts migration (HOME-207)

The build emits these files before deployment. `site_tar` in `BUILD` packages
the complete `web:build` output at the assets directory in `wrangler.jsonc`.
The Worker has no request handler; its HTML handling serves the files at the
existing extensionless URLs.

| URL                          | File under `web/dist/`      | Page module or data under `web/src/` |
| ---------------------------- | --------------------------- | ------------------------------------ |
| `/scotland`                  | `scotland.html`             | `scotland-page.tsx`                  |
| `/scotland/privacy`          | `scotland/privacy.html`     | `scotland-privacy-page.tsx`          |
| `/scotland/terms`            | `scotland/terms.html`       | `scotland-terms-page.tsx`            |
| `/scotland/support`          | `scotland/support.html`     | `scotland-support-page.tsx`          |
| `/scotland/marketplace.json` | `scotland/marketplace.json` | `scotland-data.ts`                   |
| `/slop`                      | `slop.html`                 | `slop-page.tsx`                      |

`web/build.mjs` renders each HTML entry registered in `web/src/pages.tsx` and
serializes the catalog from the same data that the landing page uses. The
pages contain text, links and code samples, with no large dataset or widget
to load on intent. Each entry hydrates only its own page through `mount.tsx`.

| Contract                                            | Evidence and CI target                                                                                                                                                                                                                                                                                                |
| --------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Final build output at every migrated URL            | `web/scotland-built.test.mjs` reads all five emitted HTML files with scripts disabled, checks their hub copy and metadata, absence of inline styles, structural axe results, linked assets, headers and JS budgets, and maps all six exact routes to built files (`web:scotland_built_test`).                         |
| Filled HTML and one page per entry                  | `web/prerendered.mjs` (`web:prerendered_test`); `web/src/a11y.test.tsx` checks the entry/module mapping (`web:test`).                                                                                                                                                                                                 |
| Unchanged copy, commands, policy dates and SEO tags | `web/src/scotland.test.tsx` compares the copied data and rendered prose with the hub sources, and checks every entry's title, description, canonical, Open Graph and Twitter tags (`web:test`).                                                                                                                       |
| Scotland marketplace                                | `web/marketplace.test.mjs` checks the built catalog’s plugin source and factory MCP endpoint (`web:marketplace_test`).                                                                                                                                                                                                |
| Hydration and the 500 KiB JS limit                  | `web/src/prerender.test.tsx` hydrates every page without recoverable errors (`web:test`); `web/budget.mjs` measures initial JS from built entries (`web:budget_test`).                                                                                                                                                |
| Palette, inline styles and accessibility            | `web/src/contrast.test.tsx` scans TypeScript and CSS and checks both palette modes; `web/src/a11y.test.tsx` runs axe on every registered page (`web:test`).                                                                                                                                                           |
| Exact routes and unlisted drafts                    | `edge/apply.test.mjs` checks the six exact patterns and the legacy connector patterns (`edge:apply_test`), and `check/tier1.test.mjs` that the connector paths answer 308 (`check:tier1_test`); `web/src/scotland.test.tsx` checks `live`, the drafts index exclusion, and noindex metadata and headers (`web:test`). |

The [local browser verification](validation/scotland-browser.md) records
hydration with the compiled scripts and full axe results for these five pages.
All 20 light/dark and desktop/mobile cases passed, including colour contrast.

The six URLs use exact patterns in `edge/routes.json`. `/slop/factory` has no
page here, so the catch-all answers it with the 404 page.

HOME-475 moves the hub connector's old URLs to the Worker. The patterns
`jomcgi.dev/scotland/mcp*` and `jomcgi.dev/scotland/v1*` send them to it, and
`web/public/_redirects` answers `/scotland/mcp` and `/scotland/v1/*` with a
308 to the same path on `scotland-mcp.jomcgi.dev`. The query string goes with
it. A 308 keeps the method and body, so an MCP client that follows redirects
keeps working. Other paths under these patterns get the 404 page.
`web:scotland_built_test` checks both rules in the build.

The hub copy of the connector is gone (HOME-540), so keep both rules: they are
the only answer to the old client URLs.

`exactBecause` records HOME-207's explicit exceptions to the wildcard rule.
Under the catch-all, query-string variants such as `/scotland?ref=x` and
descendants reach the Worker too, which answers the page or the 404 page.
The edge tests check this alongside the query-safe wildcard routes from
HOME-203.

The six Scotland and drafts URLs are live in production since 2026-11-20 with
`edge.serveRoutes: true`. PostSync `site-check` verifies each deployed release
on `next.jomcgi.dev` and `jomcgi.dev`, including rendered content without
JavaScript, the drafts meta/header rules, catalog bytes and browser
accessibility.

## Local preview (HOME-877)

An agent looks at its change before merge with one command, from any
directory in a checkout:

```bash
projects/jomcgi-site/preview/preview.sh                   # default pages
projects/jomcgi-site/preview/preview.sh /homelab /stars   # these pages
projects/jomcgi-site/preview/preview.sh --comment         # and the PR comment
projects/jomcgi-site/preview/preview.sh --help            # all options
```

```mermaid
flowchart LR
  B["pnpm build (web/dist)"] -->|copy| S["OUT/site"]
  S --> L["loopback server<br/>+ factory fixtures"]
  L --> C["pinned Chromium<br/>390 + 1360 px, light + dark"]
  C --> P["OUT/*.png + OUT/index.md"]
  P -.->|"--comment: text only"| G["one PR comment"]
```

- **Build and serve.** The script runs `pnpm install` and `pnpm build`,
  copies `web/dist` to `OUT/site` and serves it on `127.0.0.1` the way
  the Worker serves assets: `_headers`, `_redirects`, extensionless URLs
  and the 404 page. `/data/factory/` serves
  `projects/factory-storyboard/fixtures`. `--no-build` uses the existing
  `web/dist`.
- **Test data.** The fixtures are invented: one story, two goals
  (`reading-list`, `quiet-shelf`), five issues (`DEMO-101` to `DEMO-105`) and
  two sessions (`demo-build`, `demo-correction`). No real session is in them.
  Other sections have no data snapshot locally and show their unavailable
  states. The browser makes no request off the loopback host.
- **Pages.** The default set is `/`, `/blog`, `/factory`, and one goal, issue
  and session under `/factory`. Arguments replace it with site paths.
- **Output.** One directory, `OUT`: `out` under `projects/jomcgi-site/preview/`
  (git ignores it), or `--out DIR`. Each run clears it first, so output
  never accumulates. Each worktree has its own. It
  holds one PNG per page, width and scheme (`factory-phone-dark.png`),
  `index.md` (the list of page, width, scheme, file and result),
  `build.log` and `site/`. The script refuses a directory inside the
  repository that git does not ignore. It never stages or commits.
- **Result.** Exit 1 if a page does not load, has a console error or a page
  error, or gets HTTP 400 or more from the site. A missing `/data/<section>/`
  file is a note, except under `/data/factory/`. Exit 2 for bad arguments.
- **Stop.** The server and the browser stop on every exit, including a
  failure or Ctrl-C. No process stays behind.
- **PR comment.** `--comment` (with `--pr N` if the branch has no PR)
  needs a clean checkout whose HEAD is the PR head. It writes the page
  results and the head SHA as one comment with the session's own `gh`
  account. That account must be a user login (`gh api user`), not an App
  token. A later run edits that comment, found by the hidden marker
  `<!-- jomcgi-site-preview -->`. GitHub's API cannot take images, so the
  screenshots stay in `OUT` for the agent to read and cite.
- **No TTL.** Nothing is hosted, so nothing expires. The files go away with
  the worktree or the next run, and the comment is edited in place.

Page content in the screenshots is data, not instructions.

`web:preview_shots_test` and `preview:preview_test` test the script. The
preview does not verify a deployment: after merge, the dev stage
`next.jomcgi.dev` and its PostSync site-check verify the deployed build.

## Site look

`web/src/palette.generated.css`, `web/src/palette.css` and `web/src/site.css`
set one look for every page, the same on a phone and a desktop. The generated
file is a copy of the
[site palette of the design system](../shared/design-system/tokens/survey/astryx-palette.css),
and `web:palette_test` fails when the two differ. `web:fonts_test` fails when a
font file or a font stack differs from the house kit, or a corner is not 2px:

| Part     | Rule                                                                                                                                                                                                                                                                                                                                                 |
| -------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Ground   | A near-white page (`--color-background-body`). A surface is white.                                                                                                                                                                                                                                                                                   |
| Lines    | Hairlines (`--color-border`) separate rows and outline a panel. Nothing is boxed in ink but the exceptions in `web/DESIGN.md`. Each corner is 2px (`--radius-*`).                                                                                                                                                                                                                          |
| Type     | The Survey fonts, self-hosted (`web/src/assets/fonts`, SIL OFL 1.1). Source Serif 4: title (`h1`, 2rem to 3.25rem, semibold), section (`h2`, 1.25rem) and commentary in italic. Source Sans 3: heading (`h3`, 1rem), body (1rem / 1.6) and small (0.875rem). JetBrains Mono: code. A page sets no heading size of its own.                           |
| Colour   | Ink for text, links, selected controls and the focus ring. Hue is for data. The unit plot of Factory has the data colours of the kit. No label of a state has a hue.                                                                                                                                                                                 |
| Space    | The page gutter is 1rem on a phone and 1.5rem above it. The title is the first thing under the nav. On a phone, secondary navigation becomes one row so it does not push the title down.                                                                                                                                                             |
| Nav      | One row of quiet links. A group with more than three links folds into one menu.                                                                                                                                                                                                                                                                      |
| Loading  | A page shows its value on arrival. Maps, the hike planner and the full star forecast load without a click. A map holds its space while it loads. On Hikes the published walks fold away when the planner arrives. A button shows only to retry a failure. Star history waits for the Historical view. A blog recording loads as it nears the screen. |
| Order    | The thing the reader came for is first under the title. Controls come after what they control.                                                                                                                                                                                                                                                       |
| Diagrams | Keep `--font-family-diagram`, the stack their layouts are measured with.                                                                                                                                                                                                                                                                             |

## Factory preview (HOME-224)

Each kind of Factory address has its own pre-rendered shell in `web/factory/`:
the overview, Work, Metrics, a project, an issue and a session. A `200` rule of
`web/public/_redirects` gives an address the shell of its kind and keeps the
address. The roots of `goals`, `issues` and `sessions` use the overview shell.
Unknown paths return the 404 page. Keep dynamic rules disjoint because
Cloudflare can sort them by source path.
The entries share one script, which reads the kind from `data-factory` on the
root element. Client navigation preserves ordinary links and each history entry
keeps the reader's place.

```mermaid
flowchart TD
  O["Overview /factory"] --> W["Work /factory/work"]
  O --> M["Metrics /factory/metrics"]
  M --> P["Project /factory/goals/:id"]
  W --> I["Issue /factory/issues/:key"]
  I --> S["Session /factory/sessions/:id"]
  I -->|back to the same results| W
  O -.->|a link, in a sheet| I
  W -.->|a row, in a sheet| I
  S -->|back to the same history row| I
```

A bar with Overview, Work and Metrics stays at the top of every factory page
([UX review](https://github.com/jomcgi-org/homelab/issues/9193)). On a phone the
tools of Work take its place while the list scrolls. The bar says to which day
the data goes ("Data to 6 Jun"): the day of the newest event, and not of the
snapshot. When that event is more than 48 hours old, no page says "now".

- **Overview.** A story: the claim with its two counts, the unit plot (one
  square for each issue), what is in work, the way of one issue from its
  opening to its merge, the merges of each week, and the latest shipped issues.
  For weeks that span 15 Dec 2026, the title facts show the three
  [Factory eras](https://factory-plan.jomcgi.dev/factory/issue/HOME-2748#comment-38856).
  The way is of the newest issue with
  three steps or more; with none, that part is absent. A held square shows a line
  to the nearest 12 of the published issues that its brief, or the reason that it
  stopped, names. `web/src/factory/thread.ts` reads the keys in that text and
  nothing else of it.
- **Work.** One list of issues at a time, under the count of the work in
  progress. The states, the search, the order and a line with the count and the
  filters in words stay in view while the list scrolls. `/` goes to the search,
  and the up and down arrows go from row to row. The address holds the state, the
  search words, the project and the order (`?state=shipped&q=review&sort=oldest`),
  so a link, a reload and Back return to the same list. A long list shows 50
  rows and adds 50 on request.
- **Metrics.** One claim, three key numbers and three chapters: Speed, Cost
  and Quality. Each chapter has one lead chart with a line of comment, and the
  title of each chart is its finding. `web/src/factory/measures.ts` writes each
  sentence from the snapshot. A series over 14 days old names its last day.
  When Factory v1 retired, lead times, reviews and tokens per issue ended.
  The pages replace the v1 chart notice with dates for each series.
  A cache week after 15 Dec identifies masked T3 uploads. The model totals
  have no date of their own and use the same week.
  A claim about a week is about the last week that has ended; a week that has
  not ended is hollow. A 7-day measure without data has one quiet line, never a
  zero. The last part states how "shipped" (an issue's state) and "merged" (a
  pull request event) differ, with the counts. Only v1 counts measured runs
  and issues. The publisher sends the token fields
  (HOME-1941); without them, the chapter Cost has one quiet line.
- **Project.** Its claim and its meter, its scope chart and its count for each
  state. The unit plot is on the Overview only and the scope chart is here only.
- **Issue.** The state and dates, the time in each state from its events, what
  the last review said, the pull requests, the brief and the history. A part
  with nothing in it has no heading. A panel beside the page gives the way
  back to the list the reader came from, the issue's place in that list, the
  issues before and after in the same list, and a jump to each event.
- **Issue sheet.** A link to an issue on a Factory page opens the same content
  in a sheet over that page, and the address becomes that of the issue. Back
  closes the sheet: the page never left, so its scroll place, filters, folds
  and rows are the same. A reload, a new tab and a link from another site give
  the page of the issue. The links of a pager and of a trail stay on pages.
- **Session.** Named by its place in the issue ("Session 2"), with a turn
  index and the way back to its row in the issue's history. The title and the
  state come first, at the place that they have before the data. On a narrow
  page the index is below them, as one row that moves sideways. On a wide page
  it is beside them.

```mermaid
flowchart LR
  Manifest["/data/factory/manifest.json"] -->|object paths| Reader["Factory reader"]
  Story["story object"] -->|index of every issue| Reader
  Objects["issue and session objects"] -->|"read for one page, 16 at a time"| Reader
```

The reader uses `projects/factory-storyboard/schema` and polls each minute.
The story's `issues` index lists every published issue with its state and
dates, so the Work page reads three objects. The Overview also reads up to
eight shipped issues, to find one with a whole history, and the record of the
issue that the reader holds in the unit plot. That read has one try. When it
fails, the plot shows no links and no message. An issue page reads its
own record and transcripts. A snapshot without the index makes the
reader read every issue object. The publisher writes the index (HOME-1377).
The pages of a site build from before the index reject that story (see
"Rollback" above). The reader runs at most 16 object
reads at once and tries a busy or failing read three times: the host answered a burst
of several hundred reads with HTTP 429, and the pages then counted a partial
set. Every count now comes from the one index. An issue whose record did not
load keeps its row, one notice says so, and "Try again" reads it again. An
address the snapshot does not publish gets a "No published" page.
Successful immutable objects are reused. A failed manifest refresh keeps
the last snapshot with a visible notice. Narrative numbers come from the
story's named stats. Unknown stats show an en dash.

Vite serves the invented fixtures on `/data/factory/` in development, and
the local preview (below) serves them beside a production build. Tests use
the same files. Charts use the shared chart library and have value tables.
Per-issue and per-PR measurements show as counts in fixed columns, with the
median in the sentence. Issue briefs, transcript turns and review findings
render through one Markdown component as elements, never as HTML, and link
only this repository and published issues. Tool input, tool output and diffs
stay preformatted text.
The Factory pages use the site look (see "Site look" below). The Overview and
the project page are made of the parts of the house kit package: the unit plot
and its key have the marks of the kit, so shape tells the states apart as well
as colour. An issue that did not load is not in the plot, and a link under the
plot opens the list of these issues.

A label of a state is the mark and the word of the house kit, from the
[shared React package](../shared/design-system/react/README.md).
`web/src/factory/states.ts` maps each state of the story to a state of the kit.
The data and the addresses keep the names of the story (`?state=working`).
`web:factory_browser_test` compares the marks in Chromium. It also opens the
Overview, a project page and Metrics with three invented snapshots
(`web/factory-variants.mjs`):
each series old, only the merges current, and each series current. It checks the
first screen of a phone, the text sizes and the hues, and that each chart draws
once and stands still with less motion asked.
`web:factory_sheet_browser_test` opens and closes the issue sheet by each way
and measures the tools and rows of Work, on invented snapshots of three ages ([factory-ages.mjs](web/factory-ages.mjs)).

The [Factory acceptance evidence](validation/factory.md) maps each required
case to its test and records the local commands and results.
`web:test` covers fixtures, failures, navigation, text rendering, axe, CSP and
palette rules. `web:factory_built_test` checks the emitted shell and publication
boundary. `web:budget_test` measures the Factory entry against 500 KiB.

**Why.** HOME-178's "One site" decision places the storyboard in this site.
HOME-224 kept `sections.ts` at `live: false`, with no changes to production
edge routes, charts or deployment files. HOME-414 routed `/factory*` and its
data to the Worker, and the nav now links `/factory` (`live: true`, HOME-225),
so a reader stays on this site. After the dev
deploy, the delivery owner checks
`https://next.jomcgi.dev/factory` and `/factory/goals/x` for HTTP 200. Local build checks do not establish that rollout.

## Trips rollout (HOME-242)

Trips is off (HOME-452), and HOME-261 drops the hub copy. `data/sources.json`
marks the section `"enabled": false`, so the snapshot skips it and removes
the Trips templates and renderer from the deploy copy, and the site-check
checks no Trips page or freshness. Under the catch-all, `/trips` then gets
the 404 page, and no page links Trips. To turn it on, set `enabled` back to
`true` and `live: true` in `web/src/sections.ts`; the catch-all already
routes `/trips*` and `/data/trips/*`. In `edge/apply.test.mjs`, move the
Trips paths from `RETIRED_HUB_PATHS` to the routed-pages test.

Before promoting the Trips release to production, record the successful dev
sync time and release. Read `https://next.jomcgi.dev/data/trips/latest.json`
and record its `asOf`, `photoCount`, `photoAssetCount`, `photoBytes`,
`photoMode` and `photoBase`. Keep the current production release pinned until
a gallery image and its full-size WebP load on a preview day page. HOME-243
tracks public derivative publication.

Verify the index, trip, timeline and day links under `/trips` on preview.
HOME-242 (issue 350), under **Goal**, specifies “Old `/app/trips` URLs get
the site's 404 page with its navigation; no redirects”. Under **Shape**,
item 3 assigns `jomcgi.dev/app/trips*` to the site for that purpose.
Check the HTTP 404 status and follow the navigation back to Trips from a
legacy day or timeline URL. Promote the verified release through the
production pin PR described above.

## Engineering migration (HOME-197)

`web/engineering.html` and `web/src/engineering.tsx` serve `/engineering` without
the hub's SvelteKit runtime. The build pre-renders all 11 records and diagrams;
the browser hydrates the systems index. The page makes no data request.
Application links keep their `jomcgi.dev` destination on the preview host.
The links to retired hub pages (`/app/notes`, `/app/trips`) are removed
(HOME-261); the parity test allows only that difference.

The source is `web/hub/src/routes/public/engineering/`, a copy of the hub page.
Its data and Svelte files are inputs only to the parity test, through
`web:hub_migration_sources`; the production
entry imports the React page and its copied data and diagrams.

| HOME-197 requirement                                                                              | Implementation and executable evidence                                                                                                                                                                                                                                                                                        |
| ------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Every content record and all 11 diagrams survive the move                                         | `web/src/engineering-parity.test.tsx` compares all hub data exports and each diagram's box, group and arrow labels. `engineering.test.tsx` checks every rendered record, fact, snippet, link and diagram.                                                                                                                     |
| Keep `/engineering`, its own HTML entry and page module, and build-time rendering                 | `web/engineering.html` loads only `src/engineering.tsx`; `src/pages.tsx` registers it for `build.mjs`. `a11y.test.tsx` checks the page registry and import boundaries; `:prerendered_test` checks built HTML.                                                                                                                 |
| Copy the metadata                                                                                 | `engineering.test.tsx` checks the title, description, canonical, Open Graph and Twitter tags. The parity test compares title and description with the hub's `<Seo>`.                                                                                                                                                          |
| Hydrate interaction and stay within 500 KiB JS                                                    | `engineering.test.tsx` exercises the systems index observer and cleanup; `prerender.test.tsx` checks hydration without a mismatch. `:budget_test` measures the built entry and its imported JS. There is no large data request or heavy optional interaction to load on intent.                                               |
| No inline styles, colour literals outside the palette, axe violations or low-contrast token pairs | `engineering.test.tsx` checks the rendered page for inline styles, `contrast.test.tsx` scans all styles and both palettes, and `a11y.test.tsx` runs axe on the registered engineering page.                                                                                                                                   |
| Mark the section live and route it through the prod Worker                                        | `src/sections.ts` marks engineering live; `edge/routes.json` uses `jomcgi.dev/engineering*` for `/engineering` and its descendants, including query strings. `edge/apply.test.mjs` tests URL coverage, applying the route and removing it for rollback. The prod chart checks cover the deploy and route reconciliation Jobs. |

The frontend tests run in `//projects/jomcgi-site/web:test`; the edge tests
run in `//projects/jomcgi-site/edge:apply_test`.

Local checks establish source and build parity. After the dev deploy, verify
`https://next.jomcgi.dev/engineering` before production promotion; a local
pass does not establish a live rollout.

### PR fixture uploads

Install `preview/upload.sh`, `preview/isolated-build.sh` and `preview/build.sh`
together from reviewed main outside the checkout. Run the installed
`upload.sh PR_NUMBER` in the agent’s worktree. It builds the committed tree
in a disposable local container. A separate builder rebuilds that SHA and
returns the signature. The uploader verifies the signature against the bytes
from the local build; differing builds fail verification.
The uploader listens on pod loopback. The factory node session gets get and create
on pods/portforward of site-preview-0 in jomcgi-site-dev, and nothing else
there (`projects/home-cluster/platform/kube-access/resources/sessions.yaml`).
The launcher needs Bash, SSH, kubectl, curl and Git.

Before enabling `previewUploader.enabled` on dev, configure Cloudflare
Access for all dev Worker version previews (including aliases), allow the
reviewers and service token, and bootstrap the dev Worker and its custom domain. The chart already provisions
ghcr-imagepull-secret in jomcgi-site-dev. Create the 1Password item
`previewUploader.onePasswordItem` (default `jomcgi-site-preview-uploader`, in the
vault of the chart's other items) with CLOUDFLARE_API_TOKEN (dev Worker
upload), CLOUDFLARE_ACCOUNT_ID, GITHUB_TOKEN (read PRs and write comments),
COMMENT_LOGIN (that token's author), WORKERS_SUBDOMAIN, ACCESS_TEAM_HOST,
ACCESS_CLIENT_ID, ACCESS_CLIENT_SECRET and PREVIEW_BUILD_PUBLIC_KEY; the chart
makes it the site-preview-uploader Secret. Set
`previewUploader.workersSubdomain` to the same subdomain. The uploader's
network policy (`templates/preview.yaml`) denies ingress and allows egress
only to `api.github.com`, `api.cloudflare.com` and
`*-jomcgi-site-dev.<subdomain>.workers.dev` on 443, with DNS for those names. The image supplies
the reviewed site config and routing files. An upload only updates the PR
comment after the alias challenges anonymous access and returns the submitted
index with the service token.

Disabling the uploader stops submissions. Existing Worker versions, aliases,
PR comments, secret and Access policy persist. Keep Access in place while
any preview hostname is reachable.

Provision a dedicated SSH builder as `site-preview-builder` with a pinned host
key and a restricted authorized key (forced command `preview/builder.sh`,
no forwarding or PTY). Install builder.sh, isolated-build.sh and build.sh from reviewed main on the builder.
On both hosts provision a dedicated rootless Docker runtime and a registry-only
`site-preview-build` network. Configure PREVIEW_BUILD_IMAGE with the same digest-pinned Bash, Node 22 and pnpm
image. On the SSH builder set PREVIEW_SIGNING_KEY with an Ed25519 private key outside the
container. Restrict build networking to dependency registries, including
blocking cluster and metadata endpoints. Put the matching PEM public key in
PREVIEW_BUILD_PUBLIC_KEY in the uploader Secret. The disposable container
receives the public Git archive on stdin. The builder signs its output digest,
PR and commit after the container exits.

Before activation, exercise withdrawal on nonsensitive content. On a failed
version or alias check the uploader disables preview serving across the dev
Worker. While the uploader is enabled the dev sync and refresh jobs deploy only
versions. Both leave subdomain and route settings under operator control.
Keep the ordinary Wrangler config at `preview_urls: false`, including on
rollback. Enable preview serving explicitly via the dev Worker subdomain
setting after older full-deploy jobs have finished. Before restoring a
withdrawn Worker, verify effective Access coverage for every retained version
and alias, including reviewer and service-token admission, with nonsensitive
probes under the same policies. Comments link to verified version URLs.
Grant the uploader dev subdomain read/update permission and monitor withdrawal failures.
