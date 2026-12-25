# Visual Storytelling Guide

## Scope

This guide sets what a chart, diagram or data graphic must achieve on screen so it spends the reader's attention wisely. It also sets how a page behaves and which house values it uses. It does not choose libraries or components.

One house language, Survey, applies to every page and artifact; see Colour. The surfaces move to it in phases, and Carry forward says which token file a surface uses today. Follow this guide for storytelling, data integrity, diagram restraint, page behaviour, colour and perceptual gates, and follow the owning surface guide for delivery mechanics:

| Surface | Owning guide | Surface mechanics |
| --- | --- | --- |
| Repo docs and PRs | `docs/writing.md`, `docs/agents/pull-requests.md` | GitHub Mermaid syntax and `(new)` labels on PR diffs. |
| `jomcgi.dev` web UI | `projects/jomcgi-site/web/DESIGN.md` | Astryx components, `projects/jomcgi-site/web/src/palette.css` tokens, CI contrast checks. |
| Bosun HTML artifacts | `projects/factory/discord/artifacts/brief.md` | `projects/factory/discord/libs/house/house-2.css` tokens, Lucide icons, artifact linter. |
| Bosun inline Discord images | `projects/factory/discord/render/README.md` | Opaque `#FFFFFF` renderer theme, `<= 380 px` logical width, and a tighter limit of `<= 10` nodes. |
| Roam widgets | `projects/roam/skills/multiplayer-widget.md` | From P4, each signed-in interactive artifact runs here, with a static copy. A script in the frame can fetch nothing, so a widget carries its token block inline. |
| Blog figures | `docs/posts/README.md` | Haynes workshop-manual SVGs, fixed memory-tier tones and `Key \| Part` tables. |

## Story

Every visual answers one question. For data, the answer is a claim built on a comparison; Tufte's test for any number is "compared to what?"

1. Write the claim or question as one sentence before choosing a form. No sentence, no visual.
2. For data, name the comparison that carries it: against time, against a peer, against a target, or part against whole.
3. Put compared things next to each other, on one scale. The reader should not carry a value in memory between panels.
4. Title the visual with the claim in one tight line (about 8–14 words), keeping the key numbers that carry the finding. Write `"v4.18.0 doubled us-east latency to 252 ms, breaching SLO for 5h"`, instead of `"Queue latency"` or a paragraph.
5. Annotate cause on the graphic itself in 1–4 words. A short label at the point of change beats a paragraph underneath.
6. Use a sentence or small table when it says the point as clearly. Tables usually beat graphics for 20 numbers or fewer, except when a trend crossover, rate-vs-count paradox or uncertainty interval reads faster visually.

## Integrity

For data graphics, the size of an effect on screen must equal its size in the data. Tufte's lie factor is the ratio of the two; keep it between 0.95 and 1.05.

- **Proportion.** Draw length, position or area in proportion to the number. Start bars at zero, because their length is the value.
- **Dimensions.** Give a one-dimensional number a one-dimensional mark. Avoid area, volume or 3D for a single quantity.
- **Context.** Show enough history or peers for the reader to judge the change. Never crop to the two points that flatter the claim.
- **Data variation only.** Keep scale, style and encoding fixed across a graphic and across its small multiples. Keep axis tick intervals uniform and fine enough to read the claim's numbers. If a scale must change, state it on the graphic.
- **Standard units.** Adjust money over time for inflation; turn counts across unequal groups into rates.
- **Gaps and doubt.** Show missing data as a gap and uncertainty as a range. Smooth away neither.
- **Provenance.** State source, metric, units and as-of date in one compact footer line. Never repeat them in a subtitle or eyebrow.

## Diagrams

Apply the same restraint to flows, architecture, state transitions and ownership diagrams.

