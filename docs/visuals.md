# Visual Storytelling Guide

## Scope

This guide sets what a chart, diagram or data graphic must achieve on screen so it spends the reader's attention wisely. It does not choose libraries or components.

One house language applies to every page and artifact; see Colour. Each surface keeps its token file, components and renderer rules, which implement that language. Follow this guide for storytelling, data integrity, diagram restraint, colour and perceptual gates, and follow the owning surface guide for delivery mechanics:

| Surface | Owning guide | Surface mechanics |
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
- **Highlight the change.** Draw existing, unchanged components in neutral Ink. Use the Focal colour for the new, changed or failing path, node or boundary.
- **Real boundaries only.** Group nodes in a container only for an actual trust, network, deployment or ownership boundary. Erase decorative wrapper boxes.
- **Match current state.** Reflect the live code or system. Mark proposed or future state explicitly with dashed lines or a short label.
- **Mermaid vs HTML/SVG.** Use Mermaid for quick, editable inline PR or doc diagrams; host themes limit colour control, so rely on `<= 12` nodes, verbs on edges, and stroke weight. Use self-contained HTML/SVG when contrast hierarchy on both grounds and colourway control matter.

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

Every page and artifact uses one house language. The neutral layer is fixed. The interface is ink. Colour appears only in data, from a listed colourway. Joe set these rules on 2026-12-05 ([record](https://github.com/jomcgi-org/homelab/pull/9632)).

### House layer

These values are the same on every surface. Each token sets its light and dark value together.

| Role | Light | Dark |
| --- | --- | --- |
| Ground | `#fbfbfa` | `#101012` |
| Raised surface | `#ffffff` | `#17171a` |
| Primary ink | `#16161a` (17.4:1) | `#ededf0` (16.3:1) |
| Muted ink (ticks, footer) | `#63636b` (5.7:1) | `#a3a3ab` (7.6:1) |
| Target / context line | `#86868c` (3.5:1) | `#7c7c84` (4.6:1) |
| Axis / edge | `#c2c1bf` (1.7:1) | `#525359` (2.5:1) |
| Hairline / gridline | `#e4e4e0` (1.2:1) | `#2a2a2f` (1.3:1) |
| Good | `#24613e` | `#8dd5a6` |
| Bad | `#ad2424` | `#ff9999` |
| Warning | `#904218` | `#efb68f` |

- **Type.** Inter for text, the system monospace stack for code.
- **Shape.** Hairlines separate content. Corners are 6 px on controls and 10 px on containers. Shadows are off.
- **Status.** Good, bad and warning mean state and never carry a data series. A status mark always has an icon or a word, because a hot focal colour sits near Bad on the dark ground.

### Ink interface

Buttons, links, picks, the current step and key words are ink. Weight, position and an underline give emphasis. A colourway hue never colours a control or body text.

### Colour roles

| Role | Job | Rule |
| --- | --- | --- |
| Ink | Text, axes, gridlines, context series, targets, unchanged nodes | The house ladder above. |
| Focal | The one series, point or diagram path the claim is about | The hot hue of the colourway. Everything else stays ink. |
| Comparison | The series the focal is measured against | The colourway's comparison hue. |
| Third | One more named series | The colourway's third hue, always with a direct label. |
| Tint (optional) | A value band (target zone or uncertainty range) | Faint wash (6–10%) of ink or the focal hue. Never a gradient, and never an encoded value. |

Focal plus ink is the normal case. Add Comparison and Third only when the claim compares named series.

### Colourways

A colourway is one hot focal hue and two cool companions, taken from a Sanzo Wada combination and tuned for an emissive screen. Wada supplies the hue relationship; lightness and chroma are set for the house grounds, so the values differ from the printed ones.

| Colourway | Wada No. | Focal (light / dark) | Comparison (light / dark) | Third (light / dark) |
| --- | --- | --- | --- | --- |
| Jasper (default) | 155 | `#f85d2e` / `#f99073` | Indigo `#3767cb` / `#5a89e6` | Sea green `#2f938a` / `#39b7ac` |
| Peach | 274 | `#f85c31` / `#f99175` | Blue `#2c82e1` / `#62a4f4` | Mauve `#9148ac` / `#af6cc9` |
| Russet | 345 | `#f75c43` / `#f98f7c` | Blue violet `#7355c3` / `#9078de` | Venice green `#2d938d` / `#3ab7af` |
| Eosine | 314 | `#f7577d` / `#f98b9e` | Blue `#3269cd` / `#568ae6` | Madder violet `#b759b3` / `#d47dcf` |

- **One colourway per project.** A project names its colourway in its token file or design doc. A page that spans projects uses Jasper.
- **Fills, not text.** Every hue has at least `3:1` contrast on its ground. The focal hues are below `4.5:1` on the light ground, so labels are ink beside a colour swatch.
- **Measured separation.** Focal and Comparison are at least `0.14` apart in OKLab in every colourway, on both grounds, under normal vision and Machado (2009) protanopia, deuteranopia and tritanopia. The Third hue is `0.04` to `0.10` from its nearest neighbour, which is why it needs a direct label.

**To add a colourway.** Joe decides each addition. Take a Wada combination and keep its hues. Use one hot hue (OKLCH `345°` to `62°`) and two cool hues (`150°` to `335°`), at least `40°` apart. Do not use a yellow-family hue (`62°` to `150°`) as a fill: at `3:1` on the light ground it turns olive. Set the focal hue to the lightest value that keeps `3:1` on the light ground at about 90% of the sRGB chroma limit, and step each companion `0.07` darker in OKLCH lightness. On the dark ground start the focal at lightness `0.76`. Then run the gates.

### Light and dark

- **Theme-switching visuals (HTML/SVG, default).** Use the light and dark value of each role together. One entity keeps one role in both themes.
- **Static visuals (PNG, or SVG without theme switching).** Declare an opaque ground and use the values for that ground. Never export a transparent graphic tuned for one ground.
- **Mermaid on GitHub.** The host theme controls colour. Rely on node count, edge verbs and stroke weight.

### Gates

A colour that carries data must pass all of these. Structural and context Ink stay below focal contrast and rely on stroke weight, dash style and direct labels.

1. **Contrast.** At least `3:1` against the ground for a fill, line or point. Text is ink.
2. **Separation.** Focal and Comparison stay at least `0.10` apart in OKLab under normal vision and under Machado (2009) simulated protanopia, deuteranopia and tritanopia at full severity. The Third hue may be closer when its series has a direct label.
3. **Focal clarity.** The Focal hue stays at least `0.10` apart in OKLab from primary ink and keeps OKLCH chroma at least `0.08`, so it reads as colour.
4. **Hierarchy.** Focal data has higher contrast against the ground than any target line, context series or gridline.
5. **Redundancy.** Colour is never the only carrier. A direct label, position, stroke weight, dash style or shape says the same thing.
6. **Constancy.** One entity keeps one hue across both themes and across every graphic in the story.
7. **Cap.** Three hues. Beyond that, use small multiples, or ink with one focal hue.
8. **Source.** Use the house layer and one listed colourway, never colours picked from memory.

**Order comes from lightness, not hue.** Hues have no natural order while shades of grey do. For sequential quantities, derive an OKLCH lightness ramp from the Focal hue in one direction: light to dark on the light ground, and dark to light on the dark ground, so larger values keep higher contrast. For values around a midpoint, use the Focal and Comparison hues with a neutral ink centre, mapped symmetrically so equal magnitudes share lightness.

### Carry forward

- **New work.** A new page, artifact or renderer uses the house layer, the ink interface and one listed colourway.
- **Changed work.** A change to the colours, type or shape of a surface listed under Drift moves that surface toward this guide. It does not add a further variant.
- **New values.** A new palette, hue, font or corner radius needs Joe's decision before it merges.

**Drift.** These surfaces differ from this guide today. No migration is scheduled; each converges when it is next changed.

| Surface | Difference |
| --- | --- |
| Bosun artifacts (`projects/factory/discord/libs/house/house-2.css`, `projects/factory/discord/artifacts/brief.md`) | Blue interface accent; eight series colours (`--s1` to `--s8`). |
| `jomcgi.dev` (`projects/jomcgi-site/web/src/palette.css`) | Blue focus and in-review state; data palettes (`--lb-provider-*`, `--color-stars-*`) outside the colourways. |
| Bosun notes viewer (`projects/factory/discord/notesview/static/notes.css`) | Hand-copied neutrals and a separate blue. |
| Bosun inline Discord images (`projects/factory/discord/render/theme/`) | Slate ink and a separate series palette. |
| Factory landing page (`projects/factory-landing/web/src/palette.css`) | Serif headings, square corners, navy and amber accent. |

**Exceptions.** These differences are deliberate and stay.

- Discord inline images keep an opaque `#FFFFFF` ground, because Discord shows one image on its light and dark themes.
- Blog figures keep the Haynes workshop-manual register (`docs/posts/README.md`).
- The `jomcgi.dev` home page draws a hardware unit with its own `--home-*` tokens.
- A map follows its map style.

## Check

A visual ships only when every answer is yes.

1. **Claim.** Does a single tight title state the finding (with its key numbers) or the diagram's question?
2. **Comparison or path.** For charts, are compared things side by side on one uniform scale? For diagrams, is only the relevant path shown (`<= 12` nodes) with verbs on every edge?
3. **Truth.** Do marks match the data (zero baseline for bars, constant scales, gaps shown) or live code/architecture?
4. **Context.** Are source, metric, units and as-of date stated once in a compact footer (for charts), with no repeated subtitle or eyebrow?
5. **Ink.** Are decorations, gradients, legends, unnecessary tints and duplicate chrome gone, while key points still carry their exact values?
6. **Labels & fit.** Is every series, node or cause named in 1–4 words directly at its mark (or small-multiple header), with text `>= 12 px` (`>= 14 px` in chat rasters), no dead space, and no clipping down to `360–390 px`?
7. **Hierarchy.** Does the focal data or changed path have higher contrast than targets, context and gridlines in both light and dark mode?
8. **Gates.** Do colours come from the house layer and one listed colourway, with ink for the interface, and pass contrast, separation and focal clarity on every ground used?
9. **Grey.** Does the claim still read in greyscale?
10. **Visual check.** For rendered HTML/SVG or web UI changes, did you inspect screenshots with real data at phone (`390 px`) and desktop widths in both light and dark mode?
