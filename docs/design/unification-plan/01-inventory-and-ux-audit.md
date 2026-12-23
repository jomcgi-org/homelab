# Design inventory, drift and UX audit

This document is the factual base for the design-system decision. It records
what each surface does at `4f434fbfdb` on 2026-12-22. It proposes no design.
Raw notes and commands are in [audit-notes.md](_research/audit-notes.md).
Token values are in [token-drift.json](_research/token-drift.json).

Evidence has three grades. **Live** is a public `jomcgi.dev` page. **Harness**
is repository code served locally with sample data. **Source** is a reading of
the code. No page behind sign-in was opened.

## 1. Summary

- **Three visual families exist.** The house neutrals appear on four surfaces
  ([docs/visuals.md](../../visuals.md) lines 70 to 85). A navy, amber and
  square-cornered "technical drawing" palette appears in five hand copies. A
  slate palette colours the Discord images.
- **The house neutrals already converged.** `house-2.css` and the site
  `palette.css` match the guide on all ten neutral and status values. The
  drift is in accent, series colours, type, shape and components.
- **The accent is the largest conflict.** The guide says "The interface is
  ink". `brief.md:21` tells Bosun "Blue is the one accent". The
  interface accents use four light values: `#2f6bff`, `#2257d6`, `#2f5fd0` and
  `#1f4f9f`.
- **The Drift table is incomplete.** It names 5 surfaces. Section 2 lists 15
  more that it does not name, such as the Hindsight viewer and the runbooks.
- **Bosun has no visual prompt in the repository.** Commit `03a9ee777b`
  removed it on 2026-12-15. `projects/factory/discord/server-agents.md:1189`
  still points to it. The artifact tool text is the only guidance left.
- **Agents are routed to an archive.** `docs/agents/reference.md:471` sends
  "Frontend or design" work to `.impeccable.md` (29 KB). That file tells new
  work to use `class="td sheet"` (line 461), a system the site does not use.
- **Charts fail first on a phone.** At 390 px, text renders at 3 px in the
  notes graph, 5 px in a blog figure and 7.4 px in the leaderboard plot. The
  guide's floor is 12 px.
- **One page is unusable at 390 px.** The `FactoryCodexQuotaLow` runbook sets
  its label one letter per line (section 7, U1).
- **`/factory` misstates its headline when issue files are missing.** The phone capture read
  "225 of 1367 issues shipped" beside "807 shipped of 1367 issues". The page
  reads 1,367 issue files, 16 at a time (U2).
- **The same state has many marks.** Ten surfaces use ten state
  vocabularies. "Good" is a dot, a square, an outlined capital word, an emoji
  or an embed colour (section 7.3).
- **No check covers phone layout quality.** No test covers target size, text
  size, input size, axis collisions or visual change. The Bosun lint only
  warns, after the file is public (section 8).
- **The guide breaks its own gate.** Jasper focal has 3.07:1 on the light
  ground. The context line has 3.50:1. Gate 4 requires the opposite order
  (`docs/visuals.md:135`).

## 2. Surface inventory

"Listed" means that the surface is in the Drift table or the Exceptions of
`docs/visuals.md`.

### 2.1 Look and source

| Surface | Renders | Author of the content | Token source | Fonts | Theme mechanism | Components | Listed |
| --- | --- | --- | --- | --- | --- | --- | --- |
| Bosun artifacts | HTML pages on `artifact.jomcgi.dev` | Bosun, per Discord request | `projects/factory/discord/libs/house/house-2.css` | Inter, Schibsted Grotesk headings, system mono | `light-dark()` | `house-2.css` classes | yes |
| Old artifacts | Same, pages made before house-2 | Bosun | `projects/factory/discord/libs/house/house-1.css` | Same | `light-dark()` | `house-1.css` classes | no |
| Discord inline images | PNG of Mermaid, Vega-Lite, SVG and tables | Bosun, in a reply | `projects/factory/discord/render/theme/`, plus literals in `render/src/table.rs:192-236` | Inter | One white ground | Renderer output | yes |
| Discord replies | Markdown, polls, reactions, `-#` notes | Bosun and the bridge | Discord | Discord | Discord | `projects/factory/discord/components.go` | no |
| Notes viewer | Markdown notes and a link graph | Bosun and Joe | `projects/factory/discord/notesview/static/notes.css` | `system-ui` | media query | Go templates | yes |
| Hindsight viewer | Memory browser | Memory extraction model | `projects/factory/discord/hindsightview/static/app.css` | Names Inter, ships no font file | media query | `static/app.js` DOM builder | no |
| jomcgi.dev site pages | 12 sections, `web/src/sections.ts` | Joe and coding sessions | `projects/jomcgi-site/web/src/palette.css` | Inter | `light-dark()` | Astryx 0.7.17 canary | yes |
| jomcgi.dev home | Hardware-unit page | Joe and coding sessions | `--home-*` in `palette.css:63-75` | Schibsted Grotesk, mono | `light-dark()` plus a button | `home.css` | exception |
| jomcgi.dev `/factory` | Delivery story, issues, transcripts | Factory storyboard publisher | `palette.css:47-48`, `src/factory/page.css` | Inter | `light-dark()` | `src/factory/parts.tsx` | partly |
| Blog posts | Markdown, Svelte figures, SVG | Joe and coding sessions | `web/blog-content.mjs:34-51` maps tokens | Inter, system mono | `light-dark()` | 33 Svelte files in `web/hub/`, `blog.css` | figures only |
| Engineering diagrams | 11 HTML diagrams | Coding sessions | `palette.css`, `src/diagrams/diagrams.css` | System mono | `light-dark()` | `src/diagrams/parts.tsx` | no |
| Factory landing | Needs you, In flight, tools | Connector status API | `projects/factory-landing/web/src/palette.css` | Serif headings, Avenir Next body | `light-dark()` | Astryx 0.7.11 | yes |
| Runbook pages | Alert check, sparkline, steps | JSON books by coding agents | Inline `STYLE`, `projects/home-cluster/platform/grafana/resources/runbooks/server.py:179-207` | Names Schibsted, ships none | media query | Python f-strings | no |
| Alert graphs | PNG in a Discord post | Alert rules | Literals in `projects/factory/alert-relay/graph.go` | Bitmap font | One white ground | Go pixels | no |
| Alert posts | Discord embeds | Alert rules | `projects/factory/alert-relay/main.go:84-89` | Discord | Discord | Embed | no |
| Grafana dashboards | 11 dashboards, 194 data panels | Coding agents | Grafana named colours in the JSON | Grafana | Grafana | Grafana panels | no |
| Grimoire friends app | Campaign app | Grimoire services | `projects/grimoire/web/friends/src/theme/sheetTheme.ts` | Serif headings, Schibsted body | Astryx theme pairs | Astryx 0.7.11 | no |
| Grimoire corpus | Library, reader, world graph | Grimoire services | `projects/grimoire/web/corpus/src/lib/public/styles/technical-drawing.css`, `design-system.css` | Several | attribute and media query | Svelte | no |
| Grimoire join page | Invitation page | Fixed text | `_STYLE`, `projects/grimoire/api/grimoire/join_landing.py:138-151` | Avenir Next | media query | Python strings | no |
| Broker login, revert review | Two bare HTML pages | Fixed text | none | Browser default | none | `projects/factory/broker/grant/manager.go:550`, `projects/factory/connector/cmd/connector/runbook.go:52` | no |
| itsaplan patch | Panels in an upstream app | Fixed text and API data | Upstream Tailwind | Upstream | Upstream | `projects/factory/itsaplan-web/run-phases.patch` | no |
| Home Assistant dashboards | Bedroom, heating | Coding agents | Home Assistant theme | Home Assistant | Home Assistant | `projects/home-assistant/resources/*-dashboard.yaml` | no |
| PR bodies and docs | Mermaid on GitHub | All agents | GitHub theme | GitHub | GitHub | Mermaid | yes |
| T3 inline HTML (`html_render`) | HTML in a chat reply | Session agents | Host variables such as `--background`, `--chart-1` | Host `--font-sans` | Host | none in the repository | no |

