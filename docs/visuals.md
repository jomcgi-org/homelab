# Visual Storytelling Guide

## Scope

This guide sets what a chart, diagram or data graphic must achieve on screen so it spends the reader's attention wisely. It does not choose libraries or components.

Each surface owns its tokens, layout components and renderer rules. Follow this guide for storytelling, data integrity, diagram restraint and perceptual gates, and follow the owning surface guide for tokens and delivery mechanics:

| Surface | Owning guide | Surface rules that win |
| --- | --- | --- |
| Repo docs and PRs | `docs/writing.md`, `docs/agents/pull-requests.md` | GitHub Mermaid syntax and `(new)` labels on PR diffs. |
| `jomcgi.dev` web UI | `projects/jomcgi-site/web/DESIGN.md` | Astryx components, `projects/jomcgi-site/web/src/palette.css` tokens, CI contrast checks. |
| Bosun HTML artifacts | `projects/factory/discord/artifacts/brief.md` | `projects/factory/discord/libs/house/house-2.css` tokens, Lucide icons, artifact linter. |
| Bosun inline Discord images | `projects/factory/discord/render/README.md` | Opaque `#FFFFFF` renderer theme, `<= 10` nodes, `<= 600 px` logical width. |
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
- **Highlight the change.** Draw existing, unchanged components in neutral Ink. Use one Accent colour for the new, changed or failing path, node or boundary.
- **Real boundaries only.** Group nodes in a container only for an actual trust, network, deployment or ownership boundary. Erase decorative wrapper boxes.
- **Match current state.** Reflect the live code or system. Mark proposed or future state explicitly with dashed lines or a short label.
- **Mermaid vs HTML/SVG.** Use Mermaid for quick, editable inline PR or doc diagrams; host themes limit colour control, so rely on `<= 12` nodes, verbs on edges, stroke weight and at most one fixed accent. Use self-contained HTML/SVG when full dual-ground contrast hierarchy and screen-tuned palette control matter.

## Ink

Every mark and word must carry meaning or help read it; erase anything else. Tufte calls the surviving share the data-ink ratio.

- **Erase chrome, keep data.** Remove borders, card frames, shadows, gradients, glow halos, pill badges, hatching and duplicate chrome (legends beside direct labels, badges repeating callouts, eyebrows repeating footers, subtitles repeating titles). Keep direct value labels on key points (such as a marked peak) so no mark is a mystery dot.
- **Keep labels short and bound.** Keep direct labels and callouts to 1–4 words on one line. Place series labels at the line endpoint or touching the mark, never floating inside an unrelated box. In small multiples, aligned panel headers with an inline colour or weight swatch satisfy direct labelling. Follow `docs/writing.md` brevity inside visuals.
- **Order contrast by importance.** Contrast against the ground must follow: `focal data > target / threshold > context series > axes and gridlines`. No structural line, target line or context series may exceed the focal data's contrast on either light or dark mode.
- **Label directly.** Put names on or beside their marks. Use a legend only as a last resort, because it makes the eye travel. Blog exploded-view figures keep their `Key | Part` callout table per `docs/posts/README.md`.
- **Repeat instead of overloading.** When series or categories multiply, use small multiples: one small design repeated on a shared scale.
- **Type floor and screen fit.** Keep text at `>= 12 px` everywhere, and `>= 14 px` for reading facts and chat raster images. Prefer dense graphics to sparse ones and wide to tall (about 50% wider than tall on desktop) with no dead space. Keep containers fluid (`width: 100%` with a `max-width`), use responsive SVGs (`viewBox` with `width: 100%; height: auto`), let titles wrap (never `white-space: nowrap`), and keep text legible down to phone width (`360–390 px`).
- **Edit.** Draft, remove one more decorative mark or redundant phrase, and check that the claim still reads cleanly.

## Colour

Grey is the default; add colour only to do a named job. Screen visuals must work in both light and dark mode.

**House tokens first.** When a surface has a token system (`projects/jomcgi-site/web/src/palette.css`, `projects/factory/discord/libs/house/house-2.css`, `projects/factory/discord/render/theme/`), use its tokens and never write bare colour literals; CI tests and the artifact linter enforce that boundary. Use the vetted Wada palettes below for standalone graphics outside a house theme, and as the target palette when migrating or adding project data graphics.

| Role | Job | Rule |
| --- | --- | --- |
| Ink | Text, axes, gridlines, context series, targets, unchanged nodes | Neutral grey to near-black on light, neutral grey to near-white on dark. |
| Accent | The one series, point or diagram path the claim is about | One saturated accent from the house tokens or Wada combination. Everything else stays ink. |
| Categories | Two to four series that must be told apart | Only colours that pass every gate below on each ground used. |
| Tint (optional) | A value band (target zone or uncertainty range) | Faint wash (6–10%) only when highlighting a value range. Omit behind time events when hairlines suffice; never use a gradient or encode a value. |

Accent plus ink is the normal case. Reach for categories only when the claim compares named series.

