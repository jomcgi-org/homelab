# Audit notes

Raw notes behind [01-inventory-and-ux-audit.md](../01-inventory-and-ux-audit.md).
The source revision is `4f434fbfdb`. The capture date is 2026-12-22.

## Method

| Step | How |
| --- | --- |
| Contrast | A script computed WCAG 2.2 relative luminance and OKLab distance from the values in each token file. Output is `token-drift.json`. |
| Bosun pages | A local server gave the three files in `projects/factory/discord/artifacts/examples/`. `/_lib/` resolved to the repository house files and the npm releases named in `libs/libs.bzl`. Integrity checks passed in the browser. |
| Notes viewer | The Go handler ran through a test overlay outside the repository, with 8 sample notes. |
| Hindsight viewer | The Go handler ran the same way, with a fake memory service and 3 sample memories. |
| Runbook page | `runbooks/server.py` ran with a replaced `query` function that returned one Codex grant series. |
| jomcgi.dev | Headless Chromium opened the public pages. |
| Viewports | 390 by 844 at 2x with touch, and 1360 by 900 at 1x, in light and dark. |

A full-page phone capture of `/factory` repeated the page top after about
5,400 px. This is a capture limit of headless Chromium. It is not a finding.

## Measurements in the light theme

"Small" counts links, buttons, inputs, selects and summaries under 44 px in
width or height. "Not inline" leaves out links inside a sentence. Sizes in SVG
include the SVG scale.

| Page | Width | Page height | Targets | Small | Not inline | Smallest text | Inputs |
| --- | --- | --- | --- | --- | --- | --- | --- |
| artifact-explainer | 390 | 2503 | 0 | 0 | 0 | 9.9 px | none |
| artifact-explainer | 1360 | 2384 | 0 | 0 | 0 | 13.4 px | none |
| artifact-report | 390 | 2849 | 0 | 0 | 0 | 12 px | none |
| artifact-report | 1360 | 1777 | 0 | 0 | 0 | 12 px | none |
| artifact-comparison | 390 | 1952 | 0 | 0 | 0 | 12 px | none |
| artifact-comparison | 1360 | 1561 | 0 | 0 | 0 | 13.4 px | none |
| notes-home | 390 | 1174 | 22 | 22 | 15 | 14 px | 16px |
| notes-home | 1360 | 907 | 22 | 22 | 15 | 14 px | 16px |
| notes-graph | 390 | 1142 | 23 | 23 | 23 | 3 px | 16px |
| notes-graph | 1360 | 907 | 23 | 23 | 23 | 6.6 px | 16px |
| hindsight | 390 | 999 | 22 | 22 | 22 | 12 px | 12px, 14px |
| hindsight | 1360 | 900 | 22 | 22 | 22 | 12 px | 12px, 14px |
| runbook | 390 | 1701 | 0 | 0 | 0 | 12 px | none |
| runbook | 1360 | 900 | 0 | 0 | 0 | 12 px | none |
| site-home | 390 | 844 | 13 | 8 | 7 | 11.5 px | none |
| site-home | 1360 | 900 | 14 | 8 | 7 | 12.5 px | none |
| site-factory | 390 | 7589 | 1408 | 1375 | 1375 | 14 px | none |
| site-factory | 1360 | 4405 | 1408 | 1375 | 1375 | 14 px | none |
| site-blog | 390 | 14605 | 49 | 39 | 11 | 5 px | 16px |
| site-blog | 1360 | 11237 | 49 | 39 | 11 | 10.4 px | 16px |
| site-engineering | 390 | 22726 | 28 | 9 | 2 | 12 px | none |
| site-engineering | 1360 | 11534 | 28 | 9 | 2 | 12 px | none |
| site-homelab | 390 | 7215 | 33 | 6 | 4 | 14 px | none |
| site-homelab | 1360 | 5182 | 33 | 7 | 4 | 14 px | none |
| site-leaderboard | 390 | 7802 | 75 | 67 | 67 | 7.4 px | 14px |
| site-leaderboard | 1360 | 4705 | 75 | 67 | 67 | 12 px | 14px |

The dark theme gave the same page widths on each page.

### SVG text on the live blog post at 390 px