The requester supplied the `html_render` facts. A search finds no mention of
that tool in the repository.

### 2.2 Delivery and checks

| Surface | Charts and diagrams | Delivery limits | Checks today | Owning guide |
| --- | --- | --- | --- | --- |
| Bosun artifacts | Mermaid 12.3.0 with ELK, Vega-Lite 6.5.0, Lucide 1.72.0 | Opaque-origin sandbox. Scripts, styles and fonts only from `/_lib/`. No network. 2 MiB (`platform/edge/chart/values.yaml:121-133`) | `lint.go` warnings; `libs/sri_test.py` freezes house files | `projects/factory/discord/artifacts/brief.md` |
| Discord inline images | mmdr 0.3.1, vl-convert 1.9.0 | At most 4 images; 64 KiB input; 4,096 px side | `render/fidelity.py` goldens, run by hand; cargo tests | `projects/factory/discord/render/README.md` |
| Notes viewer | Hand-written SVG graph | CSP allows same-origin files only | `notesview_test.go`: escaping and links | none |
| Hindsight viewer | Hand-written SVG bar | CSP allows same-origin files only | `hindsightview_test.go`: headers and paths | none (header cites `visuals.md`) |
| jomcgi.dev | Astryx charts, hand SVG, HTML diagrams | `style-src 'self'`, no inline style; 500 KiB gzip script per page | `contrast.test.tsx`, `a11y.test.tsx`, `browser.test.mjs`, `budget.mjs`, PostSync `check/` | `projects/jomcgi-site/web/DESIGN.md` |
| Blog figures | Haynes SVG, Svelte figures | No `style`, script or external reference in SVG | `posts/gen_posts_manifest.py:193` validator | `docs/posts/README.md` |
| Factory landing | none | Same-origin CSP; sign-in | Component and CSP tests, no rendered CSS | `.impeccable.md:67-72` |
| Runbook pages | Hand SVG sparkline | Sign-in | none for layout | none |
| Alert graphs | Go raster, 760 px wide | One PNG per post | `main_test.go` golden | none |
| Grafana dashboards | Grafana | Sign-in | `substrate_dashboard_test.py` | `docs/observability.md` |
| Grimoire friends app | none | Same-origin | `src/rules.test.ts`: 9 source rules | `web/friends/AGENTS.md` |
| PR bodies and docs | Mermaid | GitHub theme controls colour | `check_bundles.py`: document structure | `docs/writing.md`, `docs/agents/pull-requests.md` |

## 3. Agent-created content types today

| Type | Where it appears | Made by | Template or prompt | Example |
| --- | --- | --- | --- | --- |
| Report page | Bosun artifact | Bosun | `artifacts/template.html`, `artifacts/brief.md` | `artifacts/examples/report.html` |
| Explainer page | Bosun artifact | Bosun | Same | `artifacts/examples/explainer.html` |
| Comparison page | Bosun artifact | Bosun | Same | `artifacts/examples/comparison.html` |
| Interactive page | Bosun artifact | Bosun | `.stage`, `.controls`, `.seg` in `brief.md` | none |
| Free page (game, tool) | Bosun artifact | Bosun | none | none |
| Inline diagram | Discord reply | Bosun | none in the repository (removed) | `render/goldens/flowchart.png`, `busy.png` |
| Inline chart | Discord reply | Bosun | none in the repository (removed) | `render/goldens/bar.png`, `line.png` |
| Table image | Discord reply | Bridge, from a Markdown table | `render/src/table.rs` | `render/goldens/capabilities.table.png` |
| Server note | Notes viewer | Bosun | none | none |
| Alert graph | Discord post | Alert relay | `alert-relay/graph.go` | `alert-relay/testdata/graph.png` |
| Runbook book | Runbook page | Coding agents | none | `runbooks/FactoryCodexQuotaLow.json` |
| Dashboard | Grafana | Coding agents | none | `dashboards/factory-delivery.json` |
| PR body | GitHub | Coders, sessions | `docs/agents/pull-requests.md` | HOME-tracked PRs |
| Audit report | `docs/audits/` | Coding agents | none | `docs/audits/2026-12-12-w8-docs-writing-and-visuals-audit.md` |
| Runbook, architecture doc | `docs/runbooks/`, `ARCHITECTURE.md` | Coding agents | `docs/templates/` | `projects/jomcgi-site/ARCHITECTURE.md` |
| Delivery headline and story | `/factory` | Storyboard narrative model | `projects/factory-storyboard/narrative.py` | Live `/factory` |
| Blog post and figure | `/blog` | Sessions with Joe | `docs/posts/README.md`, `docs/posts/figures/figlib.py` | `docs/posts/figures/oom-expert-routing.svg` |
| Inline HTML reply | T3 chat | Session agents | none in the repository | none |

These types have no template: decision card, plan, incident review, status
update, before-and-after proof, timeline of a delivery, and test evidence.

## 4. Authoring guidance

### 4.1 Inventory

