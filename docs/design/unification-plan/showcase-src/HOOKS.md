# Hooks: the contract for a direction builder

`SPEC.md` holds the art direction. This file lists what your CSS can use. You
write one file, `directions/<id>.css`. Block 1 (structure tokens) exists; you
write block 2 (grammar).

## Rules

1. Edit only `directions/<id>.css`. `pieces.css`, `pieces.js` and `content/`
   are frozen. If a hook is missing, report it.
2. Scope every rule to `[data-direction="<id>"]`. Keep block 2 at 300 lines
   or fewer.
3. Use tokens for every colour: `var(--focal)`, never a hex value. A tint is
   `var(--tint-focal)`, `var(--tint-comparison)` or `var(--tint-third)`.
4. Every direction passes the UX contract (SPEC section 3).
5. Animate transform and opacity only, 80 to 120 ms.
6. Keep a `:has()` near its subject. On the root, the body or the page, a
   `:has()` with a descendant step makes each change of the page cost a search
   of the whole page. Use child steps (`:has(> .a > .b)`), or an attribute that
   the script sets on the root. "Real pages" has the measurement.

`directions/ink.css` and `directions/manual.css` are finished examples.

## Cascade

The build puts the files in `@layer tokens, pieces, direction`. A rule in your
file wins over every rule in `pieces.css`, at any specificity. Two rules in
your own file compare by specificity as usual. CSS nesting works:

```css
[data-direction="ulm"] {
  .stat.lead { background: var(--inverse); }
}
@media (min-width: 760px) { [data-direction="ulm"] { .stats { gap: 8px; } } }
```

`.vh`, `[hidden]` and the reduced-motion rule use `!important` in the lower
layer. You cannot override them.

## Build and verify

Use Node 22 or later. The browser check needs `puppeteer-core` and
`@sparticuz/chromium`. Set `SHOWCASE_BROWSER_ROOT` to a directory whose
`package.json` resolves both; the installed `projects/jomcgi-site/web`
package does.

```sh
node build.mjs ulm              # dist/ulm-*.html only; fast
node verify.mjs ulm             # 16 states, smoke tests and 2 contact sheets
node verify.mjs ulm --no-sheets # the same checks, no images
node build.mjs                  # everything, and ../showcase.html
node verify.mjs                 # all directions and the explorer (7 min)
```

`verify.mjs` reads `dist/`, so build first. It exits 1 on a failure, writes
`verify-report.json`, and keeps the results of the other directions. Then open
`../evidence/showcase-<id>.webp` and `showcase-<id>-desktop.webp` and look at
them. A pass is the floor, not the finish.

Open a specimen with `dist/<id>-<page>.html?theme=dark&connection=offline`.
`?host=local` runs the static tier with no peers.

`build.mjs` also writes `dist/showcase-artifact.html`. It is the explorer with
`data-host="screen"` on the root, for a host that frames the page at a fixed
size, such as a published artifact. The explorer then fills that screen, as it
does in its own tab. Without the attribute, a framed explorer keeps one fixed
height, because an inline host grows its frame to fit the page.

The checks open every `details`, tab panel and empty state, so style them all.
The contrast check reads the nearest opaque **ancestor** ground. If you place
text on a sibling's plane, give the text its own `background` too.

## Root attributes

| Attribute | Values |
| --- | --- |
| `data-direction` | your id |
| `data-page` | `report`, `explainer`, `decision`, `console`, `story` in round three, `charts` in round five, `real-runbook`, `real-story` and `real-work` in round six, `real-grid` in round seven, and `states-console`, `states-report` and `states-static` in round eight |
| `data-theme` | `light`, `dark`, or absent (follows the system) |
| `data-colourway` | `jasper`, `peach`, `russet`, `eosine`. Plate has token values for it. Survey has them too, and uses them only with `data-colours="project"` |
| `data-colours` | `project`, or absent. Survey only: the page takes the colourway of `data-colourway` |
| `data-marks` | A list of `marker` and `overprint`, or absent. Survey only, block 4 of its file |
| `data-motion` | The motion level. See "Motion" |
| `data-rows` | `sheet`, or absent. A work row opens as a sheet of its own. See "Sheet" |
| `data-density` | `dense`, or absent. Lower charts, smaller gaps and key values only, for a page that a person opens many times a day. See "Charts on a phone" |
| `data-units` | `open`, or absent. The colours of a unit plot. Absent: the work that is done has the focal hue. `open`: the open work has it, and the done work is grey. See "Charts on a phone" |
| `data-case` | A case of `cases.json`, or absent. Only the sample host reads it. See "Data states" |
| `data-pinned` | present while a Sync line is pinned at the top edge. `pieces.js` sets it. See "Data states" |
| `data-embedded` | present on a tall specimen in the explorer grids, where the frame is as tall as its content. A viewport specimen (the One view) does not have it |

Breakpoints: `max-width: 759px` is the phone form, `min-width: 760px` the
desktop form. The gutter grows at 640 px.

## Custom properties

Colour roles: SPEC section 4, plus the three tints. `--shadow` and
`--rule-strong` have no default use; your grammar applies them.

| Property | Default | Use |
| --- | --- | --- |
| `--u` | 4px | Spacing unit. All padding and gaps are multiples of it. |
| `--section-gap` | 12 units | Space above a section. |
| `--page`, `--gutter`, `--page-pad` | 1120px, 16/24px, computed | A full-bleed child of `.page` uses `margin-inline: calc(var(--page-pad) * -1); padding-inline: var(--page-pad)`. |
| `--label-size`, `--label-weight` | 14px, 500 | Labels (`dt`, table heads, field names). |
| `--label-case`, `--label-track` | set in block 1 | Applied to the kicker, every `dt`, table heads, `.code-title`, `.log-title`, `.step-state`, `.act-status`. |
| `--value-size`, `--value-lead-size`, `--value-weight` | 30px, 44px, 600 | Stats. |
| `--spec-col` | 6.5rem phone, 11rem desktop | Label column of `.spec`. |
| `--mark-size` | 11px | State mark. |
| `--who-size`, `--r-agent` | 26px, 0 | Presence mark, and the corner of an agent's mark. |
| `--cell-gap`, `--cell-height` | 2px, 18px | Meter cells. |
| `--tone` | per element | Set on `.state`, `.callout`, `.delta`, `.sync` and log rows from their data. Use it for the mark or the edge. |
| `--mark` | per state | The mask of the current mark. |
| `--mark-queued` ... `--mark-failed` | our drawings | Redefine one on the root to change a state's shape everywhere. |
| `--i-check`, `--i-chevron`, `--i-triangle` | our drawings | Masks. Paint with `background` and `mask`. |
| `--edge-ink`, `--edge-width` | ink2, 1.5px | Set on `.edge`. |
| `--chart-paper` | `--ground` | The halo behind chart text. Set it if a figure sits on another ground. |

## Chart switches

Set these on the root. `pieces.js` reads them when it draws. All numbers are
unitless or px.

| Switch | Values |
| --- | --- |
| `--chart-bar-radius` | number; rounds the value end only |
| `--chart-line-width` | length |
| `--chart-point`, `--chart-point-size` | `circle`, `square`, `none`; half width, default 4 |
| `--chart-grid` | `lines`, `dots`, `ticks`, `none` |
| `--chart-endpoint` | `plain`, `boxed`, `disc` |
| `--chart-ground` | `none`, `grid` (24 px squares) |
| `--chart-blend` | `normal`, `multiply`, `screen`; the `mix-blend-mode` of bars |
| `--chart-step` | `step` draws a stepped line |
| `--chart-pair-overlap` | 0 to 1, the share of a bar that a pair overlaps; default 0. Above 0 the kit also draws the part that the two bars share, `path.bar[data-role="both"]`, after the two bars of each row. Its fill is `none` until a direction sets one |
| `--chart-bar-share` | share of the slot that bars fill; default 0.72 |
| `--chart-bar-size` | thickness of a horizontal bar; default 20 |
| `--chart-height` | default 230 below 480 px of width, else 290 |
| `--chart-panel-height` | the plot of one small multiple; default 72 below 480 px of width, else 96 |
| `--chart-units-height` | the grid of a unit plot at most; default 260 below 600 px of width, else 130. Dense: 130. A list that does not fit scrolls. See "Unit plot" |
| `--chart-values` | `all` prints every value that fits. `key` prints the first, the last, the highest, the lowest and the focal value. If two values would touch, `all` falls back to `key`. With the switch a pair of columns prints its key values at both settings, so that its two names have room. A ranked bar prints each value at both. Without the switch columns and bars print as at `all`, and a line prints its two ends |
| `--chart-ticks` | `few` keeps every second value line, where that ends on the last one |

