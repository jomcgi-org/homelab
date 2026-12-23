# Design system unification plan

An assessment for one decision: which look and which architecture make all
agent-made content build from the same pieces. Drafted 2026-12-22 on branch
`t3/design-system-unification-plan`. It changes no production file.

Joe chose direction 05, Survey, on 2026-12-23
([the choice](02-aesthetic-directions.md#the-choice)). Round two tests four
levels of motion on it. Round three adds a story page, and three marks taken
from Riso and Plate. Joe chose the default motion level and took the three
marks on the same day. Round four shows a work row that grows into its own
sheet, and Joe took the sheet (D18). Round five shows each chart form on a
phone at two densities, and Joe took the split: roomy for a page that shares
information, dense for a console (D19). The
[open decisions](03-unified-architecture-plan.md#12-decisions-for-joe) are in
the plan.

## Read in this order

| File | Answers |
| --- | --- |
| [survey-round-5.html](survey-round-5.html) | How each chart form reads and answers a touch on a phone, at two densities |
| [survey-round-4.html](survey-round-4.html) | Whether a work row opens in place or grows into a sheet of its own |
| [survey-round-3.html](survey-round-3.html) | How a story page reads, and what the marker, overprint and project colourways add to Survey |
| [survey-round-2.html](survey-round-2.html) | How Survey moves, at four levels of motion, on the same four pages |
| [showcase.html](showcase.html) | What the ten directions look like, on four real pages, in light and dark, on a phone and a desktop |
| [02-aesthetic-directions.md](02-aesthetic-directions.md) | What each direction is, what it costs and which one to pick |
| [03-unified-architecture-plan.md](03-unified-architecture-plan.md) | How one token source, one piece kit and one block contract reach every surface, and what Joe must decide |
| [01-inventory-and-ux-audit.md](01-inventory-and-ux-audit.md) | What exists today, where it drifts and where it fails a reader |

`showcase.html` is one file of 1.9 MB. The four round files are 0.6 to 0.7 MB
each. No file loads anything from the network. Open them in a browser, or on
a phone.

## Use the showcase

1. Open **View** and select **Ten directions**. You see the same page in each
   direction.
2. Select a direction, then go through the four pages: Report, Explainer,
   Decision and Console.
3. Change the theme, and set **Connection** to **Offline** on the Decision or
   Console page.
4. Mark each direction **Keep** or **Drop**. **Copy my picks** puts the list
   on the clipboard.

The address keeps the direction, page, theme and view, so a link opens the
same state.

Round two uses the same controls for its four levels, and adds **Replay** and
**Speed**. [How to judge the levels](02-aesthetic-directions.md#how-to-judge-the-levels)
has the steps. Round three uses them for its three states, and rounds four
and five for their two.
[How to judge round three](02-aesthetic-directions.md#how-to-judge-round-three),
[How to judge round four](02-aesthetic-directions.md#how-to-judge-round-four)
and [How to judge round five](02-aesthetic-directions.md#how-to-judge-round-five)
have the steps.

## Supporting files

| Path | Holds |
| --- | --- |
| `tokens/` | The gated token file, the gate report, the per-direction stylesheets and the generated surface adapters |
| `tools/` | The colour maths, the gates, the solver and the generators ([README](tools/README.md)) |
| `showcase-src/` | The showcase source: pieces, the motion layer, the story piece, the sheet piece, six content pages, one grammar file for each direction, the build and the checks. [SPEC.md](showcase-src/SPEC.md) is the brief. [HOOKS.md](showcase-src/HOOKS.md) is the contract between the pieces and a direction |
| `evidence/` | Screenshots of today's surfaces for the audit, contact sheets of the showcase, and film strips of the moves (`motion-*.webp`) |
| `_research/` | The Roam, Chord and Rex research note, and the audit's raw notes |

The lineage of four directions comes from the
[design catalog](../README.md) in this folder's parent.

## Rebuild and check

Use Node 22 or later. `tools/` needs no packages.

```sh
node tools/selftest.mjs          # colour maths and gates catch known bad values
node tools/solve.mjs             # seed-tokens.json to tokens/tokens.json
node tools/gates.mjs             # gate report; exit 1 on a hard failure
node tools/emit.mjs              # stylesheets, adapters, token tables
node tools/doc-tables.mjs        # token tables inside 02-aesthetic-directions.md
node showcase-src/build.mjs      # showcase.html and the four round files
node showcase-src/verify.mjs     # renders every direction, theme and width, and measures
node showcase-src/verify.mjs survey --motion   # the motion layer, at each level
node showcase-src/verify.mjs survey --story    # the story page
node showcase-src/verify.mjs survey --sheet    # the sheet of a row
node showcase-src/verify.mjs survey --prove    # 35 planted faults: each check must see its fault
node showcase-src/verify.mjs survey --charts   # the chart sheet, at both densities
node showcase-src/verify.mjs survey --prove-charts   # 43 planted faults in the chart forms
node showcase-src/film.mjs story plotted --at steps   # a film strip of one move
node showcase-src/film.mjs --sheet open        # a film strip of the sheet; also close and drag
node showcase-src/film.mjs charts plotted --at scrub --n 3   # a drag on chart 3; also chart and table
```

`verify.mjs` needs a headless Chromium. `showcase-src/HOOKS.md` says where it
finds one.

`build.mjs` also writes `showcase-src/dist/showcase-artifact.html` and one
`survey-round-N-artifact.html` for each round. Publish those files to a host
that frames the page at a fixed size. Each is the same explorer, and it fills
the screen that the host gives it.

To change a colour, edit `showcase-src/seed-tokens.json` and run the commands
in order. Never edit `tokens/` by hand.

## What the checks cover

| Check | Last result |
| --- | --- |
| Token gates: contrast of text, lines and fills, separation of the data hues, the hue rule, constancy across themes, the overprint colour ([report](tokens/gate-report.md)) | 1,972 measurements over 17 views, 0 hard failures, 0 warnings, 0 hue exceptions. The views are 9 directions, and 4 colourways each for Survey and Plate |
| Self-test of the colour maths and the gates | 267 of 267 checks pass |
| `verify.mjs`: overflow, 44 px targets, text size, contrast, dead space, fonts, the live block, reduced motion, same content | 178 states, 0 failures: 160 page states and 18 explorer states |
| `verify.mjs survey --motion`: each level ends in the Still page, the first phone screen keeps its reading budget, reduced motion gives Still | 52 states, 0 failures: 48 as chosen and 4 with the marks on the report. The end state differs from Still by 0 pixels |
| `verify.mjs survey --story`: one current step at each scroll place, the state of the figure at each step, one move for each property on a fast scroll, the plain document in print, in a tall frame, in a low window and without script | 21 states, 0 failures: 17 as chosen and 4 with the marks. The pinned figure takes 43.9% of a phone window at most |
| `verify.mjs survey --sheet`: what a sheet holds and where it stands, the first and the last frame of each move, the focus, the inert list, a move that an input turns round, the drag, an action, the cut at Still and with reduced motion, the time of each move, where the piece is off, each frame of round four and a sandboxed host | 55 states, 0 failures. The end of each move differs from the page at rest by 0 pixels. From the input to the last frame, the best of five tries or more, an open takes 248 to 277 ms and a close 208 to 235 ms |
| `verify.mjs survey --prove`: 35 faults, planted in the sheet piece one at a time | Each check saw its fault |
| `verify.mjs survey --charts`: each figure against its own table at both densities: the fit and the size of each text, the length of each mark against its number, one scale across the panels, the gap, the order of the contrasts, the values rule, a tap, a sideways drag, a vertical drag, the sort, the keys, a window edge that cuts a plot, the draw against Still, reduced motion, the page without script, print, each frame of round five and a sandboxed host | 79 states, 0 failures. The lie factor is 0.999 to 1.036. At Plotted the end of the draw differs from Still by 0 pixels |
| `verify.mjs survey --prove-charts`: 43 faults, planted in the chart forms one at a time | Each check saw its fault |
| Relative links and anchors in this folder | 103 checked, 0 bad |
| Mermaid diagrams | 7 of 7 parse and render |

What the checks do not cover:

- **Browsers.** Each render ran in headless Chromium. No run used Safari or
  Firefox, and no run used a real phone. The stylesheets use CSS nesting,
  `light-dark()` and `:has()`, so the showcase needs iOS 17.5 or later. The
  motion layer also uses `linear()` easing, and the story piece uses
  registered custom properties.
- **Frame rate.** The motion checks measure where each move ends and when the
  text reads. No run measured the frame rate of a move on a phone.
- **The sheet and the charts on a device.** No run used a finger on glass, a
  screen reader, a real safe-area inset or the Back gesture of a phone.
- **The round files.** `verify.mjs` checks the explorer of `showcase.html`.
  With `--sheet` it also opens a sheet in each frame of `survey-round-4.html`
  and in a sandboxed host. With `--charts` it touches the first chart in each
  frame of `survey-round-5.html` and in a sandboxed host. One-off scripts
  checked the rest of rounds two to five: the start state, the attributes of
  each specimen, Replay, Speed, the picks line, and that the story runs in a
  specimen and in a hosted frame 620 px high or more. Those scripts are not
  in this folder.
- **The repository formatter.** These files did not go through `ci lint`.
  `showcase.html`, the four round files and `tokens/out/` are generated, so a
  PR must exempt them from the formatter or format the sources.
- **The live host.** The live block runs on a simulated host. No test used a
  real Roam session.

## Status of these files

These files are not a listed document type in
[docs/writing.md](../../writing.md). They support one decision. After Joe
decides, the lasting rules move to [docs/visuals.md](../../visuals.md), the
surface guides and HOME issues. This folder then leaves the branch, or stays as
a record if Joe wants one.