| Path | Reader | Prescribes |
| --- | --- | --- |
| `docs/visuals.md` | All agents | Claims, integrity, diagrams, ink, house colours, colourways, 10 checks |
| `docs/writing.md` | All agents | Voice, bans, document types, Mermaid rules |
| `docs/agents/pull-requests.md:130-151` | Coders | When to draw a PR diagram, `(new)` labels |
| `docs/agents/reference.md:471` | Coders | Routes design work to `.impeccable.md` only |
| `.impeccable.md` | Design work | Anti-patterns, archived hub guidance, 6 principles |
| `projects/jomcgi-site/web/DESIGN.md` | Site coders | Site type, colour, shape, 12 requirements, hand-built parts |
| `projects/jomcgi-site/web/AGENTS.md` | Site coders | Astryx first, no hard-coded colours, read `DESIGN.md` |
| `projects/factory/discord/artifacts/brief.md` | Bosun | Page structure, components, tokens |
| `projects/factory/discord/artifacts/mcp.go:65-73` | Bosun | Where a file goes, what a page can load |
| `projects/factory/discord/render/README.md` | Coders | Renderer theme and limits |
| `projects/factory/discord/server-agents.md:1180-1192` | Coders | Index of the Bosun visual style parts |
| `docs/posts/README.md` | Post authors | Haynes figure register |
| `projects/grimoire/web/friends/AGENTS.md` | Grimoire coders | Astryx rules for that app |
| `REVIEW.md` | Reviewer | No design or visual lens |

`brief.md` does not link `docs/visuals.md`. No reviewer prompt names either
guide.

### 4.2 Contradictions

| # | Topic | One side | Other side |
| --- | --- | --- | --- |
| C1 | Interface colour | `docs/visuals.md:91`: "Buttons, links, picks, the current step and key words are ink." | `brief.md:21`: "Blue is the one accent: use it for one thing per screen (the pick, the current step, the key word)." |
| C2 | Site accent | `docs/visuals.md:66`: "The interface is ink." | `DESIGN.md:31`: "Blue is the one accent: the focus outline and Factory's in-review work." |
| C3 | Chrome | `docs/visuals.md:56`: "Remove borders, card frames, shadows, gradients, glow halos, pill badges" | `brief.md:38-48` offers `span.chip`, `span.badge`, `article.card`. `house-2.css:242` sets `999px` and `:283` sets a shadow. |
| C4 | Eyebrow | `docs/visuals.md:56` removes "eyebrows repeating footers". `DESIGN.md:89` bans a line above a title that repeats the page. | `brief.md:38`: "header.hero: span.eyebrow (icon + label), h1". `template.html` starts each page with one. |
| C5 | Number of hues | `docs/visuals.md:138`: "**Cap.** Three hues." | `brief.md:28` offers `--s1` to `--s8`. `palette.css:32-39` has eight provider hues. |
| C6 | Font | `docs/visuals.md:85`: "Inter for text" | `house-2.css:37-38` uses Schibsted Grotesk headings. `.impeccable.md:377-378` also asks for it. |
| C7 | Smallest text | `docs/visuals.md:61`: at least 12 px everywhere | `docs/posts/README.md:42`: "Labels use `var(--font-code)` at 11px." |
| C8 | Smallest text, one file | `DESIGN.md:21`: "No text is smaller than 12px" | `DESIGN.md:85`: "Three type sizes, none under 14 px." |
| C9 | Diagram size | `docs/visuals.md:44` and `brief.md:19`: 12 nodes | `docs/visuals.md:14`: 10 nodes for a Discord image |
| C10 | Diagram direction | `docs/writing.md:93`: `flowchart LR` for data flow | `brief.md:19`: "More than five nodes: use flowchart TD" |
| C11 | What a page can load | `mcp.go:69-70`: "put CSS, scripts, images and data inline", "A page cannot load a CDN library, another artifact or any URL" | `mcp.go:317`: "scripts, styles and fonts may load only from /_lib/, as the template tool's pages do" |
| C12 | New page system | `.impeccable.md:461`: "New work is a sheet: `class="td sheet"`" | `.impeccable.md:69-72` and `DESIGN.md` requirement 1: Astryx |
| C13 | Colour enforcement | `.impeccable.md:470`: "Nothing enforces it" | `projects/jomcgi-site/web/src/contrast.test.tsx:440` fails on a colour in any other stylesheet |
| C14 | Outlines | `DESIGN.md:28`: "Nothing is boxed in ink." | `src/diagrams/diagrams.css` draws ink boxes. See `evidence/engineering-diagram-390-light.webp`. |
| C15 | Capitals | `brief.md:31`: "No uppercase or letter-spaced labels." | `diagrams.css:58,149`, `homelab-walkthrough.css:246,386,999`, landing `.eyebrow`, runbook `h2` |
| C16 | Focus colour | `.impeccable.md:484`: "never the UA default blue" | `palette.css:27` uses `#2f6bff`. `docs/visuals.md` sets no focus token. |
| C17 | Tier colours in posts | `docs/posts/README.md:43-48`: one tone for each memory tier, values in `technical-drawing.css` | `blog-content.mjs:46-50` maps GPU and hot to the same ink, and RAM and disk to the Good and Warning colours |
| C18 | Status colour as data | `docs/visuals.md:87`: status colours "never carry a data series" | Live blog figure: green is "next layer's stage-ahead", brown is "GPU idle" |
| C19 | Bosun prompt | `server-agents.md:1189` and `render/README.md:39` cite the prompt in `chart/values.yaml` | The prompt is not in the repository |

## 5. Token overlap and drift

Each colour cell shows the token, the light and dark values, and the WCAG
ratio on that surface's own ground. `=` is identical, `~` is under 0.03 in
OKLab, `≠` is drift. `house-1.css` has the same values as `house-2.css` for
each row shown, and lacks `--accent-strong`.

### 5.1 House family