| Figure | viewBox | Rendered width | Text sizes |
| --- | --- | --- | --- |
| One layer: 10 of 512 routed experts | 720 x 320 | 324 px | 5.0 px |
| Bandwidth constraints for expert tiers | 480 x 300 | 324 px | 8.8, 10.1 px |
| Prefetch in small batches | 640 x 232 | 324 px | 5.6, 6.1, 6.6 px |
| When does a 7-token draft pay | 640 x 246 | 324 px | 5.6 px |
| Tokens per second by requests | 480 x 200 | 324 px | 8.1 px |

## `/factory` loading

| Fact | Value |
| --- | --- |
| Manifest at 22:55 UTC | 1,367 issues, 1 goal, 1,112 sessions |
| Story file | 215,670 bytes, no `issues` key |
| `stats.shipped` | 807 |
| Headline after a full load, desktop dark | 888 of 1367 |
| Headline with files missing, phone light | 225 of 1367; the capture log lists failed issue reads |
| Reader concurrency | 16 (`projects/jomcgi-site/web/src/factory/data.ts`) |

One later load made 2,499 requests in 42 s. Of these, 1,858 ended with
`ERR_CONNECTION_CLOSED` and 162 with `ERR_NETWORK_CHANGED`. The second error
comes from the build host, so the failure rate says nothing about a phone. The
page showed "Story not available." for that whole time.

`projects/factory-storyboard/runtime.py:333-334` writes `recentlyShipped` and
`workInProgress`. No Python file there writes the optional story `issues` list
of `schema/types.ts:60`. The reader then falls back to each issue file.

## Contrast and separation output

```text
Below the bar
TEXT<4.5 interface_accent house-2.css Light #2f6bff 4.34
TEXT<4.5 interface_accent house-1.css Light #2f6bff 4.34
FILL<3 third render theme (Discord PNG) Light #1baf7a 2.82
FILL<3 series_3 render theme (Discord PNG) Light #1baf7a 2.82
FILL<3 series_4 render theme (Discord PNG) Light #eda100 2.17
FILL<3 series_5 render theme (Discord PNG) Light #e87ba4 2.69
FILL<3 hikes_effort_1 jomcgi.dev palette.css Light #84c91e 1.96
FILL<3 hikes_effort_2 jomcgi.dev palette.css Light #ffcb1f 1.47
FILL<3 hikes_effort_3 jomcgi.dev palette.css Light #ff6a00 2.77

Other pairs
pie label white on slice #2a78d6 4.42
pie label white on slice #eb6834 3.2
pie label white on slice #1baf7a 2.82
pie label white on slice #eda100 2.17
pie label white on slice #e87ba4 2.69
pie label white on slice #008300 4.95
pie label white on slice #6250d6 5.77
pie label white on slice #e34948 3.95
house-2 on-accent on accent light 4.5
house-2 on-accent dark 6.01
muted on muted-bg light 5.31
muted on muted-bg dark 6.71
accent on muted-bg light 4.01
accent-strong on muted-bg 5.5
notes muted on panel L 4.73
notes muted on panel D 5.88
glass-dim on glass 6.16
house axis edge L 1.74
table header render 9.45
discord orange embed on dark 5.76
home-green L on ground 3.83
walkthrough muted 5.95
inline highlight DBEAFE on white 1.22

OKLab distance
focal dark vs Bad dark 0.048
focal dark vs Warning dark 0.086
focal light vs Bad light 0.191
s8 vs Bad L 0.063
s8 vs Bad D 0.125
s6 vs Good L 0.13
s3 vs s6 L 0.083
s3 vs s6 D 0.091
s2 vs s8 L 0.05
s2 vs s8 D 0.052
landing accent D vs sheet warn D 0.017
house accent L vs s1 L 0.072
house accent D vs s1 D 0.052
factory review vs focus D 0.073
ink-muted hind vs house D 0.022
line vs hairline L 0.005
line vs hairline D 0.032
render s2 vs s8 0.071
render s3 vs s6 0.156
```

`fill` checks use 3:1. `text` checks use 4.5:1. The hikes ramp has the role
"decorative" in `contrast.test.tsx`, so that test accepts it.

## The removed Bosun prompt

`git show 03a9ee777b^:projects/factory/chart/values.yaml`, near line 898, held
these visual rules:

- Use inline Mermaid and Vega-Lite for quick images: one small chart, or one
  story of about 10 nodes, with no groups and no emoji.