**Light and dark mode.** Design screen visuals to read cleanly on both grounds without breaking contrast hierarchy.

- **Theme-switching visuals (HTML/SVG, default):** Use the surface's `light-dark()` tokens, or the **Screen-tuned** Light and Dark rows from one Wada combination (`No. 85`, `No. 103`, or `No. 172` for 2–3 categories). Both themes keep the exact same Wada hues while hitting `>= 4.6:1` contrast (clearing `4.5:1` for coloured direct labels).
- **Static visuals (PNG/SVG without theme switching, or Mermaid):** `#ffffff` vs `#161616` has `18.1:1` total contrast, capping any single fixed hex at `4.25:1` on both grounds. Use a **Fixed dual-ground** hex (`No. 85` or a dual-ground accent) with structural Ink strictly below it, or declare an explicit opaque ground (as the Discord renderer does with `#FFFFFF`). Never export a transparent graphic tuned for only one ground.
- **Bind text to coloured marks.** Set titles, axis labels and annotations in high-contrast neutral Ink (`>= 4.5:1`). Keep axis lines and ticks muted below focal data. Direct series labels may use a screen-tuned series hue (`>= 4.5:1`) or neutral Ink paired with an inline colour dash or dot.

**Gates.** A colour that carries focal data must pass all of these. Structural and context Ink stay below focal contrast even when below `3:1`, relying on stroke weight, dash style and direct labels.

1. **Contrast.** At least `3:1` against the ground; `4.5:1` if it colours text.
2. **Separation.** Every categorical pair (or diverging ramp pole pair) stays at least `0.10` apart in OKLab under normal vision and under Machado (2009) simulated protanopia, deuteranopia and tritanopia at full severity.
3. **Accent clarity.** An Accent stays at least `0.10` apart in OKLab from primary text ink (normal and simulated CVD) and keeps OKLCH chroma at least `0.08` so it reads as colour rather than white, grey or black. Never use a pale Tint colour as a dark-mode Accent.
4. **Hierarchy.** Focal data has higher contrast against the ground than any target line, context series or gridline.
5. **Redundancy.** Colour is never the only carrier. A direct label, position, stroke weight, dash style or shape says the same thing.
6. **Constancy.** One entity keeps one hue across both themes and across every graphic in the story.
7. **Cap.** Two categories for a single fixed dual-ground palette; three categories with theme-switched screen-tuned `No. 172`; four on a declared dark ground (`No. 333`). Beyond that, use small multiples, or grey with one accent.
8. **Source.** Use the surface's theme tokens or vetted hex values from Palettes (or OKLCH ramps derived from those pole hues), never colours picked from memory. Any new combination must pass gates 1–3.

**Order comes from lightness, not hue.** Hues have no natural order while shades of grey do. For sequential quantities, derive an OKLCH lightness ramp from one palette hue in one direction: light to dark on a light ground, inverted dark to light on a dark ground so larger values keep higher contrast. For values around a midpoint, use two palette hues and a neutral centre mapped symmetrically around the midpoint (so equal magnitudes share lightness), inverting lightness direction on dark mode. Gates 2 and 3 apply to the pole hues, rather than adjacent near-midpoint ramp steps.

## Palettes

Vetted Sanzo Wada Vol. 1 combinations and Crameri/Tol-style OKLCH ramps for standalone graphics and future palette migrations. Within `jomcgi.dev` and Bosun artifacts, keep using the surface token files until a project migrates its tokens.

### Screen-tuned (default for theme-switching HTML/SVG)

Same Wada OKLCH hues adapted for emissive light (`#ffffff`) and dark (`#161616`) screens. Every colour below hits `>= 4.6:1` on its ground (passing `4.5:1` for coloured direct labels) and passes CVD separation (`>= 0.12`).

| No. | Theme | Colours (exact Wada hues) | Solo accents |
| --- | --- | --- | --- |
| 85 | Light / Dark | Light: `#be5200`, `#007190` · Dark: `#f18246`, `#35b0da` | All (`#be5200`/`#f18246`, `#007190`/`#35b0da`) |
| 103 | Light / Dark | Light: `#b85906`, `#642362` · Dark: `#f69557`, `#b563b0` | All |
| 172 | Light / Dark | Light: `#b85800`, `#007190`, `#5b206e` · Dark: `#f69557`, `#51c7f1`, `#ab64c3` | All (keeps 3 hues constant across themes) |
| 135 | Dark only | `#e4d27f`, `#5a9f58`, `#89b4ed` | `#5a9f58`, `#89b4ed` |
| 333 | Dark only | `#da6b34`, `#f5eb46`, `#87d5a3`, `#3691df` | `#da6b34`, `#87d5a3`, `#3691df` |

### Fixed as-printed (for static visuals without theme switching)

Original Wada Vol. 1 hexes. For static graphics that may appear on either ground without switching, pick from **Dual-ground accents** or `No. 85`.