| Role | `docs/visuals.md` (reference) | house-2.css | jomcgi.dev palette.css | Hindsight viewer app.css |
| --- | --- | --- | --- | --- |
| Ground | `#fbfbfa` / `#101012` | = --bg `#fbfbfa` / `#101012` | = --color-background-body `#fbfbfa` / `#101012` | = --page `#fbfbfa` / `#101012` |
| Raised surface | `#ffffff` / `#17171a` (1.04 / 1.06) | = --surface `#ffffff` / `#17171a` (1.04 / 1.06) | = --color-background-surface `#ffffff` / `#17171a` (1.04 / 1.06) | = --surface `#ffffff` / `#17171a` (1.04 / 1.06) |
| Primary ink | `#16161a` / `#ededf0` (17.43 / 16.27) | = --text `#16161a` / `#ededf0` (17.43 / 16.27) | = --color-text-primary `#16161a` / `#ededf0` (17.43 / 16.27) | = --ink `#16161a` / `#ededf0` (17.43 / 16.27) |
| Muted ink | `#63636b` / `#a3a3ab` (5.75 / 7.59) | = --muted `#63636b` / `#a3a3ab` (5.75 / 7.59) | = --color-text-secondary `#63636b` / `#a3a3ab` (5.75 / 7.59) | ~ --ink-muted `#63636b` / `#9c9ca6` (5.75 / 6.99) |
| Context line | `#86868c` / `#7c7c84` (3.50 / 4.59) | = --border-strong `#86868c` / `#7c7c84` (3.50 / 4.59) | = --color-border-emphasized `#86868c` / `#7c7c84` (3.50 / 4.59) | none |
| Edge | `#c2c1bf` / `#525359` (1.74 / 2.48) | = --edge `#c2c1bf` / `#525359` (1.74 / 2.48) | = --home-edge / --dial-edge `#c2c1bf` / `#525359` (1.74 / 2.48) | none |
| Hairline | `#e4e4e0` / `#2a2a2f` (1.23 / 1.33) | = --border `#e4e4e0` / `#2a2a2f` (1.23 / 1.33) | = --color-border `#e4e4e0` / `#2a2a2f` (1.23 / 1.33) | ~ --hairline `#e4e4e0` / `#2c2c33` (1.23 / 1.37) |
| Good | `#24613e` / `#8dd5a6` (7.11 / 11.04) | = --good `#24613e` / `#8dd5a6` (7.11 / 11.04) | = --color-blog-success `#24613e` / `#8dd5a6` (7.11 / 11.04) | none |
| Bad | `#ad2424` / `#ff9999` (6.64 / 9.29) | = --bad `#ad2424` / `#ff9999` (6.64 / 9.29) | = --lb-fail `#ad2424` / `#ff9999` (6.64 / 9.29) | none |
| Warning | `#904218` / `#efb68f` (6.81 / 10.64) | = --warn `#904218` / `#efb68f` (6.81 / 10.64) | = --color-blog-warning `#904218` / `#efb68f` (6.81 / 10.64) | none |
| Interface accent | `#16161a` / `#ededf0` (17.43 / 16.27) | ≠ --accent `#2f6bff` / `#5b8cff` (4.34 / 6.01) | = --color-accent `#16161a` / `#ededf0` (17.43 / 16.27) | = --ink `#16161a` / `#ededf0` (17.43 / 16.27) |
| Focus | none | --accent `#2f6bff` / `#5b8cff` (4.34 / 6.01) | --focus-outline-color `#2f6bff` / `#7da2ff` (4.34 / 7.68) | none |
| Focal data | `#f85d2e` / `#f99073` (3.07 / 8.39) | ≠ --accent (default mark) `#2f6bff` / `#5b8cff` (4.34 / 6.01) | ≠ --color-text-primary (charts are ink) `#16161a` / `#ededf0` (17.43 / 16.27) | = --focal `#f85d2e` / `#f99073` (3.07 / 8.39) |
| Comparison | `#3767cb` / `#5a89e6` (5.12 / 5.57) | ≠ --s2 `#c74d20` / `#df693c` (4.50 / 5.63) | ≠ --color-border-emphasized `#86868c` / `#7c7c84` (3.50 / 4.59) | = --comparison `#3767cb` / `#5a89e6` (5.12 / 5.57) |
| Third | `#2f938a` / `#39b7ac` (3.58 / 7.73) | ≠ --s3 `#11845b` / `#199e70` (4.53 / 5.58) | none | = --third `#2f938a` / `#39b7ac` (3.58 / 7.73) |

### 5.2 Other families

| Role | `docs/visuals.md` (reference) | notes.css | Discord render theme | factory-landing palette.css | Runbook server.py |
| --- | --- | --- | --- | --- | --- |
| Ground | `#fbfbfa` / `#101012` | ≠ --bg `#fbfbfa` / `#17171a` | ~ background `#ffffff` | ≠ --color-background-body `#ffffff` / `#181a20` | ≠ --ds-surface `#ffffff` / `#181a20` |
| Raised surface | `#ffffff` / `#17171a` (1.04 / 1.06) | ≠ --panel `#f2f2f0` / `#1f1f23` (1.08 / 1.09) | ≠ primaryColor `#eef2f7` (1.12) | ≠ --color-background-muted `#f5f6f8` / `#1c1e26` (1.08 / 1.05) | ≠ --ds-surface-raised `#f5f6f8` / `#1c1e26` (1.08 / 1.05) |
| Primary ink | `#16161a` / `#ededf0` (17.43 / 16.27) | ~ --ink `#1d1d1f` / `#e7e7ea` (16.25 / 14.50) | ≠ primaryTextColor / title.color `#0f172a` (17.85) | ≠ --color-text-primary `#26231c` / `#e8e5dc` (15.68 / 13.81) | ≠ --ds-ink `#26231c` / `#e8e5dc` (15.68 / 13.81) |
| Muted ink | `#63636b` / `#a3a3ab` (5.75 / 7.59) | ~ --muted `#6b6b70` / `#9a9aa2` (5.12 / 6.40) | ≠ axis.labelColor `#475569` (7.58) | ≠ --color-text-secondary `#625d50` / `#a5a297` (6.56 / 6.80) | ≠ --ds-ink-muted `#625d50` / `#a5a297` (6.56 / 6.80) |
| Context line | `#86868c` / `#7c7c84` (3.50 / 4.59) | none | ≠ lineColor `#64748b` (4.76) | ≠ --color-border-emphasized `#77766f` / `#82847e` (4.56 / 4.60) | ≠ --ds-line-strong `#77766f` / `#82847e` (4.56 / 4.60) |
| Edge | `#c2c1bf` / `#525359` (1.74 / 2.48) | none | ≠ primaryBorderColor `#94a3b8` (2.56) | none | none |
| Hairline | `#e4e4e0` / `#2a2a2f` (1.23 / 1.33) | ≠ --line `#dcdcd8` / `#34343a` (1.33 / 1.45) | ~ axis.gridColor `#e2e8f0` (1.23) | ≠ --color-border `#d5d7dc` / `#393b43` (1.44 / 1.56) | ≠ --ds-line `#d5d7dc` / `#393b43` (1.44 / 1.56) |
| Good | `#24613e` / `#8dd5a6` (7.11 / 11.04) | none | none | none | ≠ --ds-ok `#0b7f47` / `#6fbf8d` (5.07 / 7.88) |
| Bad | `#ad2424` / `#ff9999` (6.64 / 9.29) | none | none | none | ≠ --ds-err `#b42328` / `#ff8377` (6.54 / 7.26) |
| Warning | `#904218` / `#efb68f` (6.81 / 10.64) | ≠ --unresolved `#9a6b00` / `#e0b25a` (4.53 / 9.10) | none | none | ≠ --ds-warn `#8a5700` / `#d0a050` (6.10 / 7.31) |
| Interface accent | `#16161a` / `#ededf0` (17.43 / 16.27) | ≠ --accent `#2f5fd0` / `#8fb0ff` (5.53 / 8.37) | none | ≠ --color-accent `#1f4f9f` / `#d3a45f` (7.84 / 7.66) | ≠ --ds-accent `#1f4f9f` / `#d3a45f` (7.84 / 7.66) |
| Focus | none | none | none | --focus-outline-color `#1f4f9f` / `#d3a45f` (7.84 / 7.66) | --ds-accent `#1f4f9f` / `#d3a45f` (7.84 / 7.66) |
| Focal data | `#f85d2e` / `#f99073` (3.07 / 8.39) | none | ≠ mark.color `#2a78d6` (4.42) | none | ≠ --ds-series-1 `#0b6bff` / `#63a8ff` (4.60 / 7.10) |
| Comparison | `#3767cb` / `#5a89e6` (5.12 / 5.57) | none | ≠ range.category[1] `#eb6834` (3.20) | none | none |
| Third | `#2f938a` / `#39b7ac` (3.58 / 7.73) | none | ≠ range.category[2] `#1baf7a` (2.82) | none | none |