- **Relevant path only.** Show only the path that answers the question, usually 12 nodes or fewer. Cut unrelated services, layers and boilerplate boxes.
- **Nouns in boxes, verbs on edges.** Use exact service, repository or symbol names in nodes. Label every edge with an action, protocol or condition; never leave an arrow unlabelled.
- **One reading direction.** Flow left-to-right or top-to-bottom. Avoid crossing edges and tangled loops.
- **Highlight the change.** Draw existing, unchanged components in neutral Ink. Use the Focal colour for the new, changed or failing path, node or boundary.
- **Real boundaries only.** Group nodes in a container only for an actual trust, network, deployment or ownership boundary. Erase decorative wrapper boxes.
- **Match current state.** Reflect the live code or system. Mark proposed or future state explicitly with dashed lines or a short label.
- **Mermaid vs HTML/SVG.** Use Mermaid for quick, editable inline PR or doc diagrams; host themes limit colour control, so rely on `<= 12` nodes, verbs on edges, and stroke weight. Use self-contained HTML/SVG when contrast hierarchy on both grounds and colourway control matter.

## Ink

Every mark and word must carry meaning or help read it; erase anything else. Tufte calls the surviving share the data-ink ratio.

- **Erase chrome, keep data.** Remove borders, card frames, shadows, gradients, glow halos, pill badges, hatching, patterns under data and duplicate chrome (legends beside direct labels, badges repeating callouts, eyebrows repeating footers, subtitles repeating titles). Keep direct value labels on key points (such as a marked peak) so no mark is a mystery dot.
- **Keep labels short and bound.** Keep direct labels and callouts to 1–4 words on one line. Place series labels at the line endpoint or touching the mark, never floating inside an unrelated box. In small multiples, aligned panel headers with an inline colour or weight swatch satisfy direct labelling. Follow `docs/writing.md` brevity inside visuals.
- **Order marks by importance.** Distance from the ground must follow: `focal data > targets and context series > axes > gridlines`, in light and in dark. Gate 4 has the measure. A focal mark is also at least 1.5 times the stroke weight of a context line.
- **Label directly.** Put names on or beside their marks. Use a legend only as a last resort, because it makes the eye travel. Blog exploded-view figures keep their `Key | Part` callout table per `docs/posts/README.md`.
- **Repeat instead of overloading.** When series or categories multiply, use small multiples: one small design repeated on a shared scale.
- **Type floor and screen fit.** Text is `14 px` or more. Chart tick labels can be `12 px`, and nothing is smaller. The size counts on screen, after an SVG scales. Prefer dense graphics to sparse ones and wide to tall (about 50% wider than tall on desktop) with no dead space. Keep containers fluid (`width: 100%` with a `max-width`), use responsive SVGs (`viewBox` with `width: 100%; height: auto`), let titles wrap (never `white-space: nowrap`), and keep text legible down to phone width (`360–390 px`).
- **Edit.** Draft, remove one more decorative mark or redundant phrase, and check that the claim still reads cleanly.

## Page behaviour

A page shares information, or it is a console that a person opens many times a day. The kind of page sets its motion and its chart density.

| Page | Motion | A chart on a phone |
| --- | --- | --- |
| Shares information: report, explainer, decision, story | **Plotted.** The data draws once, in 700 ms. | **Roomy.** 230 px high. It prints every value that fits. |
| Console | **Quiet.** A control moves in 200 ms or less. The data does not draw. | **Dense.** 150 px high. It prints the first, last, highest, lowest and focal values. A touch gives the others. |

- **Motion.** The interface is quick and quiet, and the data draws. Each move belongs to a piece of the house kit, and a page author writes no animation. A control answers in the same frame, and a move never blocks input. The text of the first phone screen reads within 350 ms, and each number is final within 1 s. Nothing loops, except a sync mark and an undo countdown. The author sets one level, with `data-motion` on the root of the page, and each level ends in the same page.
  - **Still.** Nothing moves. A page with no level is Still, and so is paper. Reduced motion gives Still at each level.
  - **Quiet**, for a console. A control and a row answer with a short move.
  - **Plotted**, for a page that shares information. It adds the draws of the data.