| No. | Categories ground | Colours | Dual-ground accents |
| --- | --- | --- | --- |
| 85 | Light and dark | Vinaceous Tawny `#c56127`, Antwarp Blue `#007190` | `#c56127`, `#007190` |
| 103 | Light | Cinnamon Rufous `#c27544`, Dusky Madder Violet `#4e1d4c` | `#c27544` |
| 172 | Light | Cinnamon Rufous `#c27544`, Antwarp Blue `#007190`, Red Violet `#59256a` | `#c27544`, `#007190` |
| 135 | Dark | Sulpher Yellow `#f5ecc2`, Cossack Green `#437742`, Salvia Blue `#97acc8` | `#437742` |
| 333 | Dark | Burnt Sienna `#ae5224`, Lemon Yellow `#f8ed43`, Cobalt Green `#96d1aa`, Blue `#006eb8` | `#ae5224`, `#006eb8` |

Pale yellows (`#f5ecc2`, `#e4d27f`, `#f8ed43`, `#f5eb46`) and muted blues (`#97acc8`) belong only in their dark-ground category combinations, never as solo accents.

### Ordered scales (sequential and diverging)

Paired Light/Dark 5-step ramps derived from Wada 85 hues (`47.2°` warm, `225.3°` cool) with uniform OKLCH lightness steps, inverted on dark mode so larger magnitudes always carry higher contrast. Use **Sequential** for low-to-high quantities (heatmaps, density, counts) and **Diverging** for values around a midpoint (gains vs regressions, deltas).

| Scale | Theme | 5 stops (low to high, or negative through neutral to positive) |
| --- | --- | --- |
| Sequential warm | Light (`#ffffff`) | `#f6dbce`, `#e9aa8c`, `#d57a4a`, `#ba5000`, `#863800` |
| Sequential warm | Dark (`#161616`) | `#43291c`, `#793d1c`, `#b4551c`, `#e7793c`, `#ffa97e` |
| Sequential cool | Light (`#ffffff`) | `#d1e5ee`, `#8dc4da`, `#4ba1c1`, `#0081a3`, `#005b75` |
| Sequential cool | Dark (`#161616`) | `#183540`, `#12586f`, `#0780a3`, `#2caad3`, `#6ecff4` |
| Diverging | Light (`#ffffff`) | `#006884`, `#59a3c0`, `#dbdbdb`, `#d28158`, `#974000` |
| Diverging | Dark (`#161616`) | `#51c0e8`, `#23809e`, `#333333`, `#ac5b30`, `#fd9057` |

For diverging bars where near-zero marks need `>= 3:1` against the ground (rather than shaded heatmap cells), anchor near-zero marks at the Neutral Ink target/context stop (`#8f8f8f` light / `#666666` dark) and ramp outward to the extreme poles (`#006884`/`#974000` light, `#51c0e8`/`#fd9057` dark).

### Starter Neutral Ink ladder

Verified on `#ffffff` and `#161616` to keep text `>= 4.5:1` and context/structure strictly below focal accents.

| Role | Light (`#ffffff`) | Dark (`#161616`) |
| --- | --- | --- |
| Primary text | `#1a1a1a` (17.4:1) | `#f0f0f0` (15.9:1) |
| Muted text (ticks, footer) | `#595959` (7.0:1) | `#9e9e9e` (6.8:1) |
| Target / context line | `#8f8f8f` (3.2:1) | `#666666` (3.2:1) |
| Axis / hairline | `#c4c4c4` (1.7:1) | `#404040` (1.8:1) |
| Gridline | `#ebebeb` (1.2:1) | `#282828` (1.2:1) |

## Check

A visual ships only when every answer is yes.

1. **Claim.** Does a single tight title state the finding (with its key numbers) or the diagram's question?
2. **Comparison or path.** For charts, are compared things side by side on one uniform scale? For diagrams, is only the relevant path shown (`<= 12` nodes) with verbs on every edge?
3. **Truth.** Do marks match the data (zero baseline for bars, constant scales, gaps shown) or live code/architecture?
4. **Context.** Are source, metric, units and as-of date stated once in a compact footer (for charts), with no repeated subtitle or eyebrow?
5. **Ink.** Are decorations, gradients, legends, unnecessary tints and duplicate chrome gone, while key points still carry their exact values?
6. **Labels & fit.** Is every series, node or cause named in 1–4 words directly at its mark (or small-multiple header), with text `>= 12 px` (`>= 14 px` in chat rasters), no dead space, and no clipping down to `360–390 px`?
7. **Hierarchy.** Does the focal data or changed path have higher contrast than targets, context and gridlines in both light and dark mode?
8. **Gates.** Do colours come from the surface's house tokens or vetted Palettes and pass contrast, separation and accent clarity on every ground used?
9. **Grey.** Does the claim still read in greyscale?
10. **Visual check.** For rendered HTML/SVG or web UI changes, did you inspect screenshots with real data at phone (`390 px`) and desktop widths in both light and dark mode?