The Grimoire friends theme equals the runbook column on each shared colour
role. The Grimoire corpus and join page use the same ink, ground and accent.

### 5.3 Series, type, shape and motion

| Role | `docs/visuals.md` | house-2.css | notes.css | Discord render theme | jomcgi.dev | Factory landing | Runbook, Hindsight |
| --- | --- | --- | --- | --- | --- | --- | --- |
| Series palette | 3 per colourway | ≠ 8 (`--s1` to `--s8`) | none | ≠ 8, other values | ≠ 8 (`--lb-provider-*`, equal to house-2) | none | Runbook ≠ 1; Hindsight = Jasper 3 |
| Text font | Inter | = Inter | ≠ `system-ui` | = Inter | = Inter | ≠ Avenir Next | Runbook ≠ Schibsted, not shipped; Hindsight ~ Inter, not shipped |
| Display font | Inter | ≠ Schibsted Grotesk | ≠ `system-ui` | = Inter | = Inter; home ≠ Schibsted | ≠ Iowan serif | ≠ as text font |
| Mono font | System mono | = | = | none | = | = | = |
| Control radius | 6 px | = 6 px | = 6 px, also 4 px | none | = 6 px, inner 3 px | ≠ 0 | Runbook ≠ 0; Hindsight = 6 px |
| Container radius | 10 px | = 10 px | ≠ 8 px | table = 10 px | = 10 px | ≠ 0 | Runbook ≠ 0; Hindsight = 10 px |
| Shadow | Off | ≠ `0 3px 0` hard offset | = off | = off | = off; home exception | = off | = off |
| Smallest text | 12 px | = 12 px | ≠ 11 px, scaled down | = 14 px | ≠ 10 px (`homelab-walkthrough.css:492`) | = 12 px | = 12 px |
| Body text | none stated | 16 to 18 px, fluid | 16 px | 14 to 15 px | 16 px | 16 px | 16 px; Hindsight 14 px |
| Page title | none stated | 33.6 px at 390, 58.7 px at 1360 | 32 px | 18 px | 32 to 52 px; `/factory` 40 to 88 px | 40 px | 28 px; Hindsight 18 px |
| Spacing unit | none stated | rem values, no scale | px values | Vega and Mermaid gaps | Astryx `--spacing-*` and rem | Astryx `--spacing-*` | px values |
| Motion | none stated | 450 ms entry, 150 ms state | none | none | 70 to 220 ms, up to 1.1 s loop | Astryx | none |

### 5.4 Ratios below the bar

| Pair | Ratio | Bar | Where |
| --- | --- | --- | --- |
| House-2 `--accent` on light ground | 4.34 | 4.5 for normal text | `house-2.css:225` uses it on large text only, which needs 3.0 |
| House-2 `--accent` on `--muted-bg` | 4.01 | 4.5 for normal text | Any agent page that sets it on a filled block |
| Render series 3 `#1baf7a` on white | 2.82 | 3.0 for a fill | `render/theme/vega-lite.json` |
| Render series 4 `#eda100` on white | 2.17 | 3.0 | Same |
| Render series 5 `#e87ba4` on white | 2.69 | 3.0 | Same |
| White pie label on series 2, 3, 4, 5, 8 | 3.20, 2.82, 2.17, 2.69, 3.95 | 4.5 for 14 px text | `render/theme/mermaid.json` `pieSectionTextColor` |
| Hikes effort 1, 2, 3 on light ground | 1.96, 1.47, 2.77 | 3.0 | `palette.css:105-107`; the test marks them decorative |
| Edge on light ground | 1.74 | 3.0 if it is the only boundary | All house surfaces |
| Notes graph line on dark ground | 1.45 | 3.0, because the line is the data | `notes.css:207` |
| Mermaid node border on white | 2.56 | 3.0 if it is the only boundary | `render/theme/mermaid.json` |

All ink, muted and status text passes 4.5:1 on its own ground.

### 5.5 Colours that readers can confuse

| Pair | OKLab distance | Effect |
| --- | --- | --- |
| Jasper focal and Bad, dark | 0.048 | A focal series reads as an error |
| Jasper focal and Warning, dark | 0.086 | Same |
| House series 2 and 8, light | 0.050 | Two series look alike |
| House series 8 and Bad, light | 0.063 | A series reads as an error |
| Landing accent and sheet warning, dark | 0.017 | A link reads as a warning on the runbook page |

The guide's separation gate is 0.10 (`docs/visuals.md:133`).

## 6. Component overlap