- **Sheet.** A work row opens its own sheet. The sheet grows from the row in 240 ms and closes back into it in 200 ms. It has an address, so a link opens it and Back closes it. Without script, in print and in an inline host, the row unfolds in place.
- **Unit plot.** A plot with one mark for each of many items is a compact grid, interactive and bounded.
  - **Bound.** The grid is at most 260 px high on a phone, and 130 px in a wide window or on a console. A square is 6 px or more. A list that does not fit scrolls sideways, and the plot does not grow with its data.
  - **Hold.** A touch shows the item, with the whole answer in view. A press holds a square, and a second press lets it go. A pointer that only moves does not change a held answer.
  - **Thread.** For the held item, a line of 1 px in ink runs to each linked item, and the other squares fade.
  - **States.** A state is a hue and a form (full or hollow), so four states stay under the cap of three hues.
- **Data states.** Each part of a page has its own data state, and the other parts keep working. A part keeps its place in each state. Late or offline data stays on the page and works. One line gives a lost connection. A page with no live source says its age.

| State | The part shows |
| --- | --- |
| Loading | Its frame. The word "Loading" comes after 400 ms. |
| Empty | One sentence that says what is not there. |
| Late | Its data, with a triangle and the age. |
| Failed | The cause and, when the page can load again, one button, "Try again". |

## Colour

