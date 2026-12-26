# Design system

The house colour tokens, the gates that check them and the files that the
tools generate from them. The house direction is Survey. The kit reads
`roles.css`, Roam has copies of three generated files, and the Discord
renderer embeds three.
[`kit/`](kit/README.md) builds the shared stylesheet and
script for a page from them.

Design and reasons:
[the design system plan](https://github.com/jomcgi-org/homelab/blob/ee6e7a40ea9bf4f70b241645dea813e021fdc823/docs/design/unification-plan/03-unified-architecture-plan.md)
(section 4 for the tokens, section 12 for Joe's decisions).

```mermaid
flowchart LR
  seed[seed.json] -->|solve.mjs repairs failing values| tokens[tokens/tokens.json]
  tokens -->|gates.mjs measures| report[tokens/gate-report.md]
  tokens -->|emit.mjs maps names| out[tokens/survey/ and token-tables.md]
```

React parts have folders of their own. [`react/`](react/README.md) holds the
pieces of the kit that Astryx lacks. `astryx/` is the place of the house theme for
Astryx, and it does not exist yet. The tokens, the tools, the kit and the check
import nothing from these two folders, and `react/` imports nothing from
`astryx/`. `//projects/shared/design-system/react:test` asserts both.

## Quickstart

Run the commands from this folder. The tools need Node and no packages. CI
uses Node 24.

```bash
node tools/selftest.mjs   # the colour maths, one bad value for each gate, the names of the site palette
node tools/solve.mjs      # seed.json to tokens/tokens.json
node tools/gates.mjs      # writes tokens/gate-report.md; exit code 1 on a hard failure
node tools/emit.mjs       # writes tokens/survey/ and tokens/token-tables.md
node tools/drift.mjs      # compares tokens/ with a fresh run
node tools/guide.mjs      # compares the colour tables of docs/visuals.md with tokens/
```

`docs/visuals.md` is written by hand. `guide.mjs` reads its tables "House layer"
and "Colourways": each light and dark value, and each contrast figure, rounded
to one decimal. It does not read the prose. It prints one line for each
difference: the table, the row, the theme, the value of the guide and the value
of the tokens. After a failure, change the guide, or change `seed.json` and run
the tools ("Change a colour").

## Change a colour

1. Edit `seed.json`. Do not edit a file in `tokens/`.
2. Run `solve.mjs`, `gates.mjs` and `emit.mjs`, in that order.
3. Read "Changes from the seed" in `tokens/gate-report.md`. It lists each value
   that the solver moved.
4. Run `guide.mjs`. If it reports a difference, change the tables of
   `docs/visuals.md`.
5. Commit `seed.json`, `tokens/` and the guide together.

A new hue needs Joe's decision (`docs/visuals.md`, "Carry forward"). To change
the floor of a gate, edit `checks.mjs`, then the same gate in `RULE` of
`gates.mjs` and in the table of "Gates" below. `gates.mjs` stops when `RULE`
states other numbers than `checks.mjs` measures.

`solve.mjs` starts from the seed on each run and adds 1 to `revision` when the
content changes. It repairs a value in this order:

1. If a base value fails on its ground, it moves that value: the nearest
   colour that passes, first by lightness, then by chroma, then by hue within
   6 degrees. It never moves `ground`, `surface`, `band`, `inverse` or
   `context`.
2. If `focal` and `comparison` are too close, it moves one of them. It prefers
   the move that keeps the text on that plane, then the shorter move.
3. If text on a plane is under 4.5:1, it takes the ink or the paper of the
   direction. It takes pure black or white only when neither reaches 4.5:1.

It does not move the hues of a colourway, and it repairs nothing for gates 11
to 15. If a gate still fails, it prints each failing measurement, writes
nothing and exits with code 1.

## Roles

A role names a job. Each role has a light and a dark value.
`tokens/token-tables.md` lists the values, and `roles` in `seed.json` has one
line about each role.

| Group | Roles |
| --- | --- |
| Planes | `ground`, `surface`, `band`, `inverse`, `highlight` |
| Ink | `ink`, `ink2`, `onInverse`, `onInverse2`, `onHighlight` |
| Lines | `line`, `edge`, `hairline` |
| State | `good`, `bad`, `warn` |
| Data | `focal`, `comparison`, `third`, and `onFocal`, `onComparison`, `onThird` for the text on them; `context` |
| Interface | `action`, `onAction`, `select`, `focus` |
| Derived | `tintFocal`, `tintComparison`, `tintThird`, `overprint` |

The interface is ink, so `action`, `select` and `focus` have the value of
`ink`. Colour appears only in data.

`context` is the grey for data marks that are not the focus: a context series,
a target or threshold line, a hollow mark, or a fourth chart category. `line`
is the grey for control edges, such as an input border. On the light ground,
`line` stands out more than the `focal` of each listed colourway, so do not
draw a data mark in it. Put `context` marks on `ground` or `surface`: on the
light `band` they are under 3:1.

`solve.mjs` computes the derived roles. A tint is its hue at 8% over the
ground. `overprint` fills the part of a column that two series share. Its hue
is half way between `focal` and `comparison`, and it is darker than both.

## Colourways

A colourway replaces the three data hues for one project. The text on each
hue (`onFocal`, `onComparison`, `onThird`), the three tints and `overprint`
follow the new hues, so a surface takes all of them from the generated file.
All other roles stay the same.
Survey has its own hues and four listed colourways: `jasper`, `peach`,
`russet` and `eosine`. In `tokens/survey/roles.css`, the roles are at `:root`
and need no attribute. `data-colourway` names a colourway, on the root or on a
part of the page. `data-theme` holds the page in light or in dark:

```html
<html data-theme="light" data-colourway="peach">
```

The other generated files carry Survey's own hues.

## Gates

`gates.mjs` measures Survey and its four colourways, in light and dark.
Contrast is WCAG 2.x. Distance is Euclidean in OKLab. Hue and chroma are OKLCH.
"Each vision type" is normal vision, protanopia, deuteranopia and tritanopia
(Machado, Oliveira and Fernandes, 2009, severity 1.0).

| Gate | Measures | Hard floor |
| --- | --- | --- |
| 1 | Text ink on `ground`, `surface` and `band` | `ink` 7:1, `ink2` 5:1 |
| 2 | `line` and `focus` on `ground` and `surface` | 3:1 |
| 3 | `good`, `bad` and `warn` on `ground` and `surface` | 4.5:1 |
| 4 | Data hues on `ground` and `surface` | 3:1 |
| 5 | Text on a data hue, on `action` and on `highlight` | 4.5:1 |
| 6 | Text on `inverse` | `onInverse` 7:1, `onInverse2` 4.5:1 |
| 7 | Distance from `focal` to `comparison`, for each vision type | 0.10 |
| 8 | Distance from `focal` to `ink`, and the chroma of `focal` | 0.10 and 0.08 |
| 9 | The hue arc of each data hue | None. A hue outside its arc is a stated exception |
| 10 | Hue change of a data role between light and dark | 20 degrees at most |
| 11 | Text ink and status words on each tint | `ink` 7:1, `ink2` 5:1, status 4.5:1 |
| 12 | Distance from `overprint` to `focal` and to `comparison`, for each vision type | 0.10 |
| 13 | Hierarchy on `ground` and on `surface`: the distance of `focal` from the background, minus the distance of `context`, `edge` and `hairline` | Over 0 |
| 14 | `context` on `ground` and `surface` | 3:1 |
| 15 | Distance from `action`, `select` and `focus` to `ink` | 0: the same value |

A warning does not fail a run. Three targets give one: `onHighlight` under 7:1,
`focal` to `comparison` under 0.14 in normal vision, and `third` under 0.04
from its nearest hue.

The report also has soft gates, which do not fail a run. One is hierarchy by
WCAG contrast, the measure before gate 13. The four colourways miss it on the
light ground.

`emit.mjs` also fails when a light data hue is under 3:1 on opaque white, which
is the ground of a Discord image.

## Generated files

`tokens/survey/` has one file for each surface.

| File | Surface |
| --- | --- |
| `roles.css` | Any page, and the token layer of the [kit](kit/README.md): every role and colourway as custom properties |
| `house.css` | Bosun artifacts, in the names of `house-2.css` |
| `astryx-palette.css` | The sites (`jomcgi.dev`, the factory landing page), in the names of the `palette.css` of `jomcgi.dev`. Each site has a checked copy: `projects/jomcgi-site/web/src/palette.generated.css`, with the test `//projects/jomcgi-site/web:palette_test`, and `projects/factory-landing/web/src/palette.generated.css`, with the test `//projects/factory-landing/web:palette_test` |
| `focal-ramp.css` | A site that shows an amount: three steps of the focal hue, `--data-focal-step-1` (the least) to `-3` (the most). `jomcgi.dev` has a checked copy, `projects/jomcgi-site/web/src/focal-ramp.generated.css`, with the test `//projects/jomcgi-site/web:focal_ramp_test` |
| `astryx-theme.json` | An app with its own Astryx theme: a `[light, dark]` pair for each colour name of `defineTheme`. The Grimoire friends app has a copy |
| `vega-lite.json` | Inline Discord charts, embedded by the [renderer](../../factory/discord/render/README.md) |
| `mermaid.json` | Inline Discord diagrams, embedded by the renderer |
| `t3-bridge.css` | A figure in a T3 Code chat reply. `inline.mjs` of the [kit](kit/README.md#a-figure-in-a-chat-frame) reads it. The host owns the ground, the text, the states and the font |
| `tokens.flat.json` | A host that injects role values as data; the tables of the renderer |
| `roam-widget.css` | A Roam widget: one inline block with every role and the font stacks |
| `roam-widget.md` | The guidance for the agents of Roam: the main roles and the font stacks |
| `roam-colourways.md` | The guidance for the agents of Roam: what each colourway replaces in the block |

`projects/roam/` holds copies of the three Roam files. After a change of them,
run `node projects/roam/tokens.mjs --write` from the repository root.
`//projects/roam:tokens_test` fails when a copy differs.

`astryx-palette.css` holds the interface colours (`--color-*` and
`--focus-outline-color`), `--lb-fail`, and the data colours `--data-focal`,
`--data-comparison`, `--data-third` and `--color-context`. It leaves these names
to a site: `--dial-*` and `--hikes-effort-*` (recorded exceptions),
`--portrait-*`, `--color-stars-*`, `--factory-*`, `--lb-provider-*`, and the
fonts, corners and shadows. The comment in the file says what to do with each
one. A site takes a checked copy from `:site_palette`, with a test that fails
when the copy differs, as `projects/roam/tokens.mjs` does.

`focal-ramp.css` is a file of its own, so a site with no such chart has no copy
of it. `emit.mjs` makes the steps from `focal`, with `ramp` in `colour.mjs`: the
hue stays, and the lightness gives the order. It is not a role in `tokens.json`.

`astryx-theme.json` is in the layout of Prettier, so an app can hold an exact
copy. The copy of the friends app is
`projects/grimoire/web/friends/src/theme/colours.generated.json`. After a
change, copy the file again and run `pnpm theme` there.
`//projects/grimoire/web/friends:theme_colours_test` fails when the copy
differs. It fails too when the compiled theme of the app has a colour of
Astryx that is not on the list in the test. `emit.mjs` lists each Astryx name
once, so the two Astryx files give a name the same role.

The font stacks come from `fonts` in `seed.json`. `emit.mjs` reads them there,
so a new stack does not raise the revision. The Roam files carry them whole. The
two Discord files take the first family of `text` and `display`, then the fonts
of `imageFallback`: a static image has only the fonts that the renderer ships.

## CI checks

| Target | Fails when |
| --- | --- |
| `:selftest` | The colour maths is wrong, a gate misses a bad value, the solver moves the wrong role, the site palette defines a name that it leaves to a site, the ramp of the focal hue has no order on a grey screen, or a theme pair is under its contrast floor |
| `:gates_test` | A value in `tokens/tokens.json` misses a hard floor, or a floor in `checks.mjs` differs from `RULE` |
| `:guide_test` | A value or a contrast figure in a colour table of `docs/visuals.md` differs from `tokens/tokens.json`, the table has no row for a role or a colourway that it must show, or the check misses a planted fault |
| `:drift_test` | A file in `tokens/` differs from a fresh run by one byte, is missing, or has no generator |

Run them on BuildBuddy with `ci test -- //projects/shared/design-system/...`.