| Role | Bosun `house-2.css` | jomcgi.dev | Factory landing | Runbook | Notes viewer | Hindsight viewer | Discord image |
| --- | --- | --- | --- | --- | --- | --- | --- |
| Page header or hero | `.hero`, `.lede`, `.meta` | `site.css` title, `h1` | `.factory-head` | `.kicker` + `h1` | `h1.note-title` | `.topbar`, `.server-name` | none |
| Section head | `.section-head` | `SectionHead` | `section > h2` | `section h2` | Markdown `h2` | none | none |
| Stat or KPI | `.stats`, `.stat`, `.delta` | leaderboard stat block, `/factory` headline | none | `.row b` | none | `.series-item .n` | none |
| Card | `.card` | Astryx Card, ClickableCard | none | `section` | none | `.server-card` | none |
| Callout or notice | `.callout` + `.good`, `.warn`, `.bad` | `NotAvailable`, `LoadNotice`, Astryx EmptyState | `.factory-notice` | none | none | `.status-msg` | none |
| Steps | `ol.steps` | Astryx Stepper | none | `pre` text | none | none | none |
| Timeline | `ol.timeline` | `.event` list, `LifecycleDial` | none | none | none | none | gantt |
| Comparison or option | `.compare`, `.option.pick` | none | `.decision-choices` | none | none | none | none |
| Table | `.table`, `.table-wrap` | Raw `table` with `.table-scroll`, `.table-wrap` | none | `.row` | Markdown table | none | `table.rs` |
| Badge or status mark | `.badge`, `.chip` | `Status`, `.homelab-status`, `.severity` | plain words | `.chip.ok`, `.err`, `.warn` | `.unresolved` | `.swatch` | emoji |
| Button | `.btn`, `.btn.primary` | Astryx Button, `.scheme` | Astryx Button | `.btn`, `button` | none | `.action-btn`, `.secondary-btn` | none |
| Segmented or tabs | `.seg` | Astryx TabList, SegmentedControl, ToggleButton; `.lb-page .seg` | none | none | none | `.tab`, `.mode-btn`, `.filter-btn` | none |
| Toggle | `.toggle` | Astryx Switch, CheckboxInput | none | none | none | none | none |
| Input | none | Astryx TextInput, Selector | none | none | `.search input` | `.search-input`, `.select-ctrl` | none |
| Code block | `pre.code` | `.engineering-code`, Astryx Markdown, blog `pre` | none | `pre` | Markdown `pre` | `.mono` | none |
| Chart figure | `.figure` + `.chart` (Vega) | `DashboardChart`, `Charts`, `leaderboard-charts` | none | `graph()` | none | `.bar-svg` | Vega PNG |
| Diagram figure | `.figure` + `pre.mermaid` | `Diagram` parts, blog SVG | none | none | `graph.js` | none | Mermaid PNG |
| Key or legend | Vega legend | `StateKey`, leaderboard legend, `Key / Part` table | none | none | none | `.series-labels` | Vega or pie legend |
| Provenance footer | `.page-foot`, `figcaption` | "Updated" sentence | "Updated" in the header | none | none | `.footer` | none |
| Nav or trail | none | `SiteNav`, `Trail`, `PagerLink` | tool links | `.index` | `.bar`, `.tree` | `.back-link`, `.tabs` | none |

**Duplicated implementations**

| Piece | Count | Where |
| --- | --- | --- |
| Status mark | 8 | `.badge`, `Status`, `.homelab-status`, `.severity`, runbook `.chip`, alert embed, `.swatch`, table emoji |
| Segmented control | 4 | `house-2.css:689`, `leaderboard.css:121`, Hindsight `.mode-btn`, Astryx SegmentedControl |
| Chart theme | 6 | `house-2.js`, `theme/vega-lite.json`, Astryx charts, `leaderboard-charts.tsx`, runbook `graph()`, `graph.go` |
| Diagram style | 5 | `house-2.js` Mermaid, `theme/mermaid.json`, `diagrams.css`, Haynes `figlib.py`, `graph.js` |
| Technical-drawing palette | 5 | Landing, runbook, join page, friends theme, corpus. Several cite `projects/design-system`, which `docs/archive.md:13` lists as archived. |
| Table | 5 | House, blog, leaderboard, notes viewer, `table.rs` |

**Missing on every surface**

- A shared decision card with 2 to 4 options and the recommended option first. Only
  the landing page has a private version (`App.tsx:158-177`).
- A chart footer with source, unit and date. No example and no template
  carries all three.
- A shared mark for "data is loading", "data is old" and "data did not load".
  Only `/factory` has the words "Did not load" (`src/factory/parts.tsx:237-248`),
  and its phone capture did not show them.
- A cue that a table or diagram scrolls sideways.
- A before-and-after pair, a test-evidence block and a file or diff reference
  for artifacts.
- A phone form for a wide diagram.

## 7. UX audit

44 px is the bar in the audit brief and in WCAG 2.5.5 (AAA). WCAG 2.5.8 (AA)
needs 24 px. Severity is **B** (blocks reading), **H** (hurts) or **P**
(polish). "V" is a check in `docs/visuals.md`, "D" is a requirement in
`DESIGN.md`.

### 7.1 Findings

