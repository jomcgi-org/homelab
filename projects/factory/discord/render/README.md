# factory-discord-render

POST a [figure](#figure) to `/figure`, a raw Vega-Lite JSON document to `/vega-lite`,
UTF-8 Mermaid source to `/mermaid`, an SVG document to `/svg`, a table to `/table` or
an HTML page to `/html` on port 8080. A successful request returns `image/png`. An HTML page that
moves goes to `/gif`, which returns `image/gif`. Requests over 65,536 bytes receive
HTTP 413. External inputs, unsupported specs and outputs over 4096 pixels on either
side (1024 for a GIF) receive HTTP 422. A conversion killed at its deadline receives
HTTP 504.

For pages, a 422 body can name one of these causes. The bridge accepts only
an exact match. It keeps `reason=refused`, adds `cause` to `render checked` and
gives the model repair advice. Other bodies get the advice for the image kind.

| Body | Check |
| --- | --- |
| `blocked_input` | A blocked tag or outside reference, before or after moving styles |
| `unsupported_css` | A CSS property or value that takumi rejects |
| `missing_font_or_glyph` | A font or character that the image lacks |
| `page_too_high` | The first picture or a later frame exceeds the height limit |
| `no_motion` | All the GIF samples look alike |

The server inspects at most 8 KiB of takumi diagnostics in memory. It discards
the rest. `page-gif` reports height and motion failures by exit code. Neither
the logs nor the tool result includes source text or engine output.

```mermaid
flowchart LR
  M[Mermaid source] -->|mmdr, house theme| S[SVG]
  V[Vega-Lite spec] -->|vl-convert vl2svg, house config| S
  U[SVG from the agent] --> S
  T[Table JSON] -->|src/table.rs| S
  S -->|vl-convert svg2png| P[PNG]
  H[HTML from the agent] -->|src/html.rs, takumi| P
  F[Figure JSON] -->|src/figure.rs, takumi| P
  A[HTML that moves] -->|src/html.rs, takumi as a check| G[page-gif]
  G -->|gif/main.rs| I[GIF]
```

A table is `{"columns": [...], "align": ["left"|"center"|"right", ...],
"rows": [[...], ...]}` with 1 to 12 columns, at most 100 rows and 1000
characters a cell. The renderer draws it itself, with one line under each row
and escaped text, so the drawing refers to nothing outside it. [Sizes](#sizes)
has its layout. The bridge sends each Markdown table in an answer here,
because Discord shows no Markdown tables. A table it cannot draw, or one
past the four-image limit, becomes an aligned monospace table in a code
block. Memory keeps the table as Markdown.

The drawing step has 3 seconds and the raster step has 2 seconds. A table
or an agent's SVG has no drawing step, so its raster step has 5 seconds. A figure or
an HTML page has one step of 5 seconds. A [GIF](#gif) has two steps, of 3 and 10 seconds. The
bridge waits 15 seconds.

## Figure

`/figure` draws data in the house language Survey, and Bosun uses it first for each
chart and flow ([decision](https://factory-plan.jomcgi.dev/factory/issue/HOME-2889#comment-42587)).
The agent sends a claim and its data, and `src/figure.rs` sets each size, place and
colour. The forms follow the [house kit](../../../shared/design-system/kit/).

```mermaid
flowchart TD
  J[Figure JSON] -->|strict check, else HTTP 422| L[Layout: scale, labels, wraps]
  L -->|escaped HTML and inline SVG| T[takumi, scale 3]
  T -->|1140 px wide| P[PNG]
```

```json
{
  "claim": "*Friday* is the busiest day, with *412* messages",
  "form": "bars",
  "focal": "Fri",
  "unit": "messages",
  "rows": [
    { "label": "Thu", "value": 247 },
    { "label": "Fri", "value": 412 }
  ],
  "source": "server_activity, 1 to 28 December 2026"
}
```

| Field | Rule |
| --- | --- |
| `claim` | Required, at most 240 characters. `*...*` puts the house marker on a part. |
| `comment` | One sentence under the claim, at most 240 characters. |
| `stats` | 1 to 4 of `{label, value, delta?, lead?}`. `value` is a text or a number, `delta` a text, and `lead` is `true` for one item at most. They stand over a form, or alone. |
| `source` | Where the data comes from, at most 240 characters. Only a `flow` can leave it out. |
| `form` | One form of the next table. Only a figure with `stats` can leave it out. |

In this table, `?` marks a field that can stay away, and so do `focal`, `focal_at`,
`unit`, `target`, `note`, `align`, `bars`, `focal_row` and `key`.

| Form | For | Fields |
| --- | --- | --- |
| `line` | A change over time, 1 or 2 series | `rows` (2 to 100) of `{label, value}` or `{label, values}`, with `at?` (an ISO date or time) and `low?` and `high?` (a range). `series` (needed for two), `focal` (a series), `unit`, `target {value, label?}`, `note {at, text}`, where `at` is the label of a row |
| `bars` | Ordered buckets | `rows` (1 to 31) of `{label, value}`, `focal` (a row), `unit` |
| `hbars` | A ranking | As `bars`, with 1 to 20 rows. Long names go over their bars. |
| `paired` | Two series for each bucket | `series` (2), `rows` (1 to 14) of `{label, values}`, `focal` (a series), `focal_at` (a row), `unit` |
| `multiples` | 3 to 12 series over time | `series` (2 to 12), `rows` (2 to 60) of `{label, values}`, `focal` (a series), `unit` |
| `meter` | A part of a whole | `value`, `max`, `label`, `unit`. Whole numbers up to 40 have a cell each. |
| `table` | Exact numbers | `columns` (1 to 8), `rows` (1 to 30) of texts, `align`, `bars` (columns), `focal_row` (a row). A column is its name or its index, and a row is its first cell or its index. An index starts at 0. |
| `flow` | A process | `items` of `{type: "node", name, note?, role?, no?}`, `{type: "edge", verb}` and `{type: "group", label, items}`, with 2 to 12 nodes and one edge between two of them. A group holds nodes and edges, and no other group. `role` is `focal` or `future`. `key` of `{no, text}`, where each `no` stands on a node |

- **Refusals.** HTTP 422 for an unknown field, a wrong type, a name that the data does
  not have or has twice, a page over 1365 px high, and a glyph that the shipped fonts
  do not hold (such as CJK). An empty text is refused too, but a cell of a table can be
  empty.
- **Negative values.** Only a `line` and the `value` of a stat take them. The marks of
  `bars`, `hbars`, `paired`, `multiples`, `meter` and a `table` column in `bars` start at
  zero, so these refuse a value under zero. A `table` column with no bars holds any text.
- **Small values.** A number that needs more than nine decimals prints as `1.2e-12`. A
  figure is refused when its values are too small, or too near to each other, for an axis
  whose numbers differ.
- **Numbers in a table.** A column in `bars` holds texts with one number and one unit, as
  `1,234.50`, `$41.20` or `92%`, or words with no digit, which get no bar. A comma stands
  only before each three digits, so `1,5` and `1,23` are refused. When a table drops to
  groups, a bar of the first column stands beside the title of its group.
- **Times.** `at` is a day of the calendar, with a time and an offset if needed. A second
  has up to nine decimals. The rows stand in the order of time, and two of them cannot
  have the same time.
- **Gaps.** `null` breaks a line and leaves out a bar. The words "no data" stand in the
  gap when they have room. A `table`, a `meter` and `stats` have no gaps.
- **Labels.** Each name stands at its mark when it has room. Two long names in a
  `paired` or a `line` go into a key over the plot, and so does the label of a `target`
  that would meet another text. A `flow` has the `key` of its spec. A value prints
  only where it has room. The key ones come first: the focal, highest, last, first and
  lowest value.
- **Text sizes.** The claim has 18 px, and text and values have 14 px. The names on the
  axes and the source have 12 px, the least that `docs/visuals.md` permits. They read at
  10.7 px on a phone.

The limits of the [HTML page](#html) hold too. A figure has no text of the agent that is
not escaped, so it has no check of the source.

## HTML

[takumi](https://takumi.kane.tw/docs) 0.4.7 lays out a page and draws it. It is one
static binary without a browser: it runs no script and has no network code. Each
request starts one process, which ends with the picture.

- **Size.** The page is 380 px wide and as high as its content. The scale is 3, so a
  picture is 1140 pixels wide, and a page over 1365 px high is refused.
- **Style.** `src/html.rs` puts the house style before the source: a white ground, the
  text font, and the colours of the tokens as `--color-*`. Its rules have the lowest
  specificity, so each rule of the page wins. The agent sets the look of a page, as
  it does in an SVG.
- **Tailwind.** Utilities go in the attribute `tw`, and takumi ignores them in
  `class`. They also read the house tokens, as in `tw="bg-band text-ink2"`.
  `@import "tailwindcss"` turns its reset on.
- **Fonts.** takumi reads no system font, so the server names each font file. It
  refuses a page that asks first for a font that the image does not have. That
  includes the bare `monospace`: use `var(--font-mono)`.

These limits hold for a hostile page:

| Limit | Who holds it |
| --- | --- |
| No tag that loads or runs something, no `src`, no `@import` but Tailwind, and only `#id` in `href` and `url()`, also behind character references and CSS escapes | `src/html.rs`, before a process starts |
| No file and no network for a page from standard input. A resource, a font, a glyph, a property or a value that is missing is an error | takumi with `--deny-warnings` |
| 256 MiB of address space. The pod has 512 MiB, so the page ends its own process and the server answers the next request | `ulimit -v` |
| 512 levels of elements, and 64 megapixels | takumi |
| 5 seconds, and 4096 pixels on each side | The server |

## GIF

The source is a page as for `/html`, with CSS `@keyframes` or the Tailwind utilities
`animate-spin`, `animate-bounce` and `animate-pulse`. It needs no other setting:

```html
<style>@keyframes hop { 50% { transform: translateY(-40px) } }</style>
<svg viewBox="0 0 300 200">
  <circle cx="150" cy="150" r="30" fill="var(--color-focal)"
    style="animation: hop 1s ease-in-out infinite"/>
</svg>
```

```mermaid
flowchart TD
  S[Source] -->|same check as /html| F[Prepare style elements]
  F -->|same check again| C[takumi: first moment]
  C -->|no refusal| L[page-gif: 150 small samples of 7.5 s]
  L -->|shortest repeat| D[Images at scale 2, white ground]
  D -->|only the pixels that changed| G[GIF89a, loops forever]
```

- **Length.** `page-gif` finds the loop itself: the shortest time after which the page
  repeats, at most 6 seconds. A page whose animations run once plays from the start, and
  its end stays for one second. A page that does not repeat in that time gives its first
  3 seconds, with a jump at the end. A page where nothing moves is refused.
- **Frames.** One for each 50 ms, and at most 60. A longer loop has fewer frames in each
  second.
- **Size.** The scale is 2, so a GIF is 760 pixels wide. It becomes smaller for a page
  over 512 px high, for more than 30 million pixels in all frames and for a file over
  8 MiB. A page over 1024 px high is refused.
- **Colours.** A frame has at most 255 colours of its own and holds only the pixels that
  changed. So still text does not shimmer, and a usual GIF has less than 200 KiB.
- **SVG motion.** Animate `transform` or `opacity` on a group with CSS keyframes.
  Set `transform-origin` to its joint in `viewBox` pixels. Omit `transform-box`,
  `will-change` and SVG `<animate>`. The server moves each `<style>` before the
  SVG so takumi can apply its keyframes.

**Why.** The first frame runs with `--deny-warnings`. Unsupported browser hints
can stop the entire animation there. In GIF style sheets the server removes
`will-change` for transform and opacity, and the default `transform-box: view-box`.
Both engines get the same page. The server keeps `transform-box: fill-box` for
the strict check because removing it can move the pivot.

The limits of the [HTML page](#html) hold, also the 256 MiB for each process. The takumi
command draws one moment only, so `gif/main.rs` uses the library of takumi. It is release
2.23.2, because later ones need a newer Rust than the 1.96 of this repository.

| Page, on one core | Time | GIF |
| --- | --- | --- |
| Running pelican, 16 frames | 0.4 s | 161 KiB |
| Three Tailwind animations, 40 frames | 0.1 s | 98 KiB |
| Full-page moving gradient, 60 frames | 4.7 s | 5.2 MiB |
| Moving blur, 60 frames | 8.3 s | 3.7 MiB |
| 8000 moving elements | HTTP 504 after 10.3 s | none |

## Sizes

A phone shows an image about 340 points wide, and most people read the server
on a phone. So a layout is at most 380 px wide. Text of 14 px then reads at
12.5 px on a phone, and 12 px is the floor. A desktop shows the same image
about 550 px wide, where the same text reads near 20 px.

| Input | Who keeps the width | How |
| --- | --- | --- |
| Figure | The renderer | The page is 380 px wide, and a frame leaves 316 px for the drawing. Names and prose wrap, and nothing ends with an ellipsis. A table with no room for its columns becomes a group of lines for each row. |
| Table | The renderer | The widest columns wrap first. A column keeps 64 px of text. No number and no word of 12 characters or fewer breaks inside, and a month stays with the day or the year beside it. A longer word breaks after a hyphen if it has one. When the columns still do not fit, each row becomes a group of lines: its first cell is the title, and the name of the column stands before each other cell. |
| Vega-Lite chart of one view or of layers | The renderer | `width` is that of the whole drawing, with its axes, legend and padding. A chart with no `width` gets 380 px, and a width over 380 becomes 380. [One view](#a-chart-of-one-view) has the rest. |
| Vega-Lite chart of more views | The agent | The renderer keeps the sizes that the chart asks for. The house theme still applies: the legend goes under the plots in two columns, a title of a legend ends at 300 px, and labels that would touch leave some out. |
| Mermaid | The agent | `mermaid.json` sets a tight spacing. The prompt asks for a `flow` figure instead, and for flowcharts from top to bottom. |
| SVG | The agent | The renderer changes nothing. |

The prompt is `systemPrompt` in `projects/bosun/chart/values.yaml`.

### A chart of one view

`src/chart.rs` estimates the width of the names and the titles from the
characters, before Vega-Lite draws.

- **Height.** `height` is that of the plot, 190 px when the chart has none. A y
  axis with more than nine names gives each name 20 px. So does one whose names
  the renderer cannot read.
- **Titles.** The title of the chart, of an axis or of a legend wraps between
  its words, also when Vega-Lite makes it from the name of the field. A line
  break in a title starts a new line. A title of a y axis wraps into at most
  three lines, and the image grows in height when they are longer than the plot.
  A word that is wider than the image ends with an ellipsis, and so does a title
  after 500 characters.
- **Names on the y axis.** A name ends at 180 px, and a chart cannot ask for
  more.
- **Names on the x axis.** Level names that do not fit beside each other stand
  upright. So do level names that the renderer cannot read, but another angle of
  the chart stays. Dates that it cannot read (a time unit, or the type
  `temporal`) stay level, and some can hide. An axis with a `labelExpr` keeps its
  angle. With more than about 16 names, upright ones do not fit either, and each
  second name hides. Horizontal bars are the form for many names or long names.
- **Legend.** It goes under the plot, in two columns when its names fit and else
  in one. A legend that the chart puts beside or in the plot keeps its place only
  when its names and its title leave a plot of 120 px. When the renderer cannot
  read the names, the legend has one column, and a name that is too long ends
  with an ellipsis.
- **Names that the renderer cannot read.** A time unit, a bin or a `labelExpr`
  makes them, a row has none, or a transform writes their field. The renderer
  finds the fields that a transform writes in its settings, for example those of
  `flatten` and the `as` of a `calculate`. For a transform that does not name
  them, as `pivot`, it reads no name of that view. A `filter` writes no field.
- **Not kept.** `padding`, and the font sizes and limits that the chart gives to
  an axis or a legend. This holds in the encoding, in each block of `config` that
  starts with `axis` and in a style. A `labelLimit` under 180 px stays. The
  estimates count only the house sizes.
- **Limit of the work.** A chart with more than 50 views (the chart, its layers
  and the views in them) keeps the sizes, angles, legends and titles that it
  has, apart from the font sizes and limits in `config`. A smaller one has
  100,000 steps for its layout. A step is a visit of a layer, a row or a key of
  `config`, a lookup in a layer or in one around it, a line of a title, or 64
  bytes of a name or a title. After the last step the layout stops: it takes
  each other name as one that it cannot read, an x axis keeps the angle that the
  chart gave, and no more titles wrap.

A long table that drops to rows can pass 4096 px of height. The renderer refuses
it, and the bridge sends it as monospace text.

### Wider than a phone

`fidelity_test` reads the width of each golden and the size of its text from the
drawing that goes to the raster step. It fails for a golden over 380 px that
this table does not name with its width, and for text that reads under 12 px on
a phone in any other golden.

| Golden | Width in px | Reason |
| --- | --- | --- |
| `busy.mmd` | 416 | Two loops run beside pairs of nodes with long labels |
| `flowchart.mmd` | 510 | It runs from left to right, and the renderer rewrites no source |
| `gantt.mmd` | 576 | mmdr gives the time axis 26 times the text size |
| `sequence.mmd` | 450 | mmdr gives a participant 150 px or more, and 200 px to the next one |

A sequence of three participants is 650 px wide, so its text reads near 7 px on a
phone. The prompt asks for a `flow` figure or a table in place of a sequence or a
gantt chart, unless someone asks for that diagram.

One more limit has no golden: mmdr draws the labels of a state diagram at 85% of
the text size, so 11.9 px. They read under 12 px on a phone when the diagram is
wider than about 337 px. Two changes would fix it: a setting for that size in
mmdr, or Mermaid text of 16 px, which makes every diagram wider.

### Raster scale

A PNG needs about 1,200 to 2,000 pixels of width to stay sharp on a phone with 3
device pixels a point, on a desktop and in the full-size view. So the raster
scale is 2048 divided by the drawing's width, at least 2 and at most 8, and
neither side of the PNG passes 4096 pixels. A layout of 380 px gets a scale of
about 5.4. An agent's SVG with no viewBox and not both a width and a height
keeps the 2x scale, because resvg sizes it to its content.

## House theme

The renderer applies one theme to every image. The agent cannot replace it, except
in an SVG or an [HTML page](#html).
Chart storytelling and diagram restraint follow `docs/visuals.md`; this
renderer enforces the fixed opaque-white ground for Discord's light and dark
themes.

- The colours, fonts and shapes are those of Survey. `src/theme.rs` embeds
  three files that the token source
  ([`projects/shared/design-system/`](../../../shared/design-system/README.md))
  generates, so a change starts there. No colour stands in `src/`.
- `mermaid.json` is the mmdr config. Mermaid source cannot carry its own
  theme: the renderer refuses `%%{` directives and front matter.
- `vega-lite.json` is merged over the chart's own `config`. House keys win;
  other keys of the chart stay. The renderer removes a top-level `background`.
- `tokens.flat.json` has the colours of tables and of marked nodes, in their
  light values.
- A chart has three hues and grey: red for the first series, blue for the
  second, green for the third and grey for each later one. Vega-Lite sorts the
  series by name, so a chart sets `"sort": null` on its color encoding to keep
  the order of its data.
- A Mermaid node takes the class `focal` (red) or `compare` (blue), for
  example `A:::focal`. The renderer adds the two `classDef` lines to a
  flowchart, state diagram or requirement diagram that names one of them.
- An image has an opaque white background, so it reads on Discord's dark and
  light themes. Only an SVG or an HTML page can set another one.

mmdr 0.3.1 has no setting for the corner radius of a node. It also picks its
own colours for a gantt chart. A pie has the colours of a chart: the fourth
slice and each later one are grey.

| Font | Version | Use |
| --- | --- | --- |
| Source Sans 3, weights 400, 500 and 600 | 3.052 | Text, labels and tables |
| Source Serif 4, weight 600 | 4.005 | Chart titles |
| Noto Color Emoji | 2.051 | Emoji |
| DejaVu | 2.37 | Fallback for other glyphs |

mmdr and vl-convert read `fonts.conf`, which the image has at `/etc/fonts/fonts.conf`.
It names the three font folders in the order of the fallback, so an emoji comes
from Noto before DejaVu. Source Sans 3 draws a glyph that it has itself, in the
colour of the text: that includes U+2714, U+2611, U+2764, U+2615, U+1F512,
U+1F4A9 and U+1F916.

The engines remove the quotes from a font list, and usvg then refuses the name
`Source Sans 3`, because of the digit. So `src/theme.rs` gives them the generic
names `cursive` and `fantasy`, and `fonts.conf` maps these to the two house
fonts. `fidelity_test` compares that map with the theme.

## Engine choice

On 2026-11-27 mmdr 0.3.1 was compared with mermaid-cli 12.2.0 (headless
Chrome, ELK layout) on a 15-node flowchart with two decisions and loop-backs,
a sequence diagram and a small flowchart. ELK gave no clearly better layout:
it also routed the long loop-back around the whole chart and added stair-step
edges. Per diagram, mermaid-cli took about 1.1 s and 130 MB against mmdr's
0.4 s and 17 MB, and it needs a browser in the image. The renderer keeps
mmdr. The PR that added the house theme shows the comparison images.

Known mmdr limit: a chained edge after a labelled edge
(`B -- no --> D[Render] --> C`) prints `D[Render]` as text. Write one edge
per line.

## Fidelity suite

`fidelity_test` unpacks the image and starts its server on a free loopback
port, with the engines, the C library and the fonts of the image. It posts
every `goldens/*.mmd`, `*.json` and `*.html` (`*.figure.json` to `/figure`) and compares the result byte for
byte with the PNG of the same name. A failure names each PNG that differs. It
also fails for a hex colour in `src/` outside the unit tests, and for a theme
font that the image does not ship. For a GIF the test reads the size, frames,
loop and motion. It compares a waving character with browser hints to the
same character with just a joint in `viewBox` pixels. To run the suite, use

```bash
ci test -- //projects/factory/discord/render/...
```

To take new goldens, run this from the repository root. The hosted run takes
your uncommitted changes with it. It writes each PNG that differs, or that a
new case does not have yet, into `goldens/`:

```bash
source bazel/tools/ci/runner-resources.env
log="$(mktemp)"
bb remote --os=linux --arch=amd64 --container_image="$CI_RUNNER_IMAGE" --script='./bazel/sync/sync-all.sh
bazel test //projects/factory/discord/render:fidelity_test --config=ci \
  --remote_download_regex=".*/test.outputs/.*" || true
cd bazel-testlogs/projects/factory/discord/render/fidelity_test/test.outputs
echo PNG-BEGIN; tar -cz --mode=0644 *.png | base64; echo PNG-END
' | tee "$log"
sed '1,/PNG-BEGIN$/d; /^PNG-END/,$d' "$log" | base64 -d |
  tar -xz -C projects/factory/discord/render/goldens
```

When no PNG differs, the run has no `test.outputs` folder, and the last command
fails without a change. Look at each new PNG before you commit it.

`python3 fidelity.py http://localhost:8080` runs the same cases against a
running service.

Six Mermaid fixtures come from mermaid-rs-renderer's basic conformance cases;
`busy.mmd` is a 15-node flowchart with an emoji label, `marked.mmd` has one
node of each class, and `six-slices.mmd` is a pie with three grey slices.
`five-series.json` and `titled-bar.json` show the series colours and the title
face, `wide-bar.json` asks for a width of 600 px, and `long-names.json`,
`legend-title.json`, `long-rows.json` and `made-names.json` have long names
and titles, and names from a transform. `capabilities.table.json` (posted to
`/table`) is a capability matrix with emoji, and `symbols.table.json` pins the
order of the font folders. `long-column.table.json` wraps one column,
`dates.table.json` wraps a list of dates, and `six-columns.table.json` drops
to rows. Each form of a figure has a golden: `usage-line` (with totals, a target, a note and a
gap), `activity-bars`, `channels-hbars`, `weekly-paired`, `stages-multiples`,
`slots-meter` (cells), `budget-meter` (one bar), `work-table` and `pipeline-flow`, each
`.figure.json`. A unit test in `src/figure.rs` draws 2,000 random figures and fails for
two labels that touch or a label that leaves the drawing, the label of a target included. `card.html` has a gradient, a shadow, a grid, a table and an inline SVG, and
`tailwind.html` has Tailwind utilities. Review the images when you change the engines, fonts or theme.

The Bazel target `//projects/factory/discord/render:image` packages the Rust
server, native engines, fonts and theme. The published factory chart pins
its digest and deploys the service with the bridge, in the bridge namespace.
A Cilium deny rule also covers the cluster's baseline DNS allowance.