The last ten are additions to the SPEC list.

## Chart DOM

Text is drawn at true size and redrawn on resize. Style marks with `fill` and
`stroke`. Change a text size only between 12 and 15 px, because the layout
measures the text.

```text
figure.figure
  figcaption.claim
  div.chart[data-type="line|bars|paired|hbars|multiples|units"]
    div.chart-plot > svg.chart-svg
      g.chart-ground > path
      g.chart-grid   > line.gridline[data-style] line.axis-tick line.baseline line.target
                       path.range[data-role="focal"]
                       text.gap, in a gap of the line
      g.chart-marks  > path.bar[data-role]
                       path.series-line[data-role]
                       circle|rect.point[data-role][data-last]  .endpoint-disc
      g.chart-front  > line.leader  line.baseline  rect.endpoint-box
      g.chart-text   > text.tick[data-axis="value|category"]
                       text.value[data-role] text.bar-label[data-role]
                       text.series-label[data-role] text.endpoint-label
                       text.target-label text.note
                       rect.label-tag[data-for="<class of its text>"]
    div.chart-table.vh > table
  p.source

small multiples, in div.chart-plot:
  div.panels > div.panel[data-role] > p.panel-head > span.panel-name  b.panel-value
                                      div > svg.chart-svg > path.range[data-role]
  p.chart-scale, or in div.panels if the last row has a free place

unit plot, in div.chart:
  div.unit-key > button.unit-mark[data-state][aria-pressed] > b  span
  div.chart-plot > svg.chart-svg
    g.chart-marks[data-thread] > path.unit.unit-mark[data-state][data-off], one for each state
    g.chart-front > path.unit-line, one for each link  path.unit-now
                    path.unit-ring, all the rings  path.unit, the current and the linked squares
    g.chart-text  > text.unit-end, the first and the last key
  a list that scrolls has this in div.chart-plot, and no text.unit-end:
    div.unit-view[tabindex="-1"] > svg.chart-svg, the scroller
    div.unit-row > button.btn, Older  span  span, the two keys  button.btn, Newer
  div.unit-answer > p, the hint; or
                    p.unit-mark > b  code    p.unit-title    p, the days    a.btn
                    p.unit-links > button.unit-mark[value], a linked item
                                   span.unit-mark, the item itself
                    button.unit-clear, in a hold only
the list of a unit plot, beside the table in the figure:
  details.units > summary
                  ol > li.unit-mark[data-state][data-links] > a  b, the state  span, the title  small, a day

table with bars:
  table.table[data-bars] > th[data-bar] > button.sort
                           td > span.cell > span.cell-num  span.cell-track > i.cell-bar
```

`[data-thin]` marks a category or a value that is in the drawing for the
scripts and not printed. A category thins out if two would touch: the first and
the last always print, and the rest stand at an even step.

`data-role` is `focal`, `comparison` or `ink`. A bar can also be `both`: the
part of a column that a pair shares. It is not a series. Each `.label-tag` is a rect
behind its text, hidden by default: `.label-tag[data-for="value"] { display:
block; fill: var(--highlight); }` shows it.

## Optional parts

Every page has these parts. They are hidden until your CSS shows them.