| Id | Surface | Viewport | Theme | Sev | Evidence | Rule broken |
| --- | --- | --- | --- | --- | --- | --- |
| U1 | Runbook, harness | 390 | both | B | `evidence/runbook-390-light.webp`. The value has `white-space: nowrap` (`server.py:194`), so the label sets one letter per line for about 650 px. The page also scrolls sideways by 3 px. | V6, WCAG 1.4.10 |
| U2 | `/factory`, live | 390 | light | B | `evidence/factory-top-390-light.webp`. The headline counts only the issue files that arrived, so it read 225 shipped when many had not. The project row read 807. The loaded page read 888 (`evidence/factory-1360-dark.webp`). The story file has no `issues` index, so `src/factory/data.ts` reads all 1,367 issue files. | V3, D5, D11 |
| U3 | `/factory` grid | both | both | H | An unread square and a Stopped square share one rule (`src/factory/page.css:449-453`). A loading grid reads as a mostly stopped factory. | D5, V9 |
| U4 | `/factory`, live | 390 | light | B | `evidence/factory-unavailable-390-light.webp`. When reads failed, the page showed "Story not available." for 42 s, with no cause and no retry control. | D3, WCAG 4.1.3 |
| U5 | `/factory` burn-up chart | 390 | both | B | `evidence/factory-chart-390-light.webp`. The date labels print over each other. | V6, D3 |
| U6 | `/factory` burn-up chart | both | both | H | Same image, and the desktop page. The axis label "1000" is clipped to "000". | V3, V6 |
| U7 | Blog figures, live | 390 | both | B | `evidence/blog-figure-390-light.webp`. Text in the four diagram and chart SVGs that keep a fixed `viewBox` renders at 5.0 to 8.1 px. A fifth renders at 8.8 to 10.1 px. | V6 |
| U8 | Notes graph, harness | 390 | both | B | `evidence/notes-graph-390-dark.webp`. Labels render at 3.0 px. At 1360 px they render at 6.6 px. The links between notes have 1.33:1 and 1.45:1. | V6, V7 |
| U9 | Notes graph | 390 | both | B | `graph.js:137-168` zooms with a wheel and pans with one pointer. A phone has no zoom, and the page text says "Scroll to zoom". | WCAG 2.5.1 |
| U10 | Leaderboard plot, live | 390 | both | B | `evidence/leaderboard-plot-390-light.webp`. Plot text renders at 7.4 px. | V6 |
| U11 | Artifact explainer | 390 | both | B | `evidence/artifact-explainer-390-light.webp`. The diagram has a 576 px minimum (`house-2.css:565`). Its text renders at 9.9 px and two of four actors are off screen, with no scroll cue. | V6 |
| U12 | Artifact explainer table | 390 | both | H | Same image. The "Balance" column, which holds the only "denied", is cut. | V6 |
| U13 | Artifact report | 390 | both | H | `evidence/artifact-report-390-light.webp`. Four stat tiles stack, so the first chart starts near 925 px, below one 844 px screen. | D3 |
| U14 | Artifact report | both | both | H | `evidence/artifact-report-1360-dark.webp`. Chart titles are "Merged per day" and "Review rounds per PR". No chart states a source, unit or date. | V1, V4 |
| U15 | Artifact report | both | both | H | `examples/report.html:105` sets `"zero": false`. A fall from 2.6 to 1.4 fills the full height, with no label for the cut axis. Bars also carry no values. | V3 |
| U16 | Artifact report | both | both | P | The page covers "21 to 27 Nov" (line 27) and lists an event on "Fri 28" (line 132). Agents copy this example. | V3 |
| U17 | Artifact report | both | both | H | "-0.3" is green and "+7" is red, with no word or base period. The badge says "healthy" while queue ejections rose. | V9, WCAG 1.4.1 |
| U18 | Artifact comparison | 390 | both | H | `evidence/artifact-comparison-390-light.webp`. "0.4 s" and "130 MB" break between number and unit. | V6 |
| U19 | Artifact comparison | both | both | H | Counts 4, 1 and 0 sit in pills with red, brown and green dots. No word says which is worse. | V5, WCAG 1.4.1 |
| U20 | All artifacts | 390 | both | P | Six steps take six shadowed cards, about 650 px tall. Each section has a heading, a lede and a frame. | V5 |
| U21 | All artifacts | both | both | H | Footers, captions, stat labels, eyebrows and table heads are 12 px mono (`house-2.css:176,329,434,553,606,622`). | V6 at 14 px for facts |
| U22 | Hindsight, harness | 390 | both | H | `evidence/hindsight-390-light.webp`. Two empty chips and "Load more" show while `hidden`. `display` in `app.css:405` and `:668` overrides the attribute. | D2 |
| U23 | Hindsight | 390 | both | H | All 22 targets are under 44 px. Filters are 28 px tall. The chip's clear button is 11 by 18 px. | WCAG 2.5.8 for the clear button |
| U24 | Hindsight | 390 | both | H | The search field is 14 px and the select is 12 px, so iOS Safari zooms on focus. The search hint is cut mid-word. | Audit brief: inputs at 16 px |
| U25 | Hindsight | both | both | H | `app.css:230` and `:720` remove the focus outline. Only a border colour is left. | WCAG 2.4.7, 2.4.11 |
| U26 | Hindsight | 390 | both | P | The bank identifier prints in the host line, scope line, footer source and footer access. 591 of 904 characters are 12 px. | D2, D9 |
| U27 | Notes viewer, harness | 390 | both | H | `evidence/notes-home-390-light.webp`. The open tree puts a note's title at about 380 px with 8 notes. The distance grows with the vault. | DESIGN "Space and shape" |
| U28 | Notes viewer | 390 | both | H | Tree links are 24 px tall and folder rows 22 px. | WCAG 2.5.8 for folder rows |
| U29 | Notes viewer | both | both | P | A note with its own `# title` prints two page titles. | D9 |
| U30 | `/factory` grid | 390 | both | H | 1,367 links are 14 by 14 px with a 2 px gap. "Show all" lists give a second path to some issues, so the AA exception for an equivalent control can apply. | WCAG 2.5.5 |
| U31 | Leaderboard | 390 | both | H | 67 of 75 targets are under 44 px. Checkboxes are 13 px and the search field is 14 px. The segmented control wraps to two rows with broken borders. | Audit brief |
| U32 | Blog replay | 390 | both | H | "Play" and "Prompt" are 11.2 px text. The prompt control is 20 px tall. The slider track is 3 px tall. | V6, WCAG 2.5.8 |
| U33 | Site brand link | 390 | both | P | "jomcgi.dev" is 82 by 26 px on every page. | Audit brief |
| U34 | Home, live | 390 | both | P | `evidence/home-390-dark.webp`. Text in the plate and footer is 11.5 px. Footer links are 19 px tall. "cv" and "homelab" appear twice. | `DESIGN.md:21`, D12 |
| U35 | Engineering, live | 390 | both | H | The page is 22,726 px tall, about 27 screens. The section index is one sideways row of 11 items, 2,273 px wide. | D3 |
| U36 | Engineering, live | 1360 | both | P | At least seven of eleven diagrams scroll sideways inside an 872 px column. | V6 |
| U37 | Walkthrough post | 390 | both | H | Source only: the walkthrough post sets labels at 10 px (`homelab-walkthrough.css:492,624,645`). Its URL returned 404 on the live site. | `DESIGN.md:21` |
| U38 | Runbook | both | both | H | The sparkline scales to its own minimum and maximum, draws no threshold and prints "84.8885 to 90.0433". The check limit of 90 is not on the page. | V2, V3 |
| U39 | Runbook | both | both | P | Operator steps print Markdown backticks and hard line breaks in a `pre`. | D2 |
| U40 | Alert graph | phone chat | one | H | `alert-relay/testdata/graph.png` is 760 px wide with 13 px bitmap text, so it reads near 6 px at phone width. It has no title or unit. | V1, V4, V6 |
| U41 | Discord images | phone chat | one | H | `render/goldens/busy.png` is a 1,319 by 4,095 px flowchart. `bar.png` is 936 by 2,272 px for two bars. | V6, writing "wide to tall" |
| U42 | Discord images | both | one | H | No image has a description. `MediaItem` carries only a URL (`render.go:147`, `rest.go:59`). | WCAG 1.1.1 |
| U43 | Artifact charts | both | both | P | `house-2.js` reads theme colours once. A system theme change after load leaves old chart colours. | V7 |
| U44 | Artifact diagrams | both | both | H | The Mermaid SVG has no accessible name in the capture, and charts depend on the caption. | WCAG 1.1.1 |
| U45 | `/factory` diffs | both | both | P | Removed lines use the Warning colour, not Bad (`page.css:1264`). | D5 |
| U46 | Bare pages | 390 | light | H | The revert review page has no viewport tag and no styles (`runbook.go:52`). | WCAG 1.4.10 |

### 7.2 Themes, motion, focus and place

| Topic | Result |
| --- | --- |
| Horizontal page overflow at 390 px | Runbook only, 3 px. All other captured pages fit. |
| Light and dark parity | Layouts match on each captured page. Artifact callouts turn blue-grey in dark (`--panel-muted #1c1e26`), off the neutral ladder. |
| Muted text | Passes 4.5:1 on each surface. Lowest is notes on its panel at 4.73. |
| Reduced motion | Handled in `house-2.css:799`, `blog.css`, `home.css:462`, `homelab-walkthrough.css:558` and `factory/page.css:1292`. The two viewers do not animate. |
| Focus | House-2, site, landing and runbook set an outline. The notes viewer uses the browser default. Hindsight removes it (U25). |
| Reader's place | `/factory` restores scroll and open lists (D6). Hindsight keeps tab, filter and query in memory, so a reload loses them. The landing page polls each 30 s and keeps its expanded item. |

### 7.3 State language on each surface