Every page and artifact uses one house language, Survey. The neutral layer is fixed. The interface is ink. Colour appears only in data, from a listed colourway. Joe set these rules on 2026-12-05 ([record](https://github.com/jomcgi-org/homelab/pull/9632)), and chose Survey and the rules that came with it by 2026-12-25 ([record](https://factory-plan.jomcgi.dev/factory/issue/HOME-2598#comment-37503)).

### House layer

These values are the target of every surface. The source is `projects/shared/design-system/`, and each token sets its light and dark value together. A ratio is the contrast against the ground.

| Role | Token | Light | Dark |
| --- | --- | --- | --- |
| Ground | `ground` | `#fcfcfa` | `#0d1420` |
| Raised surface | `surface` | `#ffffff` | `#131c2b` |
| Band (header strip, code, zebra row) | `band` | `#eef3f8` | `#18243a` |
| Primary ink | `ink` | `#14181f` (17.3:1) | `#e8eef6` (15.8:1) |
| Muted ink (ticks, footer) | `ink2` | `#4d5663` (7.2:1) | `#a4b3c6` (8.6:1) |
| Control edge, never a data mark | `line` | `#73808f` (3.9:1) | `#7f8fa6` (5.6:1) |
| Context series, target line, hollow mark | `context` | `#838f9d` (3.2:1) | `#7f8fa6` (5.6:1) |
| Axis / edge | `edge` | `#a9b8c9` (2.0:1) | `#44546b` (2.4:1) |
| Hairline / gridline | `hairline` | `#dbe4ee` (1.3:1) | `#223046` (1.4:1) |
| Good | `good` | `#1e6a40` | `#86d6a6` |
| Bad | `bad` | `#ab2330` | `#ff9aa2` |
| Warning | `warn` | `#8a4a12` | `#f0b98a` |

- **Type.** Source Sans 3 for text and labels. Source Serif 4 for titles and, in italic, for commentary: ledes, notes and chart annotations. JetBrains Mono for code. Spaced capitals stand only on a section kicker.
- **Shape.** Hairlines separate content. Every corner is 2 px. Shadows are off. The one frame is the neatline, a thin line inside a thicker one, around the hero and each figure.
- **Status.** Good, bad and warning mean state and never carry a data series. A status mark always has a shape and a word, because the focal hue sits near Bad. A work state is Queued, Running, In review, Merging, Merged, Shipped, Blocked, Failed or Stopped. Only Blocked (warning) and Failed (bad) take a colour. The mark of Stopped has the second ink.

### Ink interface

The interface has no hue. Buttons, links, picks, the current step and key words are ink. Weight, position and an underline give emphasis. A colourway hue never colours a control or body text. The tokens `action`, `select` and `focus` are primary ink. Every control shows a visible 2 px focus ring in `focus`.

### Colour roles

| Role | Job | Rule |
| --- | --- | --- |
| Ink | Text, axes, gridlines, context series, targets, unchanged nodes | The house ladder above. |
| Focal | The one series, point or diagram path the claim is about | The hot hue of the colourway. Everything else stays ink. |
| Comparison | The series the focal is measured against | The colourway's comparison hue. |
| Third | One more named series | The colourway's third hue, always with a direct label. |
| Tint (optional) | A wash that means something: a target zone, an uncertainty range, a boundary in a flow | A data hue at 8% (`tintFocal`, `tintComparison`, `tintThird`). Never a gradient, and never an encoded value. |

Focal plus ink is the normal case. Add Comparison and Third only when the claim compares named series.

Survey has three marks of its own:

- **Marker.** A stroke of the focal hue stands under the key numbers of a claim, in the lower half of the line: 24% of the focal hue over the surface by day, and 30% by night.
- **Overprint.** Two series that share a column print at full strength. The shared part takes `overprint`, the hue between the two and darker than both. It is never the colour of a series.
- **Project colourway.** Each project can take a listed colourway as the colour of its map sheet.

### Colourways

A colourway is one hot focal hue and two cool companions. Survey is the default: route red, map blue and woodland green. The other four come from a Sanzo Wada combination and are tuned for an emissive screen. Wada supplies the hue relationship; lightness and chroma are set for the house grounds, so the values differ from the printed ones.

| Colourway | Wada No. | Focal (light / dark) | Comparison (light / dark) | Third (light / dark) |
| --- | --- | --- | --- | --- |
| Survey (default) | none | `#d92e44` / `#ff7384` | Map blue `#2a6fd1` / `#6aa5f7` | Woodland green `#23804e` / `#4ab47f` |
| Jasper | 155 | `#f85d2e` / `#f99073` | Indigo `#3767cb` / `#5a89e6` | Sea green `#2f938a` / `#39b7ac` |
| Peach | 274 | `#f85c31` / `#f99175` | Blue `#2c82e1` / `#62a4f4` | Mauve `#9148ac` / `#af6cc9` |
| Russet | 345 | `#f75c43` / `#f98f7c` | Blue violet `#7355c3` / `#9078de` | Venice green `#2d938d` / `#3ab7af` |
| Eosine | 314 | `#f7577d` / `#f98b9e` | Blue `#3269cd` / `#568ae6` | Madder violet `#b759b3` / `#d47dcf` |

- **One colourway per project.** A project that takes one of the other four names it in its token file or design doc. A project that names none uses Survey, and so does a page that spans projects.
- **Fills, not text.** Every hue has at least `3:1` contrast on the ground and the raised surface. The focal hues of the four Wada colourways are below `3:1` on the light band, so data stays off the band. They are below `4.5:1` on the light ground, so labels are ink beside a colour swatch in every colourway.
- **Measured separation.** Focal and Comparison are at least `0.14` apart in OKLab in every colourway, on both grounds, under normal vision and Machado (2009) protanopia, deuteranopia and tritanopia. Under the weakest vision type the Third hue is `0.04` to `0.10` from its nearest neighbour, which is why it needs a direct label.

**To add a colourway.** Joe decides each addition. Take a Wada combination and keep its hues. Use one hot hue (OKLCH `345°` to `62°`) and two cool hues (`150°` to `335°`), at least `40°` apart. Do not use a yellow-family hue (`62°` to `150°`) as a fill: at `3:1` on the light ground it turns olive. Set the focal hue to the lightest value that keeps `3:1` on the light ground at about 90% of the sRGB chroma limit, and step each companion `0.07` darker in OKLCH lightness. On the dark ground start the focal at lightness `0.76`. Then run the gates.

### Light and dark

- **Theme-switching visuals (HTML/SVG, default).** Use the light and dark value of each role together. One entity keeps one role in both themes.
- **Static visuals (PNG, or SVG without theme switching).** Declare an opaque ground and use the values for that ground. Never export a transparent graphic tuned for one ground.
- **Mermaid on GitHub.** The host theme controls colour. Rely on node count, edge verbs and stroke weight.

### Gates

A colour that carries data must pass all of these. Structural and context marks stay nearer to the ground than the focal hue, and rely on stroke weight, dash style and direct labels.

1. **Contrast.** At least `3:1` against the ground and the raised surface for a fill, line or point. Text is ink.
2. **Separation.** Focal and Comparison stay at least `0.10` apart in OKLab under normal vision and under Machado (2009) simulated protanopia, deuteranopia and tritanopia at full severity. The Third hue may be closer when its series has a direct label.
3. **Focal clarity.** The Focal hue stays at least `0.10` apart in OKLab from primary ink and keeps OKLCH chroma at least `0.08`, so it reads as colour.
4. **Hierarchy.** The measure is OKLab distance from the ground and from the raised surface, because WCAG contrast ignores chroma. The focal hue is farther than `context`, `edge` and `hairline`. A focal mark is at least 1.5 times the stroke weight of a context line.
5. **Redundancy.** Colour is never the only carrier. A direct label, position, stroke weight, dash style or shape says the same thing.
6. **Constancy.** One entity keeps one hue across both themes and across every graphic in the story.
7. **Cap.** Three hues. Beyond that, use small multiples, or ink with one focal hue.
8. **Source.** Load the house layer and one listed colourway from the token source. A surface under Drift loads its own token file. Never type a colour from memory.

**Order comes from lightness, not hue.** Hues have no natural order while shades of grey do. For sequential quantities, derive an OKLCH lightness ramp from the Focal hue in one direction: light to dark on the light ground, and dark to light on the dark ground, so larger values keep higher contrast. For values around a midpoint, use the Focal and Comparison hues with a neutral ink centre, mapped symmetrically so equal magnitudes share lightness.

### Carry forward

The surfaces move to this guide in phases: P1 the token source and this guide, P2 the Bosun artifacts, P3 the sites, P4 Roam, P5 the removal of the old files. The PR that completes the move of a surface removes its row under Drift.

- **A surface under Drift.** Until its phase lands, it keeps the token file and the pieces that it loads today. Its owning guide wins on what those files fix: values, fonts, shapes and pieces. For all else, this guide applies now. Do not copy values from this guide by hand.
- **A new surface, and one that has moved.** It loads the generated tokens of `projects/shared/design-system/` and follows this guide.
- **Changed work.** A change to the colours, type or shape of a surface under Drift moves that surface toward this guide. It does not add a further variant.
- **New values.** A new palette, hue, font or corner radius needs Joe's decision before it merges.

**Drift.** These surfaces differ from this guide today.

| Surface | Difference | Phase |
| --- | --- | --- |
| Bosun artifacts (`libs/house/house-2.css`, `artifacts/brief.md` and `artifacts/mcp.go` in `projects/factory/discord/`) | Blue interface accent; eight series colours; pills, shadows and an eyebrow; Schibsted Grotesk; two answers on what a page can load. | P2 |
| Bosun inline Discord images (`projects/factory/discord/render/`) | A sequence, a gantt chart and a flowchart from left to right are wider than a phone. | P2 |
| Alert graphs (`projects/factory/alert-relay/graph.go`) | Bitmap font; no rule gives a title or a unit yet. | P2 |
| `jomcgi.dev` (`projects/jomcgi-site/web/src/palette.css`, `DESIGN.md`) | Inter; 6 and 10 px corners; blue focus; data palettes outside the colourways; a 12 px floor beside a 14 px one. | P3 |
| `jomcgi.dev/factory` (`projects/jomcgi-site/web/src/factory/`) | Blue in-review state; one mark for an unread and a stopped issue. | P3 |
| Engineering diagrams (`projects/jomcgi-site/web/src/diagrams/`) | Boxes outlined in ink; capitals. | P3 |
| Blog posts (`projects/jomcgi-site/web/hub/`, `docs/posts/README.md`) | 11 px figure labels; capitals; memory tiers in ink and status colours. | P3 |
| Factory landing page (`projects/factory-landing/web/src/page.css`) | Names the Survey fonts but loads no font file. | P3, then into Roam in P4 |
| Bosun notes viewer (`projects/factory/discord/notesview/static/notes.css`) | Hand-copied neutrals and a separate blue. | P3 |
| Hindsight viewer (`projects/factory/discord/hindsightview/static/app.css`) | Hand-copied neutrals and Jasper; no focus outline on its fields. | P3 |
| Runbook pages (`projects/home-cluster/platform/grafana/resources/runbooks/server.py`) | Hand-copied technical-drawing palette; capitals. | P3 |
| Grimoire friends app (`projects/grimoire/web/friends/`) | Names the Survey fonts but loads no font file; blue tags and banners for information; 13 px small text. | P3 |
| Grimoire corpus and join page (`projects/grimoire/`) | Two hand copies of the technical-drawing palette. | P3 |
| Broker login and revert review pages (`projects/factory/broker/grant/`, `projects/factory/connector/cmd/connector/`) | No styles. | P3 |
| Old Bosun pages (`projects/factory/discord/libs/house/house-1.css`) | The first house file. The pages are rewritten onto `house-3`, then the file goes. | P5 |
| Design notes (`.impeccable.md`) | An archive that sends new work to a retired page system, and says that nothing enforces colour tokens. | P5 |
| The surfaces under Exceptions | The look of their host, or a register of their own. | None |

**Exceptions.** These differences are deliberate and stay.

- Discord inline images keep an opaque `#FFFFFF` ground, because Discord shows one image on its light and dark themes.
- Blog figures keep the Haynes workshop-manual register (`docs/posts/README.md`). The text floor and the status rule still apply to them from P3.
- The `jomcgi.dev` home page draws a hardware unit with its own `--home-*` tokens.
- A map follows its map style.
- Host-themed surfaces keep the look of their host: GitHub Mermaid, Discord replies and embeds, Grafana, Home Assistant and the itsaplan patch. Claim titles, node limits, edge verbs and state words still apply.
- A chat frame keeps the ground and neutrals of its host. The house data hues are checked at `3:1` on that ground.
- Roam's own page controls keep Roam's look.
- The lifecycle dial (`jomcgi.dev/factory/models`) keeps four hues of its own, one over the cap ([HOME-1811](https://factory-plan.jomcgi.dev/factory/issue/HOME-1811)). Each has `3:1` on its grounds and a word beside it.

## A figure in a chat reply

A T3 Code thread can show an HTML frame in a reply. The host owns the ground, the text colour, the states and the font. The data colours, the chart forms and the frame of the chart are ours. Do not draw the chart by hand. Write a fragment, and let the tool add the kit and the host bridge, `projects/shared/design-system/tokens/survey/t3-bridge.css`:

```bash
node projects/shared/design-system/kit/inline.mjs fragment.html figure.html
```

```html
<figure class="figure">
  <figcaption class="claim">Review rounds per PR fell to 1.4 in week 51</figcaption>
  <table class="table" data-chart="line">...</table>
  <p class="source">Source, metric, units and dates</p>
</figure>
```

Give `figure.html` to `html_preview`, then to `html_render`. The example is `projects/shared/design-system/kit/inline/figure.html`, and `projects/shared/design-system/kit/src/pieces/chart.css` lists the chart forms.

## Check

A visual ships only when every answer is yes.

1. **Claim.** Does a single tight title state the finding (with its key numbers) or the diagram's question?
2. **Comparison or path.** For charts, are compared things side by side on one uniform scale? For diagrams, is only the relevant path shown (`<= 12` nodes) with verbs on every edge?
3. **Truth.** Do marks match the data (zero baseline for bars, constant scales, gaps shown) or live code/architecture?
4. **Context.** Are source, metric, units and as-of date stated once in a compact footer (for charts), with no repeated subtitle or eyebrow?
5. **Ink.** Are decorations, gradients, legends, unnecessary tints and duplicate chrome gone, while key points still carry their exact values?
6. **Labels & fit.** Is every series, node or cause named in 1–4 words directly at its mark (or small-multiple header), with text `>= 14 px` (`>= 12 px` for chart ticks), no dead space, and no clipping down to `360–390 px`?
7. **Hierarchy.** Is the focal data or changed path farther from the ground in OKLab than targets, context, axes and gridlines, in light and in dark, with at least 1.5 times the stroke weight of a context line?
8. **Gates.** Do colours come from the token file that Carry forward names, and pass contrast, separation and focal clarity on every ground used? On a new or moved surface, is the interface ink and is there one listed colourway?
9. **Grey.** Does the claim still read in greyscale?
10. **Visual check.** For rendered HTML/SVG or web UI changes, did you inspect screenshots with real data at phone (`390 px`) and desktop widths in both light and dark mode?