| Part | Holds | Show with |
| --- | --- | --- |
| `.kicker` (`data-no`), inside it `.kicker-name`, `.kicker-rev` | "Weekly report", "rev 22 Dec", sheet number | `display: block` on each |
| `.roles > li[data-role]` | what each hue means on this page (Plate's chip key) | `display: flex` |
| `.head-fact` | one fact at the right of a section head | `display: block` |
| `.section-head.quiet` | the head "By the numbers" | `position: static; width: auto; height: auto; overflow: visible; clip-path: none` |
| `.gauge` | value against target | `display: block` |
| `.spark` | the last five values | `display: block` |
| `.option-facts` | write speed, disk and restore time per option | `display: block` |
| `.step-state` | done, now, next | `position: static; width: auto; height: auto; clip-path: none` |
| `.act-type` | the action's type code in the log | `display: inline` |

`h1 em` marks the key numbers in a title. `.lede em` marks them on the console.
Both look like the text around them until you style them.

## Pieces

**Hero.** `header.hero > p.kicker, h1, p.lede, dl.meta, ul.roles`. Each meta
row is `div[data-k="period|state|owner|as-of"] > dt, dd`. To place one meta
row elsewhere in the hero, use `display: contents` on `.meta` and a grid on
`.hero`.

**Layout.** `section.section > div.section-head (h2, span.head-fact) +
div.section-body`. `div.opening` wraps the stats and the first sections of the
report; it stacks by default and can become two columns. `div.split` holds two
sections, or a figure and a callout. `div.grid.two` holds two figures or code
blocks.

**Stats.** `dl.stats > div.stat[.lead] > dt, dd.value, dd.delta[data-dir]
[data-tone], dd.gauge, dd.spark`. The console uses `dl.stats.strip` with no
lead. Order comes from flex `order`: value 0, label 1, delta 2, gauge 3, spark
4. Drawn parts: `.gauge-scale > .gauge-fill, .gauge-target` with `--v` and
`--t` from 0 to 1, then `.gauge-word`; `.spark svg > .spark-line, .spark-end`.

**Text.** `p.statement em`; `dl.spec > div > dt, dd`;
`aside.callout[data-tone] > strong.callout-title, p`;
`ol.steps > li[data-state="done|now|next"] > h3, p, span.step-state`;
`ol.timeline > li > time, h3, p`. Steps use the counter `step`.

**Compare.** `div.compare > article.option[.pick][data-option][data-chosen] >
p.pick-word, h3 > span.option-key, p.option-sub, dl.option-facts, ul.pros,
ul.cons, ul.votes > li.who`. The words "Picked by" are `.votes::before`.

**Table.** `div.table-wrap > table.table[.stack]`, `td.num[data-label]`.
Below 760 px a `.stack` row is a grid of three cells under its row head.

**Flow.** `ol.flow > li.node[data-role="plain|focal|future"], li.edge
[data-role="focal"], li.group[aria-label] > ol`. In a node: `.node-no`,
`.node-name`, `.node-note`. An edge is a line (`::before`), an arrowhead
(`::after`) and a `span` with the verb. The boundary's name is
`.group::before`. `table.key` follows the flow.

**Code.** `pieces.js` wraps each block: `div.code-box > p.code-title, pre.code >
code > span.code-line`. Number the lines with a counter on `.code-line`.

**State.** `span.state[data-state]`; the mark is `::before`. A step's
`data-state` shares the attribute but not these values.

**Meter.** `div.meter > p.meter-label (b), div.meter-cells > i[data-on]`, or
`div.meter-bar > i` when the maximum is over 40. The bar answers a
touch only if it has `data-words`.

**Controls.** `button.btn[.primary]`, `div.actions`, `div.seg >
button[aria-pressed]`, `div.tabs > button[role=tab][aria-selected] >
span.count`, `label.toggle > input, span`, `label.field > span, input`,
`div.filterbar`, `p.readout`, `p.empty`. The keys 1 to 9 select a tab while
focus is in the board.

**Rows.** `ul.rows > li.row[data-needs] > details > summary > span.state,
.row-id, .row-title, .row-facts, .chev`, then `div.row-body > dl.spec,
div.actions`. The summary is a grid with the areas `state id title facts chev`.

**Foot.** `footer.foot > dl.prov > div > dt, dd`.

## Live pieces

```text
section.section.live[data-sync="live|syncing|offline"]
  header.live-head
    h2
    div.presence-box
      ul.presence[data-open] > li.who[data-kind][data-role][data-activity]
                                 > .who-mark .who-name .who-note
      button.btn.presence-fold          phone only: "3 here"
    p.sync > .sync-mark .sync-word .sync-detail
  div.section-body
    div.actionbar[data-done]            fixed at the bottom of a real phone
      div.dispatch[role=status][data-status][data-wait]
        p.dispatch-what > b
        button.btn                      Undo
        p.dispatch-when > .dispatch-count .dispatch-progress > i (--p, 1 to 0)
      div.actions[hidden]               hidden while the dispatch is open
    div.log
      ol.actlog > li[data-status="pending|sent|acked|failed"][data-wait="undo|connection"]
                    > .who, .act-type, .act-words, .act-status, time, p.act-reply
      details.payload
```

- A console row shows its `.dispatch` in `.row-body`, above the same
  `.actions`.
- To show your own sync words (LINK NORMAL), give `.sync-word` the visually
  hidden style of `.step-state` in `pieces.css` and put your words in
  `.sync::after`. Assistive technology keeps the real state.
- The action bar is fixed where the page has a viewport of its own: the
  `dist/` page and the One view of the explorer. In the explorer grids
  (`data-embedded`) it stays in the flow.
- A fixed bar needs 136 px of room at the end of the page. The body gets that
  room only when the bar stands at `body > .page > .section > .section-body`,
  as in the tree above. A bar at another depth covers the end of the page.

## Host seam

`pieces.js` talks to one interface: `identity`, `presence`, `state`,
`actions`, `connection`, `parts`, `now()`, `dispatch()` and `undo()`.
`LocalHost` is the static tier. `SimLiveHost` adds peers, an acknowledgement
after about 900 ms and an offline queue. A page can give its own host:
`window.piecesHost = ({ LocalHost, SimLiveHost, PEERS }) => host`, before
`pieces.js`. "Data states" has the calls of `parts`. `window.Pieces` exposes `hosts`, `setTheme(theme)` and
`setConnection("live" | "offline")` for tests.

## Additions in stage 2

Each addition has a default that works in every direction. Style it only if
your grammar needs another form.

| Addition | What it is | How a direction restyles it |
| --- | --- | --- |
| `data-scroll="none, start, middle or end"` on `.tabs`, `pre.code`, `.table-wrap` | Where the scroller stands. `none`: all content fits, or the scroller is not on the page. | Select it: `.tabs[data-scroll="start"] { ... }`. |
| `span.scroll-cue[data-for="tabs, code or table"][data-edge="start or end"]` | A chevron on a solid block at each edge that has more content. It is a child of `body`, not of the scroller, takes no clicks and is hidden at that end. | `.scroll-cue[data-for="code"] { border-left: 1px solid var(--hairline); }`. Do not set `left`, `top`, `height` or `margin`. |
| `--cue-size` | Width of the block, 28px. The scroller keeps the same room as `scroll-padding`. | Set it on the root. |
| `--cue-ground`, `--cue-ink` | Unset. The default is the ground under the scroller and its text colour, read by `pieces.js` in each theme. | Set a token on the root, or on `.scroll-cue[data-for="..."]`. |
| `--cue-mark`, `--cue-mark-size` | `--i-chevron`, 16px. The mask points down; `pieces.css` turns it. | Set another mask, or a size. |
| `--cue-align`, `--cue-pad` | `center`, 0px. The height of the chevron in a tall block. | `start` with `16px` puts it at the first line. |
| `data-fonts="wait"` on the root | Set until the embedded fonts are ready, one second at most. `.page` is hidden, so the first paint is the final one. | Do not style it. |
| Series labels of a paired chart | Each label stands on a leader over one bar of its series, at the nearest spot that touches no value, bar or other label. The day can differ with your font. | No hook moves it. `--chart-height`, `--chart-bar-share` and `--chart-pair-overlap` change the room. |
| Source lines | `pieces.js` joins the dot to the words before it and keeps a range such as 15 to 21 on one line. | No hook. `text-wrap: balance` on `.source` gives even lines. |

## Known gaps

The builders of the ten directions reported these gaps. No hook covers one
yet. Add a hook to `pieces.css` or `pieces.js` only, so that it reaches every
direction.

| Gap | Effect today |
| --- | --- |
| `.edge` has no mark for an async call | A direction cannot give a call and a message two line styles |
| `.label-tag` has no `data-role` | Riso selects the tag of a series label with a `:has()` rule on the next element |
| The contrast check cannot see the tag behind a chart label | Riso declares the same `background` on the SVG text. SVG does not paint it |
| Padding on `.chart` makes the chart text smaller | Put the padding on `.chart-plot` |
| `.gauge-word` has no `--t` | A target label cannot stand under its tick |
| `.spark` has no label and no period | Ulm and Plate leave the sparkline hidden |
| Not every stat has a gauge and a sparkline | A stat row cannot depend on either part |
| `.roles` has one entry on the decision and console pages | Plate uses its comparison and third hues there with no entry in the key |
| A person has no short name | Blotter fixes its crew codes in CSS by role |
| The table has no hook for the pick column | Blotter and Flight Deck match the label that starts with "A " |
| No hook controls where a flow wraps | On desktop the second row of Broadsheet's flow starts with an arrow that has no source box |
| No hook marks the key row of the focal part | The number of that row cannot take the focal colour |
| The scroll cue of a code block covers 28 px of the code | Blotter's row bands stop under the cue |

## Motion

`motion.css` and `motion.js` are the motion layer. They do nothing until the
root has `data-motion`. The principle: the interface is quick and quiet, and
the data draws. Survey is the first direction with a motion grammar (block 3
of `directions/survey.css`).

### Levels

Set `data-motion` on the root before the scripts run, or open the page with
`?motion=<level>`. The query wins. Later, use `Motion.set(level)`: the script
does not watch the attribute.

| Level | What moves |
| --- | --- |
| none, or `off` | Nothing. The page is the page without the layer. |
| `still` | Nothing moves. Scrub works, and each change is a cut. |
| `quiet` | The answers to the reader: Press, Slide, Unfold, Swap, Wash, Turn, Hover, Sync and Scrub. |
| `plotted` | Quiet, and the page draws once: Arrive, Count, Plot, Route, Fill and Pin. |
| `lively` | Plotted with overshoot springs, longer draws, sections that rise on scroll and a reading route at the top of the window. |

`prefers-reduced-motion: reduce` forces `still` at every level, also when the
reader changes the setting while the page is open.

### What the layer promises

- The end state of each level is the page at `still`. A move takes its
  helper parts, attributes and inline styles away when it ends.
- A data part draws once per page view. A resize or a theme change shows the
  end state. Only `Motion.replay()` draws again.
- A watchdog ends a move that does not end by itself, 600 ms after its time.
- No move blocks a click, a key or a scroll.

### Tokens

`motion.css` sets the tokens for each level. A direction can set them again in
its block 3. `motion.js` reads them as numbers, so give a time in `ms` and a
distance in `px`, not a `calc()`.

| Token | Quiet | Plotted | Lively | Use |
| --- | --- | --- | --- | --- |
| `--m-press` | 90ms | 90ms | 90ms | A control goes down |
| `--m-fast` | 140ms | 140ms | 160ms | Small fades. A hover shows at once and leaves in this time |
| `--m-base` | 200ms | 220ms | 300ms | Slide, Unfold, the fade of Arrive |
| `--m-slow` | 320ms | 320ms | 520ms | The rise of Arrive, Pin |
| `--m-draw` | 700ms | 700ms | 1100ms | A line. Count takes 85% of it |
| `--m-gap` | 45ms | 45ms | 70ms | From one block to the next |
| `--m-rise` | 0px | 6px | 16px | How far a block rises |
| `--m-press-scale` | 0.97 | 0.97 | 0.95 | The size of a pressed control |
| `--e-out` | same | same | same | Decelerates. The default |
| `--e-io` | same | same | same | Slow at both ends. For a direction to use |
| `--e-spring` | critical | critical | overshoot of 10% | Press, Pin, points |

Use `--t-press`, `--t-fast` and `--t-base` in a CSS transition. They are the
same times, scaled by `Motion.rate()`.

On a phone the text of the first screen is readable by 350 ms at `plotted`
(500 ms at `lively`), and its numbers are final by 1000 ms (1400 ms). To keep
that budget, `motion.js` makes `--m-gap` smaller when the screen has many
blocks. A direction does not have to do this.

### How a direction tunes a move

1. Change a token. Start here.
2. Write a draw in CSS. The script puts `data-draw` on the hero and on each
   `ol.steps` and `ol.timeline` for the time of the draw. It gives each child
   its place as `--k`, from 0. An animation whose name starts with `draw-`
   on these elements, their children or their pseudo-elements then belongs to
   the timeline: `Motion` holds it, plays it, seeks it and ends it.

```css
@keyframes draw-pin { from { opacity: 0; transform: scale(0.4); } }
[data-direction="ulm"][data-motion] .steps[data-draw] > li::before {
  animation: draw-pin 260ms var(--e-spring) calc(var(--k) * 110ms) backwards;
}
```

Give each `draw-` animation the fill `backwards` and a finite count. Animate
opacity, transform or clip-path. Write no hidden state outside the keyframes.
A direction without a `draw-` rule shows its steps at once.

Scope every rule with `[data-motion]`, so the page without the attribute does
not change. Rule 5 at the top of this file is for block 2. The tokens replace
it in block 3.

### Attributes and parts

The script owns these attributes. Style them if you need to, and do not set
them, except the first two.

| Hook | Set while |
| --- | --- |
| `[data-motion]` on the root | The layer is on. The host sets it |
| `[data-motion-hold]` on the root, or `?hold=1` | The host sets it. The page waits at time 0 for `Motion.arrive()`, 2.4 s at most |
| `[data-draw]` and `--k` | A CSS draw runs, or waits for the reader |
| `[data-slide]`, `[data-slide-from]`, `.m-ghost` | The selected look goes from one tab or segment to another |
| `[data-fold="open"]`, `[data-fold="close"]` | A row or a payload opens or closes |
| `.m-count`, `.m-digit`, `.m-strip`, `.m-before` | A number rolls. The final text stays for assistive technology |
| `.chart[data-scrub]`, `.meter[data-scrub]`, `[data-snap]` on a mark | The reader scrubs a chart or a meter. The other marks go to 35%. The tag of a note, of a series name and of the words of a gap shows in the paper colour, and a printed value gets a wider halo, so each masks the crosshair under it |
| `.m-hair`, `.m-ring`, `.m-readout` | The crosshair, the ring on a point and the value box |
| `.m-route` | The reading route, `lively` only, not in an embedded page |

### API

`window.Motion` exists on every page.

| Call | Effect |
| --- | --- |
| `level` | The level in use: `off`, `still`, `quiet`, `plotted` or `lively` |
| `set(level)` | Changes the level. The page stays in its end state. Call `replay()` to see the arrival |
| `rate(x)`, `?rate=x` | The speed. 0.25 is four times slower. The undo bar ignores it, because it shows a real timer |
| `arrive()` | Starts a page that is on hold. A second call does nothing |
| `replay()` | Draws the page again |
| `finish()` | Goes to the end state at once |
| `seek(ms)` | Stops the clock and shows the page at that time. It does not start again by itself: call `finish()` or `replay()` |
| `done` | A promise. It settles when no move runs |
| `change(fn)` | Runs `fn` with a cross-fade of the whole page. Pieces uses it for the theme |

### Hooks in pieces.js

| Hook | Meaning |
| --- | --- |
| `pieces:draw` event on `.chart`, bubbles | The chart has new marks |
| `pieces:sort` event on a `table[data-sort]`, bubbles | The rows go to a new order in this task. The layer reads their places, then slides them |
| `pieces:show` event on `document` | The fonts are ready and the page shows |
| `pieces:load` event on `[data-part]`, bubbles | The part changes its state in this task. `detail` is `[before, after]`. See "Data states" |
| `pieces:start` event on `document` | The motion layer sends it when a page arrives or plays again. A sample host starts its case |
| `Pieces.placeCues()` | Puts the scroll cues in place again |
| `Pieces.cuesIn(el)` | The scroll cues that belong to an element |
| `--undo` on `.dispatch` | The length of the undo timer |

A person who stays in the presence list keeps the same `li`, so only a new
person pins.

### Verify and film

```sh
node verify.mjs survey --motion                 # the motion checks only
node verify.mjs survey --motion --before <dir>  # and compare with old shots
node film.mjs report plotted                    # the arrival, 8 frames
node film.mjs report plotted --at chart --n 2   # the second chart
```

A direction can name marks in `MARKS` of `verify.mjs`. The motion checks then
run the report again with those marks, and the story checks run the story
again with them. Survey names `marker overprint`. Both runs fail on a
page whose shared part of a pair has no fill, or does not follow its two bars.

`film.mjs <page> <level>` takes `--at arrive|chart|route|tabs|unfold|dispatch|scrub|table`,
`--theme`, `--width`, `--n` (which chart or route) and `--direction`. It writes
`../evidence/motion-<page>-<level>-<at>.webp`.

## Story

A story tells a result step by step. A figure stays in place while short
paragraphs move past it, and each paragraph changes the figure. The scroll of
the reader drives it. `story.css` is in the pieces layer. `story.js` runs
after `motion.js`, only on a page that holds a story.

### Author contract

A page author writes HTML only. `content/story.html` is the sample.

```html
<section class="section story">
  <div class="section-head"><h2>The line</h2></div>
  <div class="scene">
    <figure class="figure scene-figure">claim, chart table, source</figure>
    <ol class="scene-steps">
      <li data-upto="W47" data-without="target note"><p>...</p></li>
      <li><p>The number is <em>1.4</em>.</p></li>
    </ol>
  </div>
</section>
```

A step takes parts away from the figure or puts one row in focus. A step with
no attribute shows the whole figure. End a scene with such a step where you
can. One scene has one chart. `<em>` marks a key number: keep it to a few
words, because it does not wrap when the marker is on.

| Attribute on a step | Meaning | Charts |
| --- | --- | --- |
| `data-upto="<row>"` | The rows up to this one show. The parts of later rows, such as the note and the last value, wait too | all |
| `data-series="<series>"` | Only this series shows, by its column head | `line`, `paired` |
| `data-focus="<row>"` | This row stays strong and shows its value. The other marks go to 35% and hide their values | all |
| `data-without="target note"` | The target line with its label, or the note with its leader, is absent | `line` |

A focus prints the value that the chart does not print, such as last week
beside this week. It prints none if a label stands in that place, so write the
number in the text of the step.

### Where it runs

| Window | Form |
| --- | --- |
| Under 1000 px wide | The claim and the chart hold at the top, in 44% of the height at most. The source closes the scene, after the steps |
| 1000 px and more | Steps at the left, the whole figure at the right, 15% from the top |
| Under 480 px high, `data-embedded` on the root, print, no script | A plain document: each figure is whole and stands above its steps |

The reading line is 40% down the room under the figure, or 45% down the window
beside a figure. The last step whose top passed it is the current one. Above
the first step no step is current, and the figure has the state of the first
step.

### Hooks

| Hook | Set by | Meaning |
| --- | --- | --- |
| `.story[data-live]` | `story.js` | The figures hold and change |
| `li[data-state="done, now or next"]` | `story.js` | The route. The current step also has `aria-current="step"` |
| `.scene-pin` | `story.js` | Wraps the claim and the chart. Its ground covers the text that passes |
| `--story-h`, `--story-pin` | `story.js` | The height of the window and of the pinned part, in px. The kit uses no viewport-height unit, because an inline host rejects it |
| `--chart-height`, `--chart-row-size`, `--chart-bar-size` | `story.js`, on `.scene` | The size of the chart. `--chart-row-size` is new: the height of one row of an `hbars` chart |
| `[data-off]`, `[data-mute]`, `[data-dim]` on a mark or label | `story.js` | Absent, value hidden, out of focus. The part that a pair shares, `.bar[data-role="both"]`, is absent unless both bars of its row show |
| `[data-partial]` on a chart | `story.js` | The step holds parts of the figure back |
| `[data-reach]`, `--reach` on a leader | `story.js` | The value under the leader is hidden, so the leader goes down to the bar |
| `--s`, `--i` | `story.js` | The place of a part along the line, 0 to 1, and the place of a bar, from 0 |
| `--story-pen`, `--story-grow`, `--story-on` | `story.css` | The three registered numbers that move |
| `--e-bar` | a direction | The curve of a bar. `lively` sets it to `--e-spring` |

The steps count through all scenes with the counter `scene-step`. A direction
draws the number in `.scene-steps > li::before` and the route in `::after`.

### Motion

Each part has one state, and CSS transitions go to it. A fast scroll changes
the goal of a move that runs. It adds no second move.

| Change | Move |
| --- | --- |
| Line | The pen goes along the line in 450 ms, forward or back. A point, the note and the last value come and go as the pen passes |
| Target | The line draws from the left in 450 ms, its label fades in `--m-fast` |
| Bars | Grow or fall from the baseline in 340 ms, 15 ms after the bar before. A value shows when its bar has 80% of its length |
| Focus | The other marks dim and their values fade in `--m-fast` |

The pen has a near constant speed, as in the Plot move. On a line, a step with
`data-upto` prints the value of that row at the end of the pen, for that step
only.

A chart has `[data-partial]` while a step holds parts back. Scrub is off for
that time, so a reader gets values from the whole figure only.

Without a level, at `still` and with reduced motion each state is a cut.
`motion.js` does not draw a chart in a story on arrival. `chart.redraw()` in
`pieces.js` draws a chart again at its new size.

### Verify and film

```sh
node verify.mjs survey --story                  # the story checks only
node film.mjs story plotted --at step --n 4     # the change into step 4
node film.mjs story plotted --at scene          # from scene 1 to scene 2
node film.mjs story plotted --at steps          # each step at rest
```

`--marks "marker overprint"` films the page with these marks.

### Known limits

- `data-upto` on a paired chart also hides a series label that stands over a
  later row. Put the labels on early rows, or use `data-series`.
- On a phone the route stops at the source line of a scene and starts again
  at the next scene. On a desktop it runs through.
- In a window 620 px high the first screen cuts the first figure.
- The checks ran in headless Chromium only. If a browser does not register
  the three numbers of `story.css`, each state is a cut.

## Sheet

A work row grows into a sheet of its own, and the sheet closes back into the
row. On a phone the sheet fills the window. From 760 px it stands at the right,
560 px wide, and the dimmed list stays in view beside it. `sheet.css` is in the
pieces layer. `sheet.js` runs last, only on a page that holds `.rows`. The two
files have about 17 kB together.

### Author contract

There is no new markup. A page author writes the same row as before:

```html
<li class="row" data-id="...">
  <details>
    <summary>state, row id, row title, row facts, chevron</summary>
    <div class="row-body">spec list, actions</div>
  </details>
</li>
```

Set `data-rows="sheet"` on the root. Without it the row folds open in place.
The piece needs these parts:

| Part | Use in the sheet |
| --- | --- |
| `.state`, `.row-id`, `.row-title`, `.row-facts` in the `summary` | The head. A copy follows the row while the sheet is open |
| `.row-body` | The facts and the actions. The script moves the element itself, so each listener and each receipt works as before. The close puts it back |
| `data-name` on each tab panel of the board | The route and the "Back to" words. A stop takes the first word of the name, or `data-stop` if the panel has it. The panels in their order are the stops |

### Behaviour

| Input | Result |
| --- | --- |
| Tap, click, Enter or Space on a row | The sheet opens. It is a modal `dialog` with the title of the row as its name |
| Back control, Escape, a click on the dimmed list | It closes. The focus goes back to the row |
| Drag down on the bar, on a phone | The sheet follows the finger. It closes after 30% of the window height, or at more than 0.5 px per ms |
| Tab | Goes round in the sheet |
| Arrow keys, Page Up, Page Down, Home, End | Scroll the sheet |
| An action | The dispatch line and the receipt come in the band at the lower edge. The sheet stays open |

One sheet is open at a time. The keys that a reader presses in it do not reach
the board or the host of the page.

### Where it is off

The row folds as before without the attribute, without a script, in print, and
with `data-embedded` on the root. An embedded specimen is as tall as its
content. It has no window of its own, so a sheet that fills the window has no
place there. In a real host the sheet is a surface of that host.

### Hooks

| Hook | Set by | Meaning |
| --- | --- | --- |
| `aria-haspopup="dialog"` on `summary` | `sheet.js` | The piece is on |
| `.sheet` | `sheet.js` | The dialog, in its own `li.row` |
| `.sheet-dim` | `sheet.js` | The plain dim over the list, in `body` |
| `.sheet-bar`, `.sheet-back`, `.sheet-grip` | `sheet.js` | The bar with the back control, the row id and, on a phone, the grip |
| `.sheet-view` | `sheet.js` | The part that scrolls |
| `.sheet-head`, `.sheet-title` | `sheet.js` | State, title and facts |
| `.sheet-route > li[data-state="done, now or next"]`, `.sheet-stop` | `sheet.js` | The route. The current stop also has `aria-current="step"`. The counter `stop` gives the number |
| `.sheet-body` | `sheet.js` | Holds the `.row-body` of the row |
| `.sheet-frame` | `sheet.js` | An empty layer over the sheet. Draw a border or a frame here, because it fades: a border on `.sheet` shows as a step at the end of a move |
| `.sheet-ghost` | `sheet.js` | A copy of the row on a band of paper. It is in the page only during a move |
| `.sheet-edge` | `sheet.js` | Two lines that go with the upper and the lower edge of the sheet while it grows. They are in the page only during a move |
| `--m-sheet`, `--m-sheet-back` | `sheet.css` | The time of the open and of the close |

Survey block 6 draws the double neatline, the letter of the sheet in the bar and
the dashed route.

### Motion

| Move | Time | What moves |
| --- | --- | --- |
| Open | 240 ms, `--e-out` | A clip grows from the row to the place of the sheet. The text of the sheet stands still and fades in early, from 5% to 35% of the time. The copy of the row goes up to the head of the sheet. There, from 45% to 70% of the time, its words give way to the words of the head. From 760 px the sheet stands beside the row, so the copy stays in its place and fades in the first quarter |
| Close | 200 ms, `--e-out` | The copy of the row comes back in the first tenth of the time and goes down to its row. The clip closes on the row and takes the text of the sheet away. In the last 15% the sheet dissolves into the row |
| Let go of a short drag | 240 ms, `--e-out` | The sheet goes back up |

At `lively` the times are 320 ms and 240 ms, with the same curve. All moves use
only `transform`, `opacity` and `clip-path`. An input turns a move round from
where it is. At `still`, without a level and with reduced motion each change is
a cut. `Motion.rate()` slows these moves too.

`.sheet` keeps `will-change: transform`. Without it a browser can smooth text in
one way in the move and in another way at rest, and the text jumps at the end.

### Verify and film

```sh
node verify.mjs survey --sheet     # the sheet checks only
node verify.mjs survey --prove     # break the piece 35 times: each check must see it
node film.mjs --sheet open         # also close and drag
node film.mjs --sheet open --theme dark
node film.mjs --sheet open --width 1360
```

### Known limits

- The sheet has no address and no entry in the history. The Back button of
  a browser can leave the page. The explorer keeps its own state in the hash. A real
  page needs an address for each item.
- A phone sheet has one place. There is no half height.
- The sheet stands in its row. No part of the mock hides or moves a row while
  its sheet is open. A real page with live rows must close the sheet then, or
  keep it with its item.
- The row and the head of the sheet have different fonts. Their words change
  over in about 60 ms, when the copy of the row is at the head. For that time
  a reader sees both.
- The checks ran in headless Chromium only.

## Charts on a phone

The page `content/charts.html` shows each chart form of the house at 390 px. A
page author writes a table and attributes, with no script and no style. The
text above the table is `figcaption.claim`, and the text under it is
`p.source`.

### Author contract

| Form | Markup | What it draws |
| --- | --- | --- |
| Line | `data-chart="line"` | One line, or two with `data-label` on each head. `data-target`, `data-target-label`, `data-note-at` and `data-note` add a target and a note |
| Line with a range | and `data-range="Low High"`, the names of two columns | One band in the tint of the focal hue, under the line. The two columns are not series: they have no label and no point |
| Columns | `data-chart="bars"`, with `data-focal-at="Wed"` for one focal column | The other columns are ink |
| Pairs | `data-chart="paired"` with `data-focal` | Two series. `data-label` on a head gives the label, which stands on a leader over one bar of its series |
| Ranked bars | `data-chart="hbars"` with `data-focal` | The author puts the rows in order |
| Small multiples | `data-chart="multiples"` with `data-focal` | One panel for each column, all on one scale from zero. Each head has the name and the last value. A tint fills the place from the line down to zero. Two panels a row on a phone, and more from 150 px each. One line gives the scale, and it takes a free place in the last row if there is one |
| Unit plot | `data-chart="units"` with `data-list` and `data-hint` | One square for each item of a list, column by column in the order of the list. See "Unit plot" |
| Meter | `div.meter[data-value][data-max]` | `data-words="in use, free"` gives the two words of its answer |
| Table with bars | `table.table[data-bars]`, `th[data-bar]`, `tr[data-focal]` | A number and its bar in one cell |
| Sort | `data-sort` on that table | Each head is a button. The first press puts the largest number first, or A to Z. The second press reverses |

`data-unit` gives the unit. A cell that is not a number, such as `no data`, is a
gap: the line and its range stop there and start again after it. The words of
the cell stand in the gap, if they fit between the two points. Write the rows of
a table in the order in which the first reader wants them.

### Touch

Touch needs a motion level: `still` or higher. The sort needs none.

| Form | Finger | Keys | Answer |
| --- | --- | --- | --- |
| Line, columns, pairs | A tap or a sideways drag | Left, Right, Home, End | Each series at that place, clear of the numbers of the value axis |
| Line with a range | The same | The same | "median 5 · range 2 to 8", or the text of the cell at a gap |
| Ranked bars | A tap on a row | Up, Down, Home, End | The name and the value, over the top edge of the frame |
| Small multiples | A tap or a sideways drag in a panel | Left, Right, Home, End | One line in every panel. The category is over the top edge, and each head has its value there |
| Unit plot | A tap or a sideways drag. The nearest square answers. In a grid that scrolls a drag moves the grid, and only a tap answers | Left and Right by one column, Up and Down by one square, Home, End. Enter follows the link | Under the grid, in a place of fixed height: the state, the key, the days, the title on two lines at most, a link, and the linked items. A tap or a click holds it. See "Peek, hold and release" |
| Meter | A tap | Left, Right | "22 in use · 8 free" |
| Table with bars | A tap on a head | Enter, Space | The rows slide in 200 ms, and cut at `still`. `aria-sort` and a live region give the order |

A vertical drag scrolls the page. Escape or a tap outside ends an answer. A live
region says each one. An answer stays 4 px or more inside the window, also if
an edge of the window cuts its plot. Tab puts a plot 36 px or more from each
edge of the window.

### Unit plot

A unit plot answers two questions that bars cannot: where in the order the states
lie, and which item is where. The table has the count of each state, and a list
has the items.

```html
<figure class="figure">
  <figcaption class="claim"><b>73%</b> 993 shipped of 1367 issues</figcaption>
  <table class="table" data-chart="units" data-list="issues" data-hint="Touch a square to read its issue and see its links.">
    <caption>Issues by state</caption>
    <thead><tr><th scope="col">State</th><th scope="col" class="num">Issues</th></tr></thead>
    <tbody><tr data-state="running"><th scope="row">Working</th><td class="num">24</td></tr> ... </tbody>
  </table>
  <p class="source">One square for each issue, oldest first, newest on the right.</p>
  <details class="units">
    <summary><span>1367 issues</span><span class="chev" aria-hidden="true"></span></summary>
    <ol id="issues">
      <li class="unit-mark" data-state="shipped" data-links="HOME-7 HOME-12"><a href="...">HOME-2</a> <b>Shipped</b> <span>title</span> <small>opened 14 Nov</small> <small>merged 14 Nov</small></li>
      ...
    </ol>
  </details>
</figure>
```

- `data-list` is the `id` of the list. `data-hint` is the text in the place of the
  answer before a touch. `data-state` joins a row and its items.
- `data-links` on an item names other items of the same list, with a space
  between two. A name is the text of the `a` of that item. The piece reads a link in both
  directions, so write each link once. It ignores a name that is not in the list.
- The rows of the table give the names and the order of the key. A press on an
  entry fades the other states, and a second press ends that.
- Without script the reader gets the table and the fold. A line of the fold does
  not say its links in words. Print shows the grid, without the place of the
  answer and without a thread. A grid that scrolls takes the width of the
  sheet in print, whole, without its row.
- A line of the list has the mark and the name of its state, so the list says
  what the grid says. `class="unit-mark"` draws the mark.
- The list scrolls in its own box of 420 px at most, so an open fold stays
  short. A line is 44 px high or more, and its link takes the whole line.
- The grid never gets higher than `--chart-units-height`, and a square never gets
  smaller than 6 px. The gap is 1 px. The piece has two forms for that, below.
- The grid is one path for each state. The piece finds the square under a finger
  with arithmetic.

#### The bound

```mermaid
flowchart LR
  L[A list] --> Q{Fits at a pitch of 7 to 11 px?}
  Q -->|yes| F[Whole: the largest pitch that fits]
  Q -->|no| S[Scrolls: 7 px, all rows that fit, all columns]
```

| Window | Default: items that fit | Dense: items that fit | The 1,367 issues of `real-grid` |
| --- | --- | --- | --- |
| 390 px | 1,850 | 900 | Whole at 8 px. Dense: scrolls, 881 in view |
| 360 px | 1,665 | 810 | Whole at 7 px. Dense: scrolls, 809 in view |
| 1360 px | 2,880 | 2,880 | Whole at 10 px in both |

A grid that scrolls:

- opens at the newest end, and stays there if the window gets another width. The
  view is a whole number of columns wide. It has no scroll bar and no cue: the
  row under it says where the reader is.
- names the first and the last column that show whole. Older and Newer move it by
  one view less one column. A button is off at its end. The words are the
  script's own.
- leaves the sideways drag to the browser. A tap within 80 ms of a scroll stops
  the scroll and does not answer.
- follows the keys, so the current square stays in view with its ring. A tap
  on a square at an edge of the view moves the grid by 6 px at most, for the
  same reason.
- costs no script for each square while it moves. The number of nodes does not
  change with the list.

#### Peek, hold and release

```mermaid
stateDiagram-v2
  Rest --> Peek: a mouse over a square, or a finger that slides
  Peek --> Rest: the mouse leaves the plot
  Rest --> Hold: a click, a tap or an arrow key
  Peek --> Hold: a click, or the finger lifts
  Hold --> Hold: another square, or a button of the row
  Hold --> Rest: release
```

| State | The ring | The answer | The other squares |
| --- | --- | --- | --- |
| Rest | None | The hint | At full strength |
| Peek | One line of 2 px | The item and its links | At full strength |
| Hold | A line of 2 px and a line of 1 px, as the frames of Survey | The same, with a cross to release | 30% of their colour, if the item has a link |

- In a hold a mouse that moves changes nothing, so the reader can go to the link.
- Four things release: the held square again, Escape, a press outside the chart
  and the cross. The cross is a button of 44 px with the name "Clear the
  selection". After a press on it the focus is on the plot.
- The ring and the answer change in the task of the press, at every level.
- The place of the answer has one height for the hint and for each item, with
  and without links. The page under it does not move.

#### The thread

The thread of an item is the item, its linked items and a straight line of 1 px
to each. Time goes from left to right, so an older item is to the left.

- A linked square has a ring of 1 px and keeps its full colour, also when a
  press on the key fades its state. A line ends at the edges of its two rings.
- The plot draws the 12 links that are nearest in the list. If an item has more,
  the answer says "12 of 40 linked".
- The row under the answer has the same items as buttons, in the order of the
  list. The square with a ring is the item itself. A press on a button holds that
  item and moves the focus to the plot. The row is one line. It scrolls sideways if it is
  too long, and it opens with the item itself in the middle.
- In a grid that scrolls, a line to a square out of view ends at the edge of the
  view. A hold does not scroll the grid. A press on a button of the row does.
- The live region gives the count: "3 linked issues". The words are the script's
  own.

| Change | `still` | `quiet` | `plotted`, `lively` |
| --- | --- | --- | --- |
| Peek | Cut | Cut | Cut |
| The lines of a hold | Cut | Fade in, 120 ms | Each line draws from the held square, 240 ms |
| The other squares, and a release | Cut | 120 ms | 120 ms |

#### The answer in sight

A tap, a click, the end of a slide or a key can change the answer when its place is not
whole in the window. The page then scrolls by the smallest amount that shows it.
It scrolls smoothly from `quiet` on, and cuts at `still` and with reduced motion.
It never moves in a peek or under a finger, and a finger on the page stops it. In a frame only
the document of the frame moves.

#### Marks

A full square reached its next stage, and a hollow one did not. The hue says if
the work is open. `--line` is the grey: gate G2 holds it at 3:1 or more on the
ground in each direction. The `--context` of the Survey charts has 2.83:1 in
light.

| State | Form | `data-units` absent | `data-units="open"` |
| --- | --- | --- | --- |
| `shipped`, `merged` | Full | `--focal` | `--line` |
| `stopped`, `failed` | Hollow | `--line` | `--line` |
| `review` | Full | `--comparison` | `--focal` |
| Each other state | Hollow | `--comparison` | `--focal` |

At `plotted` and `lively` one clip draws the grid from the oldest square to the
newest in 700 ms. In a grid that scrolls it draws the part in view.

### Density

`data-density="dense"` on the root sets the switches of `pieces.css`. A
direction can add its own gaps, as Survey does.

| At 390 px | Report | Dense |
| --- | --- | --- |
| Line, columns, pairs | 230 px | 150 px |
| Ranked bar | 38 px a row | 28 px a row |
| Panel of small multiples | 72 px | 44 px |
| Values of a line and of columns | Every value that fits | Key values |
| Values of a pair | Key values | Key values |
| Values of a ranked bar | Each value | Each value |

No text goes under its floor: 12 px for a tick and 14 px for the rest.

### Survey

Block 7 of `directions/survey.css` holds the rules of the page. The contrast
goes down from the focal data to the target, the context and the value lines.
The block sets `--context` for the ink marks, `--range-tint` for the band and
`--range-ink` for the tint of an ink panel. It applies to `data-page="charts"` and
to the real pages.

### Verify and film

```sh
node verify.mjs survey --charts         # the chart sheet, and 2 contact sheets
node verify.mjs survey --prove-charts   # plant 43 faults: each check must see its own
node film.mjs charts plotted --at chart --n 6                         # the panels draw
node film.mjs charts plotted --at table                               # the bars grow, a sort runs
node film.mjs charts plotted --at scrub --n 3 --rows "3 4 5 6 7 10"   # over the gap
node film.mjs charts plotted --at scrub --n 6 --rows "1 2 3 4 5"      # in the panels
```

### Known limits

- The value axis of a line can start above zero. Columns, bars, panels and
  table bars start at zero.
- A panel shares its scale with the others, so a small series is almost flat.
- A pair of columns prints no value of its comparison series. A touch gives it.
- A square of a unit plot is 6 or 7 px on a phone, smaller than a finger. The ring
  and the answer say which one it is. A slide corrects it, or a second tap if
  the grid scrolls.
- Two linked squares that are neighbours have no line between them, because
  their rings touch.
- A long row of linked items has no mark for the part that is out of view. A
  button that is cut at the edge shows that the row goes on.
- In dark the edge of a hollow square almost goes when a hold fades the grid.
- Without script the links of a unit plot are not in the page as text.
- The last column of a unit plot can end before the edge of its frame, because a
  pitch is a whole number: 60 px of 1,120 stay free in a wide window.
- The words of a gap do not print if they are wider than the gap.
- A chart that answers a touch takes a sideways drag. A sideways scroll of the
  page cannot start on it.
- The checks ran in headless Chromium only.

## Real pages

Round six takes three pages that people use today and builds each one again with
these pieces and the same facts: `real-runbook`, `real-story` and `real-work` in
`content/`. The explorer shows a picture of today's page beside each one. Round
seven adds `real-grid`: `real-story` with a unit plot in place of the bar and the
ranked bars of its first part.

```mermaid
flowchart LR
  L[Live page] -->|capture.mjs| P[Picture in evidence/]
  L -->|capture.mjs| S[content/real-snapshot.json]
  L -->|capture.mjs| U[content/real-units.json]
  S -->|real.mjs| C[content/real-*.html]
  U -->|real.mjs| C
  P -->|build.mjs| R[Round file]
  C -->|build.mjs| R
  S -->|verify.mjs --real| V[Same facts]
  C --> V
```

### Author contract

`real.mjs` writes the four pages from the snapshot and the units file. Change a page there and
run it again.

```sh
node real.mjs               # the four pages
node real.mjs real-story    # one page
```

- Each number, title, label and sentence comes from `real-snapshot.json` or
  `real-units.json`. Copy a
  text letter by letter. An em-dash becomes a comma or a colon.
- Leave out a part that today's page does not have, such as a target.
- The names of parts and controls are the page's own words. The list is
  `OWN_WORDS` in `verify.mjs`: "Issues by state", "Check", "Grant", "Window",
  "Search by key or title", "Touch a square to read its issue and see its links."
  and some more. "Older" and "Newer" are words of the unit plot. None of them holds a number.
- A row title prints in full. Put `<wbr>` after a slash or an underscore of a long
  path, so that a line ends there and not in a word.
- Write each tab panel without `hidden`. The script hides the other panels, and
  a reader without script gets them all.

### Parts for real text

Each part works in every direction.

| Part | Effect |
| --- | --- |
| `data-label` on a head of `data-chart="line"` with two series | The label at the end of that line. Without it the second line has no name. Two labels that would touch move apart |
| More than 20 rows in a line | Only the last value has a point |
| `data-state="stopped"` | A cross in the second ink. The work ended, and nothing failed |
| `dl.spec.over` | The name stands over a long value. A value can hold a list |
| `h3` in `.row-body` | A head between two parts of a sheet |
| `.tabs.tall` | On a phone the count stands under the name, so four tabs fit in 390 px |
| `data-stop` on a tab panel | The name of the panel on the route of the sheet. Empty: the state is no stage of the work, and its sheet has no route |
| `[data-filter-project]`, `[data-filter-text]`, `[data-filter-needs]` | Each filter is optional |
| A row in `.split` | It keeps its phone form and one column of facts on a wide window |
| `a` in a text, and `code` outside `pre` | A link is ink with an underline. Code has the mono family at 0.86 of the text |

Block 8 of `directions/survey.css` has what Survey adds: a meter bar in the
focal colour, an upright step where the step has no title, and a target line
that stays lighter than the focal line in Eosine.

### Pictures in a round

A round file can name `pictures`: for each page a list of `file` (in
`../evidence/`), `line` and `alt`. A variant with `"picture": true` shows them in
place of the page, each under its line. `build.mjs` embeds a picture once. A
change of state then starts at the top of the page, because a picture and a page
have no place in common. `round.content` replaces the words about the content in
the sheet of facts.

A variant can show another content page in the place of a page of the round:
`"pages": {"real-story": "real-grid"}`. The page needs its line in `pageAttrs`. A change of state then also
starts at the top. The page before it stays on screen until the new page is
ready. It can still move then, as after a flick, and its place does not count.
A round with one page has no view of all pages and no row of
page tabs.

### Capture

```sh
node capture.mjs --runbook http://127.0.0.1:PORT/ --issue HOME-1244
```

It opens `/factory`, `/factory/work` and one issue page of `https://jomcgi.dev` one
after the other, with GET, at 390 by 844 and 2x, light and with reduced motion.
It waits until the page says that all records are there. It writes the four pictures and
`real-snapshot.json` in one run. `--runbook` is the address of a runbook server on
this machine that has test values. The same run writes `real-units.json`: the key,
the state, the title, the day it opened, the day it merged and the keys that it
names, for each issue in the order of the grid of `/factory`. An issue names
another one if the key stands in its title or in its description. Nothing else
of a description goes into the file. The program takes a row out of the picture and
the facts if its title holds a marker that this repository must not have, and
the snapshot has the count. `--profile <dir>` keeps the browser cache between two
runs. No other script uses the network for these pages.

```sh
node capture.mjs --units-from <dir>    # real-units.json from a kept capture, with no network
```

The directory has `data.json`, each record that the page fetched by its path, and
`story.html`, the DOM of the loaded page. A title with a marker is empty in
`real-units.json`, its key and its state stay, and `emptyTitles` has the count.
It is 5 of 1,367 now: three name a cluster node, and two a scratch path of a
machine.

### Verify and film

```sh
node verify.mjs survey --real                  # the four pages and the two rounds, and 7 pictures
node verify.mjs survey --real --only 'long'    # only the states whose line has this pattern
node verify.mjs survey --real --only 'units, (hold|thread|forty)'   # only the hold and the thread
node verify.mjs survey --real --only 'thread sheet'                 # only survey-grid-thread.webp
node verify.mjs survey --real --before <dir>   # and compare the grid that fits with old shots
node verify.mjs survey --prove-real            # plant 107 faults: each check must see its own
node verify.mjs survey --prove-real --only 'proof (9|10|11)'   # only the faults of the unit plot
node verify.mjs survey --prove-real --only 'proof 11'          # only the hold and the thread
node film.mjs real-work --sheet open --row HOME-1244
node film.mjs real-grid --at draw              # the unit plot draws
node film.mjs real-grid --at drag              # a finger reads it. --units open for state C
node film.mjs real-grid quiet --at pan         # state D: a pull to the oldest end, then Newer
node film.mjs real-grid quiet --at nudge       # state D: a tap brings its answer into the window
node film.mjs real-grid --at thread            # a hold, its lines, a press in the row, a release
```

The checks of `--charts` and `--sheet` take a page and its attributes. The rules
that belong to the chart sheet only are its count of figures, the length of a claim and the word
"Source:". A real page keeps the words of today. The unit plot has its own checks
of count, order, geometry, marks, touch, keys, key, hold, links, motion and
fallbacks. The
checks of the bound clone items of the list in the browser, up to 20,000. No file
holds an issue that is not real.

With 20,000 items on a CPU four times slower, the kit had two `:has()` rules
that searched the whole page: one on the body, for the room of the action bar,
and one on the root, for the pinned Sync line. The longest task of the load
then took 2.9 s, and a pointer that crossed the grid gave tasks of about 80 ms.
With one of the two rules the load took 1.9 s and the tasks 52 to 57 ms. With
none the load takes 0.7 to 0.8 s, and no task takes more than 50 ms while the
grid moves. Rule 6 comes from that.

### Known limits

- The pages are a copy of one moment. They do not load data.
- A commit hash of 40 letters breaks over two lines on a phone. The check for
  long text lets a hash break and nothing else. It reads the page at rest, and
  the part of a text that a box cuts or scrolls away lies over nothing.
- A value line stands on a whole pixel. A point lower than 11 px has the check
  of 1 px and no lie factor, because half a pixel is 5% of its height.
- `/factory/work` has no record on the live site. The two lists of `/factory`
  are today's work list.
- The rows of `real-work` are 33 of 1,367. The search finds only these rows.
- The fold of `real-grid` has 1,367 lines, and the page has 429 kB of HTML. The
  bound holds for the grid only: the HTML gets longer with the list.
- In print a grid that scrolls has no keys at its two ends. A list of 20,000
  items prints with very small squares.
- An item stays held if the reader then moves the grid, so its square can be out
  of view.
- In Flight Deck at 360 px the two keys of the row almost touch.
- Only HOME-1244 has its issue page. The sheet of each other row holds the facts
  of the list and is almost empty.
- A line puts its rows at equal steps. A day that the data does not have takes
  no space, and the burn-up of `real-story` has no 23 and no 27 November.
- A row with an open sheet has no address of its own.
- The checks ran in headless Chromium only.

## Data states

What a part shows while its data loads, when there is none, when it is late and
when it fails. The page author writes the frame and the sentences. The host
gives the state, and the kit shows it.

```mermaid
stateDiagram-v2
  [*] --> loading
  loading --> fresh: data
  loading --> empty: no item
  loading --> failed: an error, or 10 s
  failed --> loading: Try again
  fresh --> late: older than data-fresh
  late --> fresh: new data
```

### Author contract

| Attribute | On | Meaning |
| --- | --- | --- |
| `data-part="name"` | any container | The container shows this part of the data. More containers can have one name: they change together, and the first one with a line for it has the state place |
| `data-fresh="PT2M"` | the same container, or a `time` | How long the data stays fresh: a number of minutes (`PT2M`), hours (`PT1H`) or days (`P7D`) |
| `data-load` | the same container | `loading`, `empty`, `late` or `failed`. The kit sets it from the host. No attribute means fresh data. In a page with no host the author writes `empty` or `failed` |
| `p.why` | in the container, or in each tab panel | The sentence for no data: what is not there and why. It shows only when the part is empty. The kit puts the sentence of a chart in the frame of the chart |

```html
<figure class="figure" data-part="trend" data-fresh="PT15M">
  <figcaption class="claim">...</figcaption>
  <table class="table" data-chart="line">...</table>
  <p class="why">No slot was in use in the last hour.</p>
  <p class="source">...</p>
</figure>
```

Zero is a value: write 0. A number that does not exist is the word "none". Bind
a list and the counts of its tabs as one part.

### The state place and the words

Each part has one `span.state.load`. The kit adds it to a line that the piece
has, so no state adds a line or moves one. The room for its words is always there:
a long source line can wrap one line sooner than on a page with no parts.

| Piece | Where the state place stands |
| --- | --- |
| Board (tabs and rows) | At the right end of the line of `.readout` |
| Meter, with the stats of the same part | At the right end of `.meter-label` |
| Figure: chart, table, flow | At the right end of `.source` |
| Action log | At the right end of `.log-title` |
| A part with only a section head | Over the line of the head, at its right end |
| A part with none of these | Its first line |

| State | Mark | Words | In the body |
| --- | --- | --- | --- |
| `loading` | the ring of Syncing, ink, with a pulse | "Loading", after 400 ms | the frame |
| `empty` | none | none | the sentence of `p.why`, in the frame of a chart or in place of a list |
| `late` | triangle, `warn` | the age | the data, unchanged |
| `failed` | cross, `bad` | "Did not load", then "Did not load, 2 tries" | `div.fail`: the cause of the host and a button "Try again" |

The age is "<1 min old", "12 min old" up to 59 min, "3 h old" up to 47 h, then
"12 days old". Assistive technology also gets the time: "12 min old, last update
09:08". A state is a polite status. An age that only grows is not said again.

A loading part has `aria-busy`. The name of "Try again" has the name of its part.
A press moves the focus to the part, because the button goes.

### The frames

`--data` is the opacity of all that is data and `--held` its visibility. Both
come from the container, so the frame stands: the plot border and the baseline of
a chart, the cells of a meter, each label, the head row of a table.

| Part | While it loads | When it is empty | When it failed |
| --- | --- | --- | --- |
| Stats, counts of tabs | a ruled blank of two digits | never: zero is a value | the ruled blank, and the message over the stats |
| Meter | open cells, and its label line is blank | never: zero is a value | the message over the cells |
| Chart | border and baseline. The claim keeps its lines and shows no text | border, with the sentence in it. The claim keeps its lines | border, with the message in it. The claim keeps its lines |
| Rows, table, log | ruled rows, two in the log | closes to the sentence | closes to the message |
| Flow and each other piece | its place, blank | closes to the sentence | closes to the message |

A chart has one height in each state, so what stands under it never moves. A
list has the height of its rows.

The frame of a list has the rows of the HTML. A host that sends the page before
its data must write the claim, or an empty claim of the right number of lines,
and as many `li.row` as a panel shows first.

### The connection

The Sync line says "Offline", "since 09:08", and the changes that wait. While the
connection is off, `[data-pin]` stands on `section.live` when its head is over the
window, and the line is fixed at the top edge, 40 px high. `pieces.js` then sets
`data-pinned` on the root, and `scroll-padding-top` of 48 px keeps a control that
gets the focus clear of the line. Each part shows its
age in ink with no mark. Only a part that was late before the loss keeps its
triangle. When the connection is back, the line says "Sending" and then "Live"
at the top edge. It goes back to its place 2 s after its last news.

### Settle

Settle is the move from loading to data. `pieces.js` sends `pieces:load` on the
container with `[before, after]` in `detail`, just before it changes the page.

| Move | Still | Quiet | Plotted, Lively |
| --- | --- | --- | --- |
| Loading to data | a cut | a fade of 200 ms | the draw of the piece, and the fade for its text |
| Loading to empty | a cut | a list closes in 200 ms. The sentence of a chart comes as the message of a failure does | as Quiet |
| Loading to failed | a cut | Swap | as Quiet |
| Try again | the same frame | the same frame | the same frame |
| To late and back | a cut | Wash on the words. A value that changed washes | as Quiet |

A chart out of view draws when the reader gets to it, as on any page.

### A page with no host

- `<time datetime="2026-12-22T08:00Z" data-fresh="P7D">` gets its age after it,
  from one day on. After seven days the age has the triangle. Put it in the hero
  and in the Foot. Without script the date stands alone.
- A part that the author could not fill: `data-load="failed"`, then
  `<p class="state" data-state="failed">No data</p>` and the cause in `p.why`.
- A part with nothing in it: `data-load="empty"` and a `p.why` that names what was
  looked for and the period.
- A missing value in a series: a cell with "no data". The line has a gap and a
  label.

### The seam and the sample host

`host.parts` has three calls. `get(name)` gives `{ status, at, cause, tries,
write }`: the status is `loading`, `ready` or `failed`, `at` is the time of the
data in ms, `cause` the words of a failure, and `write()` puts new data in the page.
`subscribe(fn)` calls `fn(name)` after a change. `reload(name)` starts a new load
in the same task. `host.now()` is the clock, and `host.connection.since` the time
of a loss. `LocalHost` gives each part as ready, so a page with no host shows no
state.

`cases.js` is the host of the sample pages, and `cases.json` holds its data. The
build puts both before `pieces.js` on a page that has cases, and nothing of them is
in the kit. A page takes a case from `data-case` on the root or from `?case=`.
`Motion.replay()` starts the case again.

| In `cases.json` | Meaning |
| --- | --- |
| `clock` | The time at the start. It then runs on |
| `parts` | One list of steps for each part: `after` (ms), `fail` (the cause), `none`, `at` (the time of the data), `late` (it stays late when the connection is back). A press takes the next step |
| `off` | The time of a lost connection |
| `html`, `data` | The values of a case, by selector |

A part with no `at` gets the same data again each minute, so it stays fresh.
`?now=` sets another time, and `?speed=` makes the loads faster.

### Verify and film

```sh
node verify.mjs survey --states                  # the three pages and round eight, and 3 pictures
node verify.mjs survey --states --only 'offline' # only the states whose line has this pattern
node verify.mjs survey --prove-states            # plant 41 faults: each check must see its own
node film.mjs --state load                       # the console fills, at the quiet level
node film.mjs states-report plotted --state load # the report fills, and its chart draws
node film.mjs --state retry                      # a press on Try again
node film.mjs --state offline                    # the line at the top edge, then live again
```

`clockwork.mjs` gives a page a clock that the check turns: a timer and a move
stand where the clock says, so a picture at 600 ms is the same on each machine.
The check of long tasks uses the clock of the device.

### Known limits

- An empty list closes to its sentence, so what stands under it moves up.
- The kit holds back data that is in the HTML. A host that writes new rows does
  it in `write()`.
- Only Survey has the ruled blank and the ruled rows. In the other nine
  directions a part that loads has its frame and no more.
- No sample page has a value that changes, so the wash of a changed value has no
  picture.
- The checks ran in headless Chromium only.