| Surface | Words | Mark | Colour |
| --- | --- | --- | --- |
| `/factory` issues | Working, In review, In merge queue, Shipped, Stopped, unread | 10 px square: outline or solid | Blue, ink, 55% ink, grey |
| `/factory` findings | Severity word from the review; only "high" has its own style | Left rule and weight | Ink and grey |
| `/homelab` projects | Live, Moving, Not deployed, Experiment, Retired | 10 px square: solid, outline, dashed, grey | Ink and grey |
| Factory landing | Raw connector states with spaces, plus Needs you, In flight, Shipped recently | none | none |
| Runbook | Pass, Fail, Unknown · no samples | Outlined box, capitals | Green, red, amber |
| Alert post | Summary text, "resolved after" | 🟢 🟠 🔴 | Discord green, orange, red |
| Bosun artifact | Free words: "healthy", "shown", "masked", "denied"; `done`, `now` | Pill with 7 px dot; timeline dot | Green, brown, red; blue for now |
| Discord table | ✅ 🚧 ❌ | Emoji | Emoji |
| Leaderboard | pass, fail | Square | Ink and Bad |
| Hindsight | World fact, Experience, Observation | Square | Jasper hues, as categories |

- Blue means "in review" on `/factory`, "current step" in artifacts, "link" in
  notes and "info" in callouts.
- An outlined square means Working on `/factory`, Stopped on `/factory`, and
  moving on `/homelab`.
- Orange means firing in alert posts, focal data in the guide, and Observation
  in Hindsight.
- `/factory` shows 888 "Shipped" and 807 "merged" on one page. `DESIGN.md`
  defines the difference. The page does not.

## 8. Enforcement today

| Check | Covers | Checks | Blocks |
| --- | --- | --- | --- |
| `web/src/contrast.test.tsx` | jomcgi.dev | Token roles, text 4.5:1, marks 3:1, no colour outside `palette.css`, no inline style | yes |
| `web/src/a11y.test.tsx` | jomcgi.dev | axe structure on each page, no layout | yes |
| `web/browser.test.mjs` | jomcgi.dev | axe contrast, CSP, errors, page overflow at 390 and 1440 px, both themes | yes |
| `check/` PostSync job | jomcgi.dev | Same at 390 and 1280 px on the stage host | Fails the sync |
| `web/budget.mjs` | jomcgi.dev | 500 KiB gzip script per page | yes |
| `web/preview-shots.mjs` | jomcgi.dev | Takes screenshots for a person or agent | no |
| `artifacts/lint.go` | Bosun pages | House link and version, emoji, own palette, colour literals | no, warns after storage |
| `libs/sri_test.py` | House files | Frozen bytes, integrity, load paths | yes |
| `render/fidelity.py` | Discord images | Byte-equal goldens | Run by hand |
| `alert-relay/main_test.go` | Alert graph | Golden PNG | yes |
| `friends/src/rules.test.ts` | Grimoire friends | Astryx only, no colour literals, no inline styles | yes |
| `posts/gen_posts_manifest.py` | Blog SVG | Safe SVG, size, public content | yes |
| `check_bundles.py` | Docs | Document structure and Mermaid fences | yes |

**What nothing checks**

- The `docs/visuals.md` checklist, on any surface. `REVIEW.md` has no design
  lens, and `projects/factory/v2/worker/review/prompt.go` names no guide.
- Text size after SVG scaling, target size, input size and focus outline.
- Overlap or clipping of chart labels. U5 and U6 are live and passed each gate.
- Visual change. No test compares screenshots.
- Equality of the shared tokens across the hand copies.
- Claim titles, source, unit and date on a chart.
- Rendered CSS on the landing page, runbooks and both viewers.
- Loading and failed states with production data size.

## 9. Open questions and unknowns

| # | Question | Why it matters |
| --- | --- | --- |
| Q1 | Is Bosun live with a visual prompt that is outside this repository? | It decides whether a brief change reaches the agent. |
| Q2 | Does the interface stay ink on artifacts, or does blue stay for focus and "in progress"? | C1, C2 and C16 depend on it. The guide has no focus token. |
| Q3 | Does Joe want the technical-drawing family on the landing page, runbooks and Grimoire? | Five hand copies follow or converge. |
| Q4 | Is Grimoire in scope? It is a separate product with its own register. | It has four of the surfaces in section 2. |
| Q5 | Which floor applies: 12 px or 14 px? | C7 and C8. |
| Q6 | Which context-line or focal value changes, so that gate 4 passes on light? | The guide's default palette fails its own rule. |
| Q7 | Why does the published story omit the `issues` index? | The type marks it optional and the reader supports it. `projects/factory-storyboard/runtime.py:333` does not write it. |
| Q8 | How many live artifacts still load `house-1.css`? | It decides how long the frozen file stays. |

**Not verified.** The audit did not open pages behind sign-in: the landing page,
live runbooks, both live viewers, Grafana, itsaplan, Grimoire and real Bosun
artifacts. Harness findings use sample data. The connection errors behind U2 and U4
came partly from the build host's network. The finding is the design
of the failed state. The failure rate is not a finding. The live site can lag
`main`: the walkthrough post is in the repository and returned 404. iOS zoom
(U24) follows from the font size and
was not tested on a device.

## 10. Where the plan answers each finding

"03" is [03-unified-architecture-plan.md](03-unified-architecture-plan.md).

| Finding | Answer |
| --- | --- |
| Three visual families and many hand copies (sections 1, 5) | 03 section 4: one token file with generated outputs and a drift check |
| The accent conflict (C1, C2, C16) | 03 decision D3, and the `action`, `select` and `focus` roles |
| The other contradictions (C3 to C19) | 03 phase P1 |
| Agents are routed to an archive | 03 phase P1 |
| Chart text is unreadable at 390 px (section 7) | 03 section 5.2: a chart is drawn at true pixel size. The render gate measures computed text size |
| Discord images shrink on a phone | 03 section 5.4: the 2x phone layout |
| Ten state vocabularies (section 7.3) | 03 section 5.5: one state language |
| Missing pieces (section 6) | 03 section 5.3: Compare, Foot, the state pieces, Table and Flow |
| The lint warns after storage (section 8) | 03 section 9: the lint and the render gate block before storage |
| Nothing checks the guide's gates (section 8) | 03 section 9: token gates in CI |
| The guide fails its own gate 4 (Q6) | 03 section 4.4 and decision D4 |
| Interactive pages are local only (section 3) | 03 sections 6 and 7: typed blocks, and Roam behind sign-in |
| The Drift table is incomplete (section 2) | 03 phase P1 records all surfaces. Section 11 lists the exceptions |

One finding is outside the design system. The wrong `/factory` headline (U2, Q7)
is a data fault in the story publisher. The plan gives that page a shared mark
for "did not load". The publisher still needs its own fix.