- Use `classDef` to mark one or two nodes with fill `#DBEAFE` or `#FEF3C7` and
  stroke `#2A78D6` or `#EDA100`. These colours are outside the house layer.
- Use Vega-Lite for data. Draw about 600 px wide. A chain of more than 4 nodes
  goes top to bottom.
- Give an SVG a `viewBox` near 600 wide and text of 14 or larger.
- For a bigger visual, call the template tool.

`git grep 'Visual style'` at the audited revision finds only
`projects/factory/discord/server-agents.md`. `projects/bosun/ARCHITECTURE.md`
marks enrolment as `designed`.

## What the images show

| File in `evidence/` | Source | What it shows |
| --- | --- | --- |
| `artifact-explainer-390-light.webp` | Harness | Cut table column, cut sequence diagram, shadowed step cards |
| `artifact-report-390-light.webp` | Harness | Eyebrow, chips and four stacked tiles before the first chart |
| `artifact-report-1360-dark.webp` | Harness | Label titles, blue bars, no source or date on a chart |
| `artifact-comparison-390-light.webp` | Harness | Units on their own line, dots with a bare count |
| `runbook-390-light.webp` | Harness | One letter per line in "Codex grant windows" |
| `notes-home-390-light.webp` | Harness | Open tree above the note, two titles |
| `notes-graph-390-dark.webp` | Harness | 3 px labels, faint links, unused area |
| `hindsight-390-light.webp` | Harness | Two empty chips, 12 px controls, repeated bank identifier |
| `factory-top-390-light.webp` | Live | Partial headline, unread squares that look stopped |
| `factory-chart-390-light.webp` | Live | Colliding date labels, "1000" cut to "000" |
| `factory-1360-dark.webp` | Live | Fully loaded grid and key |
| `factory-unavailable-390-light.webp` | Live | Failed state with no cause or control |
| `blog-figure-390-light.webp` | Live | Exploded view with 5 px labels |
| `engineering-diagram-390-light.webp` | Live | Ink boxes, capital mono labels; it fits 390 px well |
| `leaderboard-plot-390-light.webp` | Live | 7.4 px plot text, segmented control on two rows |
| `home-390-dark.webp` | Live | Hardware register with green key and glass panel |

The Discord render goldens were read from the repository. `bar.png` gives two
bars a tall frame and turns the labels A and B on their side. `busy.png` has 14
nodes and an emoji in a node. `pie.png` uses white percentages on orange.
`capabilities.table.png` marks state with three emoji.

## Good practice to keep

- `/factory` chart titles are claims with numbers, such as "Half of the issues
  merge within 11.4 hours."
- `/factory` bars start at zero and carry their values.
- The site engineering diagrams restack for a phone and keep text at 12 px.
- The site is the only surface with a tested token file.
- The two viewers use hairlines and small radii without shadows.
- Hindsight is the only surface that uses the Jasper colours.
- The comparison example puts a word on the recommended option.
- Bosun house files are versioned and frozen, so old pages do not change.

## Unification constraints found in the code

| Constraint | Source |
| --- | --- |
| A house file never changes after release. A new look needs `house-3`. | `libs/house/house-2.css` header, `libs/sri_test.py` |
| An artifact loads only `/_lib/` or inline content. | `platform/edge/chart/values.yaml:133` |
| The site and both viewers allow no inline style or script. | `web/public/_headers`, viewer CSP constants |
| Discord images have one opaque white ground. | `docs/visuals.md:161` |
| The blog SVG validator refuses `style`. | `posts/gen_posts_manifest.py:193-225` |
| New hues, fonts and radii need Joe's decision. | `docs/visuals.md:147` |
| Three apps pin two Astryx versions: 0.7.11 and a 0.7.17 canary. | `projects/*/web/package.json` |

## Earlier audits used

- `docs/audits/2026-12-12-w8-docs-writing-and-visuals-audit.md`, finding 1,
  reported the same focal and context-line conflict (3.07 against 3.50).
- `docs/audits/2026-12-12-w4-factory-landing-web-audit.md` reports that the
  landing tests run without CSS.
- `docs/audits/2026-12-12-w4-discord-artifacts-rendering.md` records that lint
  warnings arrive after storage.
- `docs/audits/2026-12-12-jomcgi-site-frontend-audit.md` covers the leaderboard
  sort order and the silent hydration failure.
