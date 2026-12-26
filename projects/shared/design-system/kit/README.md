# Kit

One stylesheet and one script for a page in the house language, Survey. The
kit joins the generated colour tokens, the pieces and the look of Survey. An
artifact page of Bosun loads a frozen copy of the built kit ([Freeze](#freeze)).

```mermaid
flowchart LR
  tokens["tokens/survey/roles.css"] -->|layer tokens, byte for byte| css[kit.css]
  pieces["src/pieces/"] -->|layer pieces| css
  grammar["src/grammar/"] -->|layer grammar| css
  script["src/script/"] -->|one scope for each file| js[kit.js]
  css -->|link| page["pages/*.html"]
  js -->|script| page
```

| Folder | Holds |
| --- | --- |
| `src/pieces/` | The structure and behaviour of each piece |
| `src/grammar/` | The look of Survey: type, sizes, marks, frames and print |
| `src/script/` | The global `Kit`, and the script of each piece and chart form |
| `pages/` | Real pages. Each one uses the kit and nothing else for its look |
| `inline/` | A figure for a chat reply, and the layout of its frame |

## Build

The build needs Node and no packages. Run it from this folder:

```bash
node build.mjs out
```

It writes `out/kit.css`, `out/kit.js` and `out/kit-words.json`, the class names
and the values of a state and of a step in the stylesheet. Only a freeze checks
the three files in. The Bazel target is `//projects/shared/design-system/kit:kit`. The tests run on
BuildBuddy with `ci test -- //projects/shared/design-system/kit/...`.

## Freeze

The artifact service serves a copy of the built kit under a version name. The
version now is `house-3`: the build of the kit at the commit that added it. No
file of `house-3` follows the kit.

| Frozen file | Copy of |
| --- | --- |
| `house-3.css` and `house-3.js` in `projects/factory/discord/libs/house/` | `kit.css` and `kit.js`, byte for byte |
| `kit-words.json` in `projects/factory/discord/artifacts/house-3/` | `kit-words.json`, byte for byte. The [page lint](../../../factory/discord/artifacts/kit_lint.go) reads it |
| `brief.md` in the same folder | [`brief.md`](brief.md), with the version in its title |
| The five pages in the same folder | The pages of `pages/templates.json`, with the two tags of the version in the head. Each tag has the `integrity` hash of its file |

The upload to the store is final: its Job never replaces a stored name. So never
edit or format one of the three byte copies: a hash pins each. The other files of
`house-3` have no pin: a change of one is a reviewed commit, and
`TestLintPassesTheTemplates` and `gate_test` hold what a page must do.
A change of the kit reaches an
artifact page only as `house-4`.

A test of the copy compared the three byte copies with the build, and it proved
`house-3` at the commit of the freeze. The first later change of the kit removed
that test. The hash pins hold the copies now: `FROZEN` in `sri_test.py`, the two
constants of the lint and `TestTheWordsOfHouse3AreFrozen` (steps 5 and 6).

To make the copies:

1. Name the new files in `.prettierignore`.
2. Build the kit: `node build.mjs out`.
3. Copy the three files to the places in the table, with the version in the name
   of the style sheet and the script. Copy the brief and the pages when they
   changed.
4. Get the hash of each file: `openssl dgst -sha384 -binary <file> | base64 -w0`,
   with `sha384-` before it.
5. Write the hashes of the style sheet and the script into `FROZEN` in
   `projects/factory/discord/libs/sri_test.py`, the constants `kitCSSHash` and
   `kitJSHash` in `projects/factory/discord/artifacts/kit_lint.go`, and the two
   tags of each of the five pages.
6. Write the hash of the words file into `TestTheWordsOfHouse3AreFrozen` in
   `projects/factory/discord/artifacts/artifacts_test.go`.
7. For a new version, add a test of the copy in
   `projects/factory/discord/artifacts/BUILD`: the three files are equal to the
   outputs of `:kit`, byte for byte. Give that package the visibility of `:kit`.
   The first change of the built kit after the freeze removes the test.
8. Run `ci test -- //projects/factory/discord/... //projects/shared/design-system/kit/...`.

A new version also needs its two names in `projects/factory/discord/libs/libs.bzl`
and in `projects/factory/discord/libs/BUILD`, and its number in the lint and the
gate. Make a copy again under the same name only before the upload.

## Blocks

A page that cannot load `kit.css` holds a marked block: the CSS of the pieces
that it names, in a `.css` file of its own. One such page is a runbook, which
must open when storage is down. A command writes the block, and a test in the
package of the reader fails when the block differs from the sources of the kit.
Such a page can take the script of the kit as a marked file too
([The script of a page](#the-script-of-a-page)).

```css
/* kit-block:begin base state button spec callout */
/* kit-block:end */

.page { max-width: 760px; }
```

Each marker is a line of its own, with no indent. A name is a file of
`src/pieces/` without `.css`, or a chart form with a look of its own, in any
order. `fonts` is not a name. Write the block again after a change of the names
or of the kit. From the root of the repository:

```bash
node projects/shared/design-system/kit/blocks.mjs --write <file>...
```

With no file it takes each tracked `.css` or `.js` file that has a marker, so
`git grep -lE 'kit-(block:begin|script:)' -- '*.css' '*.js'` lists the readers.
`--check` prints the problems, each with the command that repairs it, and changes
nothing. Both print the bytes of each block and of each script.

| Marker | The block holds |
| --- | --- |
| No name | The generated tokens, byte for byte |
| Names | The tokens, the sizes and fonts of the kit, its marks when a piece reads one, and the files of each name |
| Names with `base` | Also the ground, the text, the links and the focus of the page, from `src/pieces/base.css` |
| Names with `mark-files` | Only the marks that its pieces read, each one as the address of a file beside the style ([A page with a strict policy](#a-page-with-a-strict-policy)) |

- **`base`.** Ask for it when the page is yours. Without it the block has each
  rule of its pieces, and no rule matches an element outside the markup of the
  kit. `:root` gets only `color-scheme` and custom properties.
- **Own elements.** Each piece gives the elements of its own markup all of their
  look: [What the host gives](#what-the-host-gives).
- **Width.** The pieces ask the container `page` for their width. `base` declares
  it on `body`. Without `base`, set it on an element around the pieces, or they
  keep their narrow layout.
- **Margins.** `--gutter` and `--out` have a value only in an element with the
  class `page`. Put a callout and rows there.
- **Your own rules.** The block keeps the layers of the kit. A rule with no layer
  wins over the block.
- **Fonts.** The block names the Survey fonts and loads no file. Text shows in a
  system font on a device that does not have them.
- **Marks.** A mark, such as the one of State, is a `data:` image, or a file when
  the marker has `mark-files`. Without that word a block holds the ten marks of the
  kit when one of its pieces reads a mark, and no mark in each other case. Only a
  page with `data:` marks needs `img-src data:` in its policy. `grep -c 'url(' <file>`
  prints 0 for a file with no mark, for example with `base button callout`.
- **Chart forms.** `chart` has the look of a line and of columns. `chart-hbars`,
  `chart-paired` and `chart-multiples` add the look of ranked bars, pairs and
  small multiples, and each one brings `chart` with it. `units` brings `chart` and
  `rows`.
- **Not in a block.** The comments of the kit, and `print.css`. A page that people
  print needs its own rules for paper. The script is a file of its own.
- **Formatter.** The block has the form of the formatter. The tokens keep their
  own form, behind `prettier-ignore`.

When a piece reads a custom property of another piece, add the other one to
`NEEDS` in `blocks.mjs`. The block then holds both. A new file
`src/grammar/chart-<name>.css` becomes a name. Add its root to `ROOTS` in
`test/own-look.browser.test.mjs`.

`test/block/` has a reader: its page, and its style with a block. `test/strict/`
has one with a strict policy.

### A page with a strict policy

A page can have a policy that takes files of its own host only, such as
`default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'`. Its files
stand in one folder, and the page loads each one by its name.

| The page needs | The marker | The command writes |
| --- | --- | --- |
| The look of the pieces | `/* kit-block:begin base rows state */` | The block, in the style file |
| Their marks, such as the chevron of a fold | The word `mark-files` in the same marker | Also `mark-<name>.svg` beside the style file, one for each mark that the block reads |
| The behaviour of the pieces, such as "Loading", "Try again" and tabs | `/* kit-script: part motion tabs */`, the first line of a `.js` file | The rest of that file |

The page loads the script with `<script defer src="kit.js"></script>`, before the
script of its host. The policy needs no `unsafe-inline`, no hash and no `data:`.

- **The word.** `mark-files` is no piece, and its place in the marker has no
  meaning.
- **One style.** A folder has one style file with `mark-files`. `--check` reports a
  file `mark-*.svg` that this style does not read, and `--write` does not remove it.
- **One origin.** A browser reads a mask with CORS. So the marks come from the
  origin of the page, and a page from a `file:` address shows none.
- **A mark that is late.** The browser loads a mark when an element first shows it.
  The word of the state is there without it.

### The script of a page

The first line of the file names scripts of `src/script/` without `.js`, in any
order. The command writes all that follows, so the page has its own code in another
file. The file holds `kit.js` first, and then each named script as in the built
`kit.js`, in the same order.

| Script | Style names | What it does | Without it |
| --- | --- | --- | --- |
| `part` | `part`, `state`, `button` | The words of a [data state](#data-states), "Try again" with `kit:retry`, and the age of a page | A part that loads or failed has its blank frame and no words |
| `tabs` | `tabs`, with `filterbar`, `field`, `toggle` and `readout` for a filter | The tabs of a board, their counts and the filter | Each section shows, one under the other |
| `segmented` | `segmented` | A press selects one button of the group | The buttons do nothing |
| `motion` | `motion` | The moves of `quiet` ([Motion](#motion)) | Only Press and, at `plotted`, Arrive move |
| `plotted` | `motion` | The draws of `plotted` | The data is there at once |
| `chart` | `chart`, `figure`, `table` | A line and columns | The table shows |
| `chart-hbars`, `chart-paired`, `chart-multiples` | The same name | The drawing of that form | The table shows, and the console has an error of `chart` |
| `scrub` | `scrub` | The answer to a touch on a chart ([Touch](#touch)) | A chart with no answer |
| `table-bars` | `table-bars`, `table` | The bars of a table and its sort | A plain table |
| `meter` | `meter` | The cells or the bar | The words of the meter |
| `actionbar` | `actionbar`, `button` | The choice, the line and its copy | The sentence that says how to answer |

Each other piece needs no script. A fold row opens without one, and `motion` gives
it the move. A tab row that the server writes outside a board uses the script
of the page. The kit leaves that row alone.

The file also holds a script that a named one cannot work without:

| Named | Also in the file | Why |
| --- | --- | --- |
| `plotted` | `motion` | It runs and ends each draw |
| `scrub` | `chart` | It sends the drawings that a touch answers |
| `chart-hbars`, `chart-paired`, `chart-multiples` | `chart` | It draws each form |

Two pairs depend on the page, so name both scripts yourself:

- **`tabs` and `part`**, when a host writes rows later. A board counts its rows
  again at `kit:state`, which `part` sends.
- **`segmented` with `tabs` or `actionbar`**, when the filter bar or the answer has a
  `div.seg`.

A new script that does nothing without another one gets a line in `SCRIPT_NEEDS` in
`blocks.mjs`.

What the script does not do for a host:

- **No data.** It asks for nothing and writes no data. The host writes the data and
  sets `data-load`, `data-at` and `data-cause`, and it loads again at `kit:retry`.
- **No later part.** It sets up the parts, the boards, the charts and the dates that
  are there when the page is ready. So put each `data-part` and each section of a
  board in the HTML. The host can write rows later: a fold row opens with its move.
- **No count without a state.** Rows that change while `data-load` stays the same do
  not change the count of a tab. The host sets `loading`, waits for its data, and
  then takes `data-load` away. Two changes in one task are no change.
- **No later level.** It reads `data-motion` once.

`test/strict/` has a page with both files. Its `host.js` is an example of a host.

### What the host gives

A page that holds a block without `base` gives the pieces this, and nothing more:

- **The text around them:** `font-family`, `font-size` and `line-height`.
- **The ground and the ink:** `background` and `color`.
- **The room:** the space around a piece, and `container: page / inline-size` on
  an element around the pieces.

Each other property of an element comes from its piece, when the comment at the
top of the file of that piece names the element. `test/own-look.browser.test.mjs`
holds this: it shows each page of the kit with a block without `base`, and the
picture of each piece must stay the same.

Each other element inside a piece is content, such as an `em`, a `code`, a
`strong` or a list in a list. Its look comes from the host. A piece with a place
for running text gives that text more:

| Piece | Place | The piece gives |
| --- | --- | --- |
| `page` | The `h2` and `span.head-fact` of `div.section-head` | A link |
| `page` | A `p`, `ul` or `ol` with no class, and an `h3`, in `div.section-body` | The space between them, the markers of the list, a link |
| `console` | The scope and the paragraphs of the foot | A link |
| `tools` | The hint and the line of results | Nothing more |
| `hero` | The `h1` and `p.lede` | An `em`, a link |
| `stats` | The `dt` and `dd.delta` | A link |
| `callout` | Its `p` | No margin, a link |
| `spec`, `foot`, `table` | A `dd` or a cell | No margin on a `p`, a link |
| `compare` | `p.option-sub` and the `li` | A link |
| `steps`, `timeline` | The `p` | A link |
| `sheet` | A `p`, `ul` or `ol` with no class in `div.sheet-body` | The space between them, the markers of the list, a link |
| `figure` | `figcaption.claim` | An `em`, a link |
| `figure` | `p.comment` | The serif italic and the second ink, a link |
| `figure`, `key`, `rows`, `part` | `p.source`, `td.prose`, a row and `p.more`, `p.why` | A link |

A link has the colour of its text, a line and the focus ring of the kit. In a
section head, a stat and a claim, keep words beside the link. A link that is all
the text is a small control, and the page check wants 44 by 44 px for it.

### Add the test of a reader

In a package with a `BUILD` of its own:

```python
load("//projects/shared/design-system/kit:blocks.bzl", "kit_block_test")

kit_block_test(
    name = "style_block_test",
    src = "style.css",
)
```

With `mark-files`, name the mark files too: `marks = glob(["mark-*.svg"])`. A script
file has a test of its own, with `src = "kit.js"`.

**A Python reader.** Read the file beside the module, with
`Path(__file__).with_name("style.css").read_text()`. Add it to the `data` of the
`py_library`. A server that ships in a ConfigMap needs the file in the `files` of
its `configMapGenerator` too.

**A Go reader.** Bazel makes its `BUILD` from the Go files, so the test cannot
stand there:

1. Put `style.css` beside the Go file, or in a folder that has no `BUILD`. Take it
   with `//go:embed style.css`.
2. Export it in `bazel.toml`:

   ```toml
   [go.packages."projects/<service>/<package>"]
   exports_files = ["style.css"]
   exports_files_visibility = ["//projects/<service>:__pkg__"]
   ```

   Export and embed each mark file and the script file too, if the page has them.

3. Add the test to the nearest `BUILD` that is in `allow_manual_build_files` of
   `bazel.toml`, with the label of the file:
   `src = "//projects/<service>/<package>:style.css"`.

A Python package with no `BUILD` in Git takes steps 2 and 3 with
`[python.packages."..."]`.

## Add a piece

1. Write its structure in `src/pieces/<name>.css`. Start the file with its
   markup in a comment. Keep the class names of the
   [prototype](https://github.com/jomcgi-org/homelab/blob/4c56bc15c5/docs/design/unification-plan/showcase-src/pieces.css).
   After the comment, give each element what `base.css` gives it, in rules with
   `:where()`, so that each other rule wins. Name the piece in each selector.
2. Write its look in `src/grammar/<name>.css`, if it has one.
3. If it needs script, write `src/script/<name>.js` and call
   `Kit.piece(selector, setup)`. `setup` gets each element of the selector when
   the page is ready.
4. Use the piece on a page in `pages/`, add its root to `ROOTS` in
   `test/own-look.browser.test.mjs`, and add its tests. A piece whose script is
   not in the kit goes on a page in `test/` instead, as in `test/sheet-page.mjs`,
   and that page joins `PAGES` in the same test.

The build takes each new file in name order, and it keeps `kit.js` first and
`print.css` last. List a file in `build.mjs` only when it needs another place.

For the width of the page, use `@container page (width >= 760px)` and not a
media query.

## Add a chart form

Write `src/script/chart-<name>.js`. The name in `data-chart` selects the form:

```js
Kit.charts.set("dots", {
  zero: true,
  draw(plot, data, { known, stepFor, keyRows }) {},
});
```

The script calls `draw` again for each new width. `plot` is the empty drawing
and its helpers, and `data` is the table. The third argument has the shared
functions, `TOOLS` in `chart.js`. A form can also set:

| Member | Says |
| --- | --- |
| `series` | The most series that it takes. The default is 1 |
| `dated` | Each row needs a date, and the rows come in its order |
| `zero` | The scale starts at zero, so a value under zero is a fault |
| `focal` | With `"row"`, `data-focal` names a row and no series |
| `faults(data)` | More checks, each a pair: is it wrong, and the words for the console |

To answer a touch, `draw` returns the places of its rows, in the px of the
drawing. A form that returns nothing has no touch:

```js
return {
  // For each row: its place on the axis of the rows, and what it drew.
  rows: data.rows.map((row, i) => ({ at: x(i), marks: [bar], points: [] })),
  // The role of series k in row i, for its mark in the answer.
  role: (i, k) => "focal",
};
```

| Member | Says |
| --- | --- |
| `rows[i].marks` | The columns or bars of the row. Those of the other rows step back |
| `rows[i].points` | A ring goes around each `{ x, y, role, line, mark }`. `line` is the path of its line. `mark` is the circle of the point, if it has one |
| `text(i, k)` | The text of a cell, when the drawing adds a unit to it |
| `down` | `true`: the rows go down the drawing. The answer has no hair and no box |
| `panels` | For each series `{ x, width, top, y0, y1, value }`: its panel, the ends of its hair, and the text that takes its number. `at` starts at `x` |

After each drawing, and in the same task, `div.chart` sends `kit:draw`, which
bubbles. A new drawing removes what a script added to the old one, so add it
again at this event. Its `detail` has:

| Member | Holds |
| --- | --- |
| `plot` | The drawing and its helpers: `svg`, its groups `grid`, `marks`, `front` and `text`, and its size `W` and `H`. `null` when the chart lost its drawing |
| `data` | The table as `draw` got it, or `null` for a part with no data and for a lost drawing |
| `places` | What `draw` returned, or `undefined` |
| `paper` | `true` for the drawing for paper |

A chart loses its drawing when its table has a fault, for example no number, and
when its part closes. `div.chart` then sends the event while it is still in the
page. When a host takes the whole chart out of the page, only a listener on
`div.chart` hears it. A script that starts after the first drawing does not get
the event of that drawing.

The file can load before `chart.js`. At its top level it only registers.
Add the form to the table in `src/pieces/chart.css`, and a hard table to
`HARD` in `test/hard-charts.mjs`.

## Touch

A reader puts a finger, a mouse or the arrow keys on a chart and gets the numbers
of that row. They are the texts of the cells of its table, and a series has the
text of its column head. An author writes nothing for it. A table with bars and
a meter have no touch. A chart that a React app draws gives the same answer
([The answer](../react/README.md#the-answer)).

| Form | Finger, pen or mouse | Keys | The answer |
| --- | --- | --- | --- |
| Line, columns, pairs | A tap, or a sideways drag | Left, Right, Home, End | A hair at the row, a ring on each point, and a box with the name of the row and each series |
| Line with a range | The same | The same | The box also has the range, once, with its series: "Median 5 · range 2 to 8". At a gap it has the words of the cell |
| Ranked bars | A tap on a row. A mouse can also drag down | Up, Down, Home, End | The row keeps its ink, and the other rows step back |
| Small multiples | A tap, or a sideways drag in a panel | Left, Right, Home, End | A hair in each panel, and its number in its head. The name of the row stands at the top of the hair |

A pen is a finger here, and a pen that hovers is a mouse. A pinch zooms the page.

- **Peek.** A mouse that moves over a plot shows the nearest row, and the answer
  leaves with the mouse. While an answer is held, no chart of the page peeks.
- **Hold.** A click, a tap, a drag or a key holds the answer. No timer ends it. A
  click on another row moves it.
- **Release.** A click or a tap on the held row or outside the chart, or Escape.
  Escape does nothing to a peek. An answer of the keys also leaves when the focus
  leaves the plot.
- **Scroll.** A finger that goes up or down scrolls the page, also on ranked bars,
  and changes no answer. At the last row, the arrow key that goes on scrolls the
  page, and so does the one that goes back at the first row.
- **Cancel.** A second finger ends a drag, and the answer before the drag comes
  back. A drag that the browser cancels does the same.
- **One answer.** A page has one answer at a time.
- **Words.** `p.chart-status` says a held answer to a screen reader, and no peek.
- **Room.** The box stays in the drawing, beside the hair. The names break into
  lines when they have no room. A text of the drawing that the box covers hides
  while the answer shows, and so does its leader.
- **New data.** A held answer stays at its row in a new drawing. A row is the same
  when it has the same name and date. Of rows with one name and date, the first
  stays the first, and the second stays the second. The answer leaves when the
  row, the data or the drawing is gone, and for paper. It does not come back.
- **No cell.** A cell that a row does not have is a gap with the words "no data".

## Unit plot

One square for each item of a list, oldest first, down a column and then to the
right. It answers two questions that bars cannot: where in the order the states
lie, and which item is where. The markup is in `src/pieces/units.css`. The kit has
no script for it yet, and [React has it](../react/README.md#unitplot). So no page
of `pages/` uses it, and `kit.js` reports a table with `data-chart="units"` as no
form of the kit. A block with `units` also names `figure`, `table` and `button`.

- The table has the count of each state. The fold has the items, and each of its
  lines has the mark and the name of a state. Without script the reader gets both.
- The fold scrolls in a box of 420 px at most. Its lines are 44 px high or more,
  and a press on a line is a press on its link.
- A press on a state of the key fades the others. A second press ends that.
- On paper the grid is whole, with no answer. A grid that scrolls takes the width
  of the page.

### The bound of the grid

The grid is never higher than `--unit-height`, a square is never smaller than
6 px, and the gap is 1 px. The pitch is the side of a square and its gap.

```mermaid
flowchart LR
  L[A list] --> Q{Fits at a pitch of 7 to 11 px?}
  Q -->|yes| F[Whole: the largest pitch that fits]
  Q -->|no| S[Scrolls: 7 px, all rows that fit, all columns]
```

| Page | `--unit-height` | Items that fit | 1,367 items |
| --- | --- | --- | --- |
| 390 px | 260 px | 1,850 | Whole at 8 px, 255 px high |
| 360 px | 260 px | 1,665 | Whole at 7 px |
| 1360 px | 130 px | 2,880 | Whole at 10 px, 129 px high |
| 390 px, `data-density="dense"` | 130 px | 900 | Scrolls, 881 in view |

The value changes at 760 px of the page. The names of the first and the last item
stand under the grid, and they do not count in its height. A grid that scrolls has
a row with these names and two buttons.

### The marks

A full square reached its next stage, and a hollow one did not. The hue says if the
work is open, so all the states take two hues and a grey.

| State | Form | A story | A console, `data-units="open"` |
| --- | --- | --- | --- |
| `shipped`, `merged` | Full | `--focal` | `--context` |
| `stopped`, `failed` | Hollow | `--context` | `--context` |
| `review` | Full | `--comparison` | `--focal` |
| Each other state | Hollow | `--comparison` | `--focal` |

### Peek, hold and release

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
| Peek | One line of 2 px | The item, with its link and its thread | At full strength |
| Hold | A line of 2 px and a line of 1 px, as the frames of Survey | The same, with a cross to release | 30% of their colour, if the item has a thread |

- **Hold.** In a hold a mouse that moves changes nothing, so the reader can go to
  the link.
- **Release.** The held square again, Escape, a press outside the chart, and the
  cross.
- **One height.** The answer has the same height for the hint and for each item,
  with and without links, so the page under it does not move.

### The thread

An item can name other items of the list. Its thread is the item, its linked items
and a straight line of 1 px to each.

A page names the links of an item in `data-links`, on the line of the item in the
fold: the ids, with a space between two.

```html
<li class="unit-mark" data-state="shipped" data-links="JOB-7 JOB-12">...</li>
```

- **Both ways.** A script reads a link in both directions, so write each one once.
  It ignores an id that is not in the list, and the item itself.
- **React.** The part takes the links in a property, and a page can give them after
  the hold starts ([UnitPlot](../react/README.md#the-thread)).
- **The marks.** A linked square has a ring of 1 px and its full colour, also when a
  press on the key fades its state. The rings cover the ends of a line.
- **The bound.** The plot draws the 12 links that are nearest in the list. If an item
  has more, the answer says "12 of 40 linked".
- **The row.** `div.unit-links` stands last in the answer and has the same items as
  buttons, in the order of the list. The square with a ring is the item itself. A
  press on a button holds that item. The row is one line, and it scrolls sideways.
- **Its room.** `data-linked` on `div.unit-answer` keeps the room of the row, also
  at rest and for an item with no links.
- **A grid that scrolls.** A line to a square out of view ends at the edge of the view.

| Change | Still, or less motion | Quiet | Plotted |
| --- | --- | --- | --- |
| Peek | Cut | Cut | Cut |
| The lines of a hold | Cut | Fade in, 120 ms | Each line draws from the held square, 240 ms |
| The other squares, and a release | Cut | 120 ms | 120 ms |

## Add a page

1. Copy `pages/report-text.html`.
2. Write a claim with its numbers in `h1`, and the source and the as-of date in
   the Foot. Put the key numbers of the claim in `<em>`: one or two phrases, a few
   words each. The kit draws the marker under them. Do the same in the claim of
   a figure.
3. Give each `div.table-wrap` a `tabindex`, a `role` and an `aria-label`. Use
   `table.stack` with a `data-label` on each `td` for records, and a plain table
   for a comparison of numbers. A number takes `td.num`, and a sentence takes
   `td.prose`, which has a full line of its record. A table is as wide as the text, and prose wraps in its cell. A
   `td.num` never breaks on a screen. When the numbers and the longest words need
   more room, the table grows to the width of the page, and then it scrolls in
   its box.
4. Put a link alone in a cell or in a `dd` as its direct child. The kit then
   gives it 44 by 44 px. Put a sentence with a link in a `p`.
5. Give a `dl.stats` one to four numbers. A value has at most nine characters,
   such as `12,345.67`, and the lead value at most seven, such as `123,456`. A
   value never breaks. With large text on a phone, the name goes under its value.
   When four long numbers do not fit in one row, they stand two by two. A browser
   without `flex-wrap: balance` shows three and one.

A story can have three more places. Their markup is in the comment of the piece:

- **The ways on.** `div.actions` stands last in the hero, under the sheet: one main
  button, `a.btn.primary`, and one or two links.
- **A comment.** `p.comment` stands between the claim of a figure and its chart,
  with one sentence about the finding.
- **A chapter that a link goes to.** Its `h2` takes an `id` and `tabindex="-1"`.
  After the jump the focus is on the name of the chapter, with room over it. The
  name is no control, so it has no focus ring.

The tests take each file of `pages/`. A page passes the page checks in four
states, shows its text without script ("Rules"), and prints as dark text on white
in the width of A4.

## A console that reads a store

Use `page` and `console` for a short head and a foot about the data.
The [seed library](test/reads-page.mjs) shows the markup.

When each view reads its own data, write the `tabs` and panels outside a
board. The page switches views and handles the arrow keys, Home and End.
Use `data-wrap` to keep each tab in view on a phone.

Use `tools` with `field`, `button` and `readout` to search the store.
The search and the count stay in view as the reader scrolls through `rows`.
Use `data-bounded` on a readout that repeats a long search.
When the page holds all the rows, use a board with `filterbar` instead.

## Templates

A model that makes a page copies one of five pages: `report`, `explainer`,
`decision`, `console` or `charts`. `pages/templates.json` gives the page of each
name. The model also gets a brief. This folder has the living
[`brief.md`](brief.md), and `test/brief.test.mjs` keeps the brief, the pages and
the kit in agreement. So put a new class or `data-` attribute of a template in the
brief too. A model gets the frozen copies, and not these files
([Freeze](#freeze)).

## Add a test

A test file joins its target by its name:

| File | Target | Runs in |
| --- | --- | --- |
| `test/<name>.test.mjs` | `kit_test` | Node |
| `test/<name>.browser.test.mjs` | `kit_browser_test` | Headless Chromium |
| `test/own-look.browser.test.mjs` | `own_look_browser_test` | Headless Chromium |

`test/browser.mjs` gives a browser test the built kit, its fonts and one
browser for all files:

```js
import { faultsOf, openPage } from "./browser.mjs";

// A file of pages/, or the text of a page. This is a Playwright page.
const page = await openPage("report-text.html", {
  width: 390,
  theme: "dark",
  script: false,
});
// The faults of the page checks in the four states, one line for each.
assert.deepEqual(await faultsOf("report-text.html"), []);
```

## A figure in a chat frame

An agent in a T3 Code thread can show one HTML frame in its reply. `inline.mjs`
makes the file for it, with the kit and the host bridge inside. Run it from this
folder:

```bash
node inline.mjs inline/figure.html figure.html
```

The fragment is one `figure.figure` with a claim, a table with `data-chart` and
a source line, as in `inline/figure.html`. The tool refuses another shape, a tag
that loads a file, and an output over 512,000 characters. A colourway goes on
the figure, in `data-colourway`. Without script the table shows.

The bridge, `t3-bridge.css` of the [token source](../README.md#generated-files),
takes the ground, the text, the states and the font of the host, and makes a
hairline from its text colour. The other roles keep their two house values.
`inline/frame.css` gives the neatline room, because a frame has no margin.

### Facts of the chat host

These are from the files of T3 Code 0.1.15-fork.1. `test/chat-host.mjs`
holds the two default themes for the tests.

- **Scheme.** The host puts one sheet at the start of `head`. It sets
  `color-scheme` on `:root` to `light` or `dark`, and sets it again when the
  thread changes. It sets no class and no attribute. So `light-dark()` follows
  the thread.
- **Colours.** A reader can pick another theme, and the tests cover only the two
  default ones:

  | Variable | Light | Dark |
  | --- | --- | --- |
  | `--background` | `#fcfcfc` | `#0a0a0a` |
  | `--foreground` | `#27272a` | `#f5f5f5` |
  | `--muted-foreground` | `#71717b` | `#818181` |
  | `--card` | `#ffffff` | `#111111` |
  | `--border` | `#e4e4e7` | `#191919` |
  | `--ring` | `#1b4ed8` | `#346bf1` |

- **State words.** `--success`, `--warning` and `--destructive` are fills. On
  the light ground they have 2.5:1, 2.1:1 and 3.7:1. The bridge takes their
  `-foreground` colours, which have 4.9:1 or more.
- **Hairline.** `--border` is for the panels of the host. In the dark theme it
  has 1.07:1 on a card, so a gridline of that colour does not show. The bridge
  mixes 12% of `--foreground` into `--card`. That has 1.26:1 on a card in the
  light theme and 1.35:1 in the dark one.
- **Gutter.** The same sheet sets `padding: 8px` on `html`, in no cascade layer.
- **Text.** It also sets `font-size: 14px` on `html`. The kit sizes text in
  `rem`, so the bridge sets the root back to `100%`.
- **Script.** The frame runs an inline script. It is a sandbox with
  `allow-scripts` and no origin of its own.
- **Height.** The host refuses a file with `vh`, `vb` or `vmax`.

## Rules

- **Cascade.** The order is `tokens`, `pieces`, `grammar`. A rule of a later
  layer wins at each specificity.
- **One language.** A page needs no attribute. It may set `data-theme` on its
  root, and `data-colourway` on its root or on a part.
- **Class names are a contract.** Keep them when you change a piece.
- **No colour literal** in `src/` or `pages/`. Read a role, such as
  `var(--ink)`. The [token README](../README.md#roles) lists the roles.
- **No inline style.** A page has no `style` attribute and no `<style>` block,
  and the script sets no style.
- **Script text.** Script may write text only in a drawing (`svg` or
  `aria-hidden="true"`), in a control (`button`, `summary`, `select`, `label` or
  `role="tab"`) and in a readout of the action of the reader (`output` or
  `role="status"`). Every other word that shows with script also shows without
  it, so a page holds the data of a drawing as a table. One place is an
  exception: the cause of a part whose data did not come. Only a script can ask
  for that data, so without script there is no failure to tell.
- **Theme.** The page follows the colour scheme of the reader. `data-theme`
  with `light` or `dark` holds it in one.
- **Text size.** Each size of text is in `rem`, so it follows the setting of the
  reader. Spaces, rules, marks and the side of a control are in px.
- **Emphasis.** Italic serif is for a comment, such as the lede. Emphasis in
  prose is weight: `em` is upright and semibold. In the title of the hero and in the
  claim of a figure, `em` also has the marker.
- **Fonts.** The four font files stand beside `kit.css`, with the names of
  [`libs.bzl`](../../../factory/discord/libs/libs.bzl). A page links the kit by
  its full URL. Text shows in a system font until the files are ready.

## States

A state of work is a mark and its word. Use both, and no other word. Only
Blocked and Failed take a colour. The mark of Stopped has the second ink, which
is a neutral. The states of data have their own words, and two of the same marks
and colours: see [Data states](#data-states).

| `data-state` | Word | Mark |
| --- | --- | --- |
| `queued` | Queued | Ring |
| `running` | Running | Half ring |
| `review` | In review | Diamond |
| `merging` | Merging | Junction |
| `merged` | Merged | Disc |
| `shipped` | Shipped | Flag |
| `blocked` | Blocked | Triangle |
| `failed` | Failed | Cross |
| `stopped` | Stopped | Bar |

- **Merging.** The work is approved and in the merge queue. It stands between
  In review and Merged.
- **Stopped.** The work ended before it shipped, and nothing failed. A blocked
  item still waits. A stopped item does not.

## Rows and the sheet

The mark at the end of a row says what a press does:

| Row | Markup | A press | The mark |
| --- | --- | --- | --- |
| Fold | `li.row > details > summary` | The row opens in its place, without script | A chevron down, which turns when the row is open |
| Link | `li.row > a[href]` | The address of the item opens. With `aria-haspopup="dialog"` a script opens it as a sheet | A chevron to the right |
| Line | `li.row > div.row-line` | Nothing | None |

The three have the same parts and the same look. `src/pieces/row-link.css` has
the link and the line, so a block with `rows` and no `row-link` does not hold them.

Only the title must be there. So a row can be a project, a post or a model:

| Form | What it is | Example |
| --- | --- | --- |
| No state, no key | Leave the element out. A list where no row has the part has no column for it | `<a href="/notes"><span class="row-title">Notes</span>…</a>` |
| Tag | A mark or a word of the page in the place of the state. After 9rem it goes on in a second line | `<span class="row-tag">22 December 2026</span>` |
| Bar | The number of a row in a ranked list, and its bar from zero | `<span class="row-number"><svg class="row-bar" aria-hidden="true"><rect class="bar" width="62%" height="100%"/></svg>770</span>` |

- **A list with mixed rows.** On a wide page the list has a column for each part
  that one of its rows has. The titles start on one line, and a row without the
  part leaves its place empty. On a narrow page such a row has no line for it.
- **Do not put a state and a tag in one row.** They have one place.
- **Bars.** The width is a share of the largest number of the list. `data-focal` on
  a row says that the claim is about it: its bar has the focal hue, and the other
  ones are context. With no such row, each bar has the focal hue. A ranking that
  needs more than one number is a table with bars: `table[data-bars]`.
- **The body of a fold** is a `dl.spec`, or prose: a `p`, `ul` or `ol` with no class.
- **A sheet** can also have no state and no key. Its title keeps its place.
- **A loading list** draws its rows with the height of a state, a title and facts.
  A list with other rows changes its height when its data comes.

A sheet shows one item over the list, and the list keeps its place. The markup
is in `src/pieces/sheet.css`. The kit has no script for the sheet yet, and
[React has it](../react/README.md#rows-and-the-sheet). So no page of `pages/` uses
it. A block with `sheet` also names `state` and `button`.

| Input | Result |
| --- | --- |
| Tap, click, Enter or Space on a row | The sheet opens as a modal `dialog`. The focus goes to the back control |
| The back control, Escape, a click beside the sheet | It closes. The focus goes back to the row |
| A drag down, on a phone | The sheet follows the finger after 6 px. It closes after 30% of the window height, or at more than 0.5 px per ms. A touch in content that can scroll up is a scroll |
| Left, Right | The item before or after this one. The sheet stays |
| Tab | Goes round in the sheet |
| Up, Down, Page Up, Page Down, Home, End | Scroll the sheet |
| Print | The open sheet is the document, and the page behind it does not print |

| Move | Time | What moves |
| --- | --- | --- |
| Open | `--m-sheet`, 240 ms | A clip grows from the row to the place of the sheet. The text of the sheet stands still and fades in. A copy of the row goes up to the head and gives way to its words. From 760 px the sheet stands beside the row, so the copy stays in its place |
| Close | `--m-sheet-back`, 200 ms | The copy comes back and goes down to its row, and the clip closes on it |
| Let go of a short drag | 240 ms | The sheet goes back up |

A move uses only `transform`, `opacity` and `clip-path`, with the curve
`--e-sheet`. An input turns it round from where it is. The three tokens have a
value only at `quiet` and `plotted`, on a screen, for a reader who does not ask
for less motion. Without them each change is a cut. They stand in `sheet.css`,
so a block with the sheet does not need `motion`.

## Data states

Each part of a page says its own state: its data loads, there is none, it is late,
or it did not come. The kit shows a state and does not get data. The one who
writes the page sets the state as an attribute: the author of a static page, or
the script of a host.

```mermaid
stateDiagram-v2
  [*] --> loading
  loading --> fresh: data
  loading --> empty: no item
  loading --> failed: a cause
  failed --> loading: Try again
  fresh --> late: older than data-fresh
  late --> fresh: new data
```

| Attribute | On | Meaning |
| --- | --- | --- |
| `data-part="name"` | A container: `figure.figure`, `section.section` or its `div.section-body`, `div.board` | A host changes the state of this container. The kit gives it a state place. The name is for the host |
| `data-load` | The container | `loading`, `empty` or `failed`. No attribute, or another value: the part has its data |
| `data-at` | The container | The time of its data with its zone, such as `2026-12-22T09:08Z`. A date with no time has no meaning here |
| `data-fresh` | The container, or a `time` element | How long the data stays fresh: `PT15M`, `PT1H` or `P7D` |
| `data-cause` | The container, with `failed` | A key of the list of causes |
| `data-retry` | The container | The host can load again |
| `p.why` | In the container | The sentence for no data: what is not there, and why. It shows when the nearest element with a state is empty, and no part around it loads or failed |

| State | From | Mark | Words at the state place | In the body |
| --- | --- | --- | --- | --- |
| Loading | `data-load="loading"` | Ring | "Loading", after 400 ms | The frame |
| Late | `data-at` and `data-fresh`, each minute and when the page shows again | Triangle in the warn colour | The age, such as "12 min old" | The data |
| Empty | `data-load="empty"` | None | None | `p.why` |
| Failed | `data-load="failed"` | Cross in the bad colour | "Did not load", then "Did not load, 2 tries" | The cause and, with `data-retry`, the button "Try again" |

| `data-cause` | Sentence |
| --- | --- |
| `offline` | This device is offline. |
| `timeout` | The source did not answer in time. |
| `access` | You do not have access to this data. |
| `missing` | The source does not have this data. |
| `source` | The source has a fault. |
| No key | The cause is not known. |

Each other key shows the last sentence, so the page never shows a status code. A
value with no meaning, in each of these attributes, writes one error on the
console. Zero is a value: write 0. A number that does not exist is the word
"none".

- **A static page.** It has no `data-part`, and it reads without script. A part
  with nothing in it has `data-load="empty"` and a `p.why` that names what was
  looked for and the period. A part that the author could not fill has
  `data-load="failed"`, `p.state[data-state="failed"]` with the words "No data",
  the cause in `p.why` in the author's own words, and its source line. It has no
  table and no claim. `pages/report-states.html` has both.
- **A page with a host.** Each container has `data-part` from the start. The host
  sets `data-load="loading"`, writes the data into the markup that is there, sets
  `data-at` and removes `data-load`. The HTML has as many `li.row` with no content
  as the list shows first. The host can write `p.why` ahead, because it shows only
  when the part is empty.
- **Events.** The container sends `kit:state` after its state changes, with
  `detail: { from, to }`. A state is `loading`, `empty`, `failed`, `late` or
  `fresh`. A press on "Try again" sends `kit:retry` on the container. Both bubble.
- **The age of a page.** `<time datetime="2026-12-22T08:00Z" data-fresh="P7D">`
  gets its age after it from one day on. When the age is over `data-fresh`, it has
  the triangle. A `datetime` with no time, such as `2026-12-22`, is a day: its age
  is the count of days to the day of the reader, on the calendar of the reader. A
  time needs its zone. A date that does not exist has no age. Without script and
  on paper the date stands alone.

| Piece | While it loads | Empty | Failed |
| --- | --- | --- | --- |
| Stats | A ruled blank for each number | Closes to the sentence | The message in the place of the numbers |
| Counts of tabs | A ruled blank | 0 | A ruled blank |
| Chart | Its frame with the baseline, and two lines for the claim | The sentence in the frame | The message in the frame |
| Rows, table | Ruled rows | Closes to the sentence | Closes to the message |
| Tabs of a board | The tabs, with their ruled rows | Closes to the sentence, under the tabs | Closes to the message, under the tabs |
| Each other piece | Its place, blank | Closes to the sentence | Closes to the message |

Known limits:

- The kit sees the parts, the boards, the charts and the dates that are there at
  the start, and not an element that a host adds later. A board counts its rows
  again when the state of its part changes.
- A closed list is shorter than its rows, so what stands under it moves. A claim
  of one line, a claim of three lines and a title of two lines also move it.
- Ranked bars take the height of their rows, so their first load can move what
  stands under them.
- The time that assistive technology gets with an age is on the clock of the reader.
- Assistive technology hears nothing when a load ends with data or with no item.
- "Loading" stands still, and no line says that the connection is lost.

## Motion

A control and a row answer with a short move. The author of a page selects the
level on the root and writes no motion:

| `data-motion` | The page |
| --- | --- |
| None | Still: nothing moves |
| `quiet` | The moves below. For a console |
| `plotted` | The moves of `quiet`, and the first screen arrives and the data draws, once. For a page that shares information |

A reader who asks for less motion gets Still at each level, and so does paper.
Another value is Still too, and the console says so. The script reads the level
once, when the page is ready.

| Move | Where | What the reader sees | Time |
| --- | --- | --- | --- |
| Press | A button, a tab, a head that sorts, the summary or the link of a row | The control gets 3% smaller, then springs back | 90 ms down, 200 ms back |
| Slide | Tabs, Segmented | The heavy rule goes to the new pick. The new panel fades in | 200 ms, the panel 140 ms |
| Unfold | Rows | A row opens to its own height, and closes back | 200 ms, 160 ms |
| Swap | Action bar | What a choice shows fades in and rises 6 px | 200 ms |
| Wash | State, Readout, and `.value` and `.count` in a part | A tint on the changed words fades | 600 ms |
| Sort | `table[data-sort]` | The rows slide to their new places | 200 ms |

- **One end.** Each move ends in the Still page, to the pixel. It takes its
  attributes away: `data-slide`, `data-fold` and `data-wash`. A watchdog ends a
  move 600 ms after its time.
- **One frame.** The new value of a control is there in the task of the input. A
  row that closes keeps `open` until its move ends, and has `data-fold="close"`
  from the start. A new input turns the move from where it is.
- **Wash.** Words wash when other words stood there before. The first data of a
  part, a word that does not show and an age that grows do not wash. The facts of
  a row do not wash, because they hold ages. The state place of a part washes
  when fresh data gets late.
- **A long list.** Wash and Sort move at most 100 elements for one input: the
  nearest to the middle of the window, and none more than one window height
  outside it. Each other element cuts to its end.
- **The event.** A table sends `kit:sort` before it moves its rows, in the same
  task. It bubbles.

At `plotted`, a pen draws a line, bars grow and a number rolls to its value. The
author writes nothing for it:

| Part | The draw | Time |
| --- | --- | --- |
| The first screen | Arrive: the blocks of the hero and of the first two sections fade in and rise 6 px, in reading order, the `h1` first | 200 ms each, all in at 350 ms |
| Stats, and a number in text with `data-roll` | Count: each digit rolls to its value, and each number starts 60 ms after the one before | 700 ms each, all in at 1,000 ms |
| Steps, Timeline | Route: the line runs from stop to stop, and the mark of a stop comes as the line gets to it. The words are there | 700 ms at most |
| Meter | Fill: the cells take their colour in order, 12 ms apart. One bar grows from the left | 300 ms at most |
| A part that loaded | Settle: the frame stands, the data fades in, and then its charts draw | 200 ms, then the chart |
| Line | The pen draws each line at near constant speed. A point, a value, a range and the words of a gap come as the pen gets to them. The target runs ahead of the pen. The name at the end and the note come last | 700 ms for the pen |
| Small multiples | Each panel draws as a line. All of them start together | 700 ms for the pen |
| Columns | Each column grows from the axis, 30 ms after the one before | 420 ms each |
| Pairs | As columns. The focal column starts 50 ms after the other one, and the two names come last | 420 ms each |
| Ranked bars | Each bar grows from the left, 55 ms after the one before | 480 ms each |
| Table with bars | The same, 45 ms after the row before. The numbers are there | 420 ms each |

The value of a column or a bar fades in at the end of its growth.

- **What is there.** The names on the axis, the scale, the names of the panels,
  the claim and the source line are there from the first frame of a chart. Only
  what belongs to a mark comes with it. The action bar does not arrive.
- **One end.** A draw ends in the Still page too, to the pixel, and it writes
  nothing in the page at any time. The same watchdog ends it. Only Count adds an
  element, `.roll`, which has `aria-hidden` and no text, and leaves at the end.
- **A number is its value.** The text of a number that rolls is its value at each
  moment, for a screen reader and for a copy. When a host writes another number,
  the roll ends.
- **A number in text.** Write `<span data-roll><span>1,367</span></span>` for a
  number in a title, a claim or a stat. The outer element gives the roll its place,
  so the words around the number do not move.
- **No script for Arrive.** It is a rule of `motion.css`, so it runs at the first
  paint. A page whose script did not come arrives too.
- **Arrive runs once.** When the first arrival ends, the script turns the rule off
  with one sheet in `document.adoptedStyleSheets`. A block that a host adds, puts
  in or shows later is there at once. On a page with no script such a block
  arrives.
- **What the reader has seen stays.** The script draws a chart and a meter, so
  they always start empty. A number or a route is in the page before the script.
  If it is in the window when the script starts after the first paint, it stays as
  it is.
- **When.** A draw starts when 35% of its part is in the window. A part that is
  higher than the window starts when it fills 35% of the window. Until then the
  part has its frame and no marks. A page in a hidden tab starts when it shows.
- **In a frame.** In a frame that is higher than the screen, a draw starts when
  160 px of its part are in view, or 35% of the part or of the screen if that is
  less.
- **Once.** A part draws once in a view of the page. A new width or new data does
  not draw it again. A new drawing during the draw goes on from the same time, for
  example when a font comes late. A part with no data has no draw, and its chart
  draws when it gets its first data. Settle is the exception: it runs each time a
  part goes from `loading` to data. A number in such a part fades in and does not
  roll.
- **In 1,000 ms.** The draw of a chart ends in that time. With many rows, the time
  between two rows gets smaller, and the growth of a bar stays the same.
- **Many marks.** A chart has at most 100 animations. With more marks, one clip
  shows the line and its points, and all bars grow as one. The cells of a table
  have no group, so there the first 100 bars grow, and each later one is there. The
  values after the first 99 of ranked bars are there too.
- **Touch.** A press or a key on the plot ends the draw, and then it gets its
  answer. A tap, a click and a sideways drag are a press. A finger that lands and
  scrolls the page is no press, so a chart that waits or draws keeps its draw. A
  mouse that only moves does not end the draw, and the peek starts after it. A
  sort ends the draw of its table.
- **Still.** With less motion asked and at each other level nothing draws. Paper
  ends each draw, and a chart that waits does not draw after it.

To add a move to a piece:

1. Write it in `src/script/motion.js` with `move(element, play, after)`. `play`
   returns Web Animations, and `after` removes what the move added. Start it from
   a change that the script watches, or from an event of the piece.
2. Animate `transform`, `opacity` or `clip-path`. Only Unfold moves a height, and
   only Wash moves a colour. Set no style, and never call `commitStyles`.
3. Put each rule inside the one block of `src/pieces/motion.css`, which names the
   two levels, and take each time from its tokens.
4. Add the input to `INPUTS` in `test/motion.browser.test.mjs`. Open a page there
   with `motion: true`. Without it, `openPage` and the page check ask for less
   motion, so their pages are Still.

`src/script/plotted.js` has the draws. For a new chart form, add a function to
`FORMS`. It gets the `detail` of `kit:draw` and returns strokes, each an element,
its keyframes, its time, its delay and its easing. For a part that is not a chart,
add its selector to the list that calls `put`. Animate `transform`, `opacity`,
`clip-path` or a dash. Only Fill moves a colour. Add a table to `MANY` in `test/plotted.browser.test.mjs`. A
form that is not in `FORMS` does not draw.
