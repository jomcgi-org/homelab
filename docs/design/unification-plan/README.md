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
information, dense for a console (D19). Round six builds three live pages
again in Survey, each beside a picture of the page of today, and Joe found
that all three hold. Round seven gives the story a compact grid of its 1,367
issues, in two sets of colours, beside the bars of round six. Joe took the
grid with the colours of B, on two conditions: it answers a touch, and it
does not grow with the project (D20). A second pass of round seven holds
both: the grid has a greatest height and a smallest square, a list that does
not fit scrolls, and a touch brings its answer into sight. Joe found that it
looks great, and asked for a square to select and deselect, with a graph to
its related things. A third pass builds that: a press holds a square, and a
held issue shows lines to the issues that it is linked to. Joe found that it
holds. Round eight shows
the states between: what a page says while its data loads, when there is
none, when it is late, when the connection is off and when a part fails. Joe
took its rules: each part has its own state (D21). Joe then answered D2 to
D6: a phased migration, an interface with no hue, a hierarchy gate that
measures OKLab distance, a text floor of 14 px, and
`projects/shared/design-system/` as the home of the one source. The
[decisions](03-unified-architecture-plan.md#12-decisions-for-joe) are in the
plan. On 2026-12-25 Joe answered D7 to D15: Roam is the default when the
bridge works, with no pilot, the factory control page moves into Roam, all
five technical-drawing surfaces take Survey, and old pages are rewritten
before `house-1` goes. Joe started phase 1 on the same day, with the proof of
Roam beside it.

Two facts were found on the first day of delivery, and both change the
start of a phase. A Roam host was live already: another session built
`projects/roam/` on 2026-12-24, so the proof of Roam is now its open exit
checks (tokens for its widgets, a restore, the member rules). And Bosun
cannot publish a page: the removal of factory v1 on 2026-12-15 took the
artifact service and the upload of `/_lib/`. Phase 2 restores both first
([the pull requests of phase 2](04-phase-2-pull-requests.md)).

## Read in this order

| File | Answers |
| --- | --- |
| [survey-round-8.html](survey-round-8.html) | What a page says while its data loads, when there is none, when it is late, offline or failed, and how a report with no server tells its age |
| [survey-round-7.html](survey-round-7.html) | How the story shows its 1,367 issues in a compact grid: the colours, the bound, a dense form that scrolls, and a held square with its thread of linked issues |
| [survey-round-6.html](survey-round-6.html) | How Survey holds on three real pages: the factory story, its work list with one issue, and a runbook |
| [survey-round-5.html](survey-round-5.html) | How each chart form reads and answers a touch on a phone, at two densities |
| [survey-round-4.html](survey-round-4.html) | Whether a work row opens in place or grows into a sheet of its own |
| [survey-round-3.html](survey-round-3.html) | How a story page reads, and what the marker, overprint and project colourways add to Survey |
| [survey-round-2.html](survey-round-2.html) | How Survey moves, at four levels of motion, on the same four pages |
| [showcase.html](showcase.html) | What the ten directions look like, on four real pages, in light and dark, on a phone and a desktop |
| [02-aesthetic-directions.md](02-aesthetic-directions.md) | What each direction is, what it costs and which one to pick |
| [03-unified-architecture-plan.md](03-unified-architecture-plan.md) | How one token source, one piece kit and one block contract reach every surface, and what Joe must decide |
| [01-inventory-and-ux-audit.md](01-inventory-and-ux-audit.md) | What exists today, where it drifts and where it fails a reader |
| [04-phase-2-pull-requests.md](04-phase-2-pull-requests.md) | Which 26 pull requests move Bosun artifacts to the new kit, in which order, and what Joe must decide first |
| [05-phase-3-pull-requests.md](05-phase-3-pull-requests.md) | Which 32 pull requests move the sites and the server pages to Survey, in which order, what must not change, and what Joe must decide |
| [06-factory-story-source.md](06-factory-story-source.md) | Which source makes the public Factory story current again, which rule keeps a withheld issue out, and which 17 pull requests build it |

`showcase.html` is one file of 1.9 MB. Rounds two to five are 0.5 to 0.6 MB
each. Round six is 2.2 MB, because it holds four pictures of the pages of
today. Round seven is 1.1 MB and round eight 0.7 MB. No file loads anything
from the network. Open
them in a browser, or on a phone.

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
has the steps. Round three uses them for its three states, round seven for
its four, round eight for its six, and rounds four to six for their two.
[How to judge round three](02-aesthetic-directions.md#how-to-judge-round-three),
[How to judge round four](02-aesthetic-directions.md#how-to-judge-round-four),
[How to judge round five](02-aesthetic-directions.md#how-to-judge-round-five),
[How to judge round six](02-aesthetic-directions.md#how-to-judge-round-six),
[How to judge round seven](02-aesthetic-directions.md#how-to-judge-round-seven)
and [How to judge round eight](02-aesthetic-directions.md#how-to-judge-round-eight)
have the steps.

## Supporting files

| Path | Holds |
| --- | --- |
| `tokens/` | The gated token file, the gate report, the per-direction stylesheets and the generated surface adapters |
| `tools/` | The colour maths, the gates, the solver and the generators ([README](tools/README.md)) |
| `showcase-src/` | The showcase source: pieces, the motion layer, the story piece, the sheet piece, thirteen content pages, one grammar file for each direction, the build and the checks. Four of the pages are real: `capture.mjs` reads them from the live site into `content/real-snapshot.json` and `content/real-units.json`, and `real.mjs` writes them from those files. Three pages show the states of their data: `cases.js` is their sample host, with the cases of `cases.json`. [SPEC.md](showcase-src/SPEC.md) is the brief. [HOOKS.md](showcase-src/HOOKS.md) is the contract between the pieces and a direction |
| `evidence/` | Screenshots of today's surfaces for the audit, contact sheets of the showcase, film strips of the moves (`motion-*.webp`), the pictures of today's pages for round six (`today-*.webp`), the pictures of the grid of round seven (`survey-grid*.webp`), and the pictures of the states of round eight (`survey-states*.webp`) |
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
node showcase-src/real.mjs       # the four real pages, from content/real-snapshot.json and real-units.json
node showcase-src/build.mjs      # showcase.html and the seven round files
node showcase-src/verify.mjs     # renders every direction, theme and width, and measures
node showcase-src/verify.mjs survey --motion   # the motion layer, at each level
node showcase-src/verify.mjs survey --story    # the story page
node showcase-src/verify.mjs survey --sheet    # the sheet of a row
node showcase-src/verify.mjs survey --prove    # 35 planted faults: each check must see its fault
node showcase-src/verify.mjs survey --charts   # the chart sheet, at both densities
node showcase-src/verify.mjs survey --prove-charts   # 43 planted faults in the chart forms
node showcase-src/verify.mjs survey --real     # the four real pages, against the facts of today
node showcase-src/verify.mjs survey --prove-real     # 107 planted faults in the real pages
node showcase-src/verify.mjs survey --states   # the states of the data, on a clock that the check turns
node showcase-src/verify.mjs survey --prove-states   # 41 planted faults in the states
node showcase-src/film.mjs story plotted --at steps   # a film strip of one move
node showcase-src/film.mjs --sheet open        # a film strip of the sheet; also close and drag
node showcase-src/film.mjs charts plotted --at scrub --n 3   # a drag on chart 3; also chart and table
node showcase-src/film.mjs real-work --sheet open --row HOME-1244   # the sheet of a real row
node showcase-src/film.mjs real-grid --at draw   # the grid draws; also drag, pan, nudge and thread, for a finger on it
node showcase-src/film.mjs --state load        # the console fills; also retry and offline
```

`capture.mjs` is the only script that uses the network. It reads the live
pages again and writes new pictures, a new snapshot and a new units file
([how](showcase-src/HOOKS.md#capture)). With `--units-from` it writes only the
units file, from a capture that it kept, and uses no network.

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
| `verify.mjs`: overflow, 44 px targets, text size, contrast, dead space, fonts, the live block, the fixed action bar and its room at the end of the page, reduced motion, same content | 178 states, 0 failures: 160 page states and 18 explorer states |
| `verify.mjs survey --motion`: each level ends in the Still page, the first phone screen keeps its reading budget, reduced motion gives Still | 52 states, 0 failures: 48 as chosen and 4 with the marks on the report. The end state differs from Still by 0 pixels |
| `verify.mjs survey --story`: one current step at each scroll place, the state of the figure at each step, one move for each property on a fast scroll, the plain document in print, in a tall frame, in a low window and without script | 21 states, 0 failures: 17 as chosen and 4 with the marks. The pinned figure takes 43.9% of a phone window at most |
| `verify.mjs survey --sheet`: what a sheet holds and where it stands, the first and the last frame of each move, the focus, the inert list, a move that an input turns round, the drag, an action, the cut at Still and with reduced motion, the time of each move, where the piece is off, each frame of round four and a sandboxed host | 55 states, 0 failures. The end of each move differs from the page at rest by 0 pixels. From the input to the last frame, the best of five tries or more, an open takes 247 to 278 ms and a close 207 to 238 ms |
| `verify.mjs survey --prove`: 35 faults, planted in the sheet piece one at a time | Each check saw its fault |
| `verify.mjs survey --charts`: each figure against its own table at both densities: the fit and the size of each text, the length of each mark against its number, one scale across the panels, the gap, the order of the contrasts, the values rule, a tap, a sideways drag, a vertical drag, the sort, the keys, a window edge that cuts a plot, the draw against Still, reduced motion, the page without script, print, each frame of round five and a sandboxed host | 79 states, 0 failures. The lie factor is 0.999 to 1.036. At Plotted the end of the draw differs from Still by 0 pixels |
| `verify.mjs survey --prove-charts`: 43 faults, planted in the chart forms one at a time | Each check saw its fault |
| `verify.mjs survey --real`: each number, title and sentence of the four real pages against the snapshot and the units file of the page of today, the chart checks on each chart, long titles, the sheet of a real row, the page without script and in print, no request to the network, each frame of rounds six and seven and a sandboxed host, and a step to the next state while the page still moves. On the grid: each square against its item, the four marks, a touch, the keys, the key, the draw and the list in its fold. On its bound: the greatest height, the form that scrolls, a touch and a pull on it, the two buttons, the answer in sight, and a list of 20,000 items. On a hold: a peek, a press with a mouse and with a finger, each way to let go, the rings, the lines and the row against the links of the list, an item with 40 links, and the time of each move | 285 states, 0 failures. The lie factor is 1.000 to 1.044. At Plotted the end of each draw differs from Still by 0 pixels, and the grid draws in 699 to 701 ms. The sheet of HOME-1244 opens in 246 to 277 ms and closes in 209 to 235 ms. The check allows 240 ms for a close. On a phone a list of 2,000, of 5,000 and of 20,000 items gives one height: 258 px, and 125 px in the dense form. With 20,000 items on a CPU four times slower, the longest task of the load takes 0.75 s, and no task takes more than 50 ms while the grid moves |
| `verify.mjs survey --prove-real`: 107 faults, planted in the real pages one at a time | Each check saw its fault |
| `verify.mjs survey --states`: the three pages of round eight in each state of their data, on a clock that the check turns: the place of each part while a page loads, the end page against the fresh page, the time of the word "Loading", the limit of 10 s, the age against the clock, one `warn` mark on a page, the line at the top edge and its 2 s after the connection is back, the cause and the button, the press in the next frame, the focus, a sentence for each empty part, the empty chart in its place, the draw of each chart, the report with no host, the page without script and in print, the cut at Still, the contrast, no long task on a CPU four times slower, each state of round eight and a sandboxed host | 108 states, 0 failures. While a page loads, the layout shift of the first screen is 0. A page that got its data differs from the fresh page by 0 pixels |
| `verify.mjs survey --prove-states`: 41 faults, planted in the states one at a time | Each check saw its fault |
| Relative links and anchors in this folder | 157 checked, 0 bad |
| Mermaid diagrams | 11 of 11 parse and render |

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
  frame of `survey-round-5.html` and in a sandboxed host. With `--real` it
  checks the start state, the pictures, a touch and a sheet in
  `survey-round-6.html`, and the start state, a hold on the grid with its
  release, and each step between the states in `survey-round-7.html`. It does both also in a
  sandboxed host. With `--states` it checks the start state, Replay, each
  step between the six states, the connection and a press on Try again in
  `survey-round-8.html`, at three window sizes and in a sandboxed host. One-off scripts checked the rest of rounds two to six: the
  start state, the attributes of each specimen, Replay, Speed, the picks
  line, and that the story runs in a specimen and in a hosted frame 620 px
  high or more. For round seven they checked the four states at four
  window sizes, dark, a tap, a pull and the Newer button in a specimen
  frame, and an old address that names a view the round does not have. They
  also compared 42 full pictures of the ten Survey pages before and after
  the second pass: none differs. For the third pass they used a mouse and a
  finger on the grid page: a peek, a hold, the way to the link, each way to
  let go, a step in the row and the keys. They compared 54 full pictures of
  the 13 Survey pages before and after it: only the 6 of the grid page
  differ. For the two repairs that came with it, they measured the page of
  20,000 items with each of the two `:has()` rules taken out, read the room
  for the action bar and the pinned line against the build before, and
  planted a page with no room for the bar: the check saw it. Those scripts
  are not in this folder.
- **The repository formatter.** These files did not go through `ci lint`.
  `showcase.html`, the seven round files and `tokens/out/` are generated, so a
  PR must exempt them from the formatter or format the sources.
- **The live host.** The live block runs on a simulated host. No test used a
  real Roam session. The states of round eight come from a sample host with a
  list of cases: no test used a real server, a real loss of a connection or a
  screen reader.

## Status of these files

These files are not a listed document type in
[docs/writing.md](../../writing.md). They support one decision. After Joe
decides, the lasting rules move to [docs/visuals.md](../../visuals.md), the
surface guides and HOME issues. This folder then leaves the branch, or stays as
a record if Joe wants one.
