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
| `data-page` | `report`, `explainer`, `decision`, `console` |
| `data-theme` | `light`, `dark`, or absent (follows the system) |
| `data-colourway` | `jasper`, `peach`, `russet`, `eosine`; only Plate has token values for it |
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
| `--chart-pair-overlap` | 0 to 1, the share of a bar that a pair overlaps; default 0 |
| `--chart-bar-share` | share of the slot that bars fill; default 0.72 |
| `--chart-bar-size` | thickness of a horizontal bar; default 20 |
| `--chart-height` | default 230 below 480 px of width, else 290 |

The last six are additions to the SPEC list.

## Chart DOM

Text is drawn at true size and redrawn on resize. Style marks with `fill` and
`stroke`. Change a text size only between 12 and 15 px, because the layout
measures the text.

```text
figure.figure
  figcaption.claim
  div.chart[data-type="line|bars|paired|hbars"]
    div.chart-plot > svg.chart-svg
      g.chart-ground > path
      g.chart-grid   > line.gridline[data-style] line.axis-tick line.baseline line.target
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
```

`data-role` is `focal`, `comparison` or `ink`. Each `.label-tag` is a rect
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
`div.meter-bar > i` when the maximum is over 40.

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

## Host seam

`pieces.js` talks to one interface: `identity`, `presence`, `state`,
`actions`, `connection`, `dispatch()` and `undo()`. `LocalHost` is the static
tier. `SimLiveHost` adds peers, an acknowledgement after about 900 ms and an
offline queue. `window.Pieces` exposes `hosts`, `setTheme(theme)` and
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
