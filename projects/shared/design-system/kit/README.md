# Kit

One stylesheet and one script for a page in the house language, Survey. The
kit joins the generated colour tokens, the pieces and the look of Survey. No
reader loads it yet.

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

It writes `out/kit.css` and `out/kit.js`. Do not check them in. The Bazel
target is `//projects/shared/design-system/kit:kit`. The tests run on
BuildBuddy with `ci test -- //projects/shared/design-system/kit/...`.

## Add a piece

1. Write its structure in `src/pieces/<name>.css`. Start the file with its
   markup in a comment. Keep the class names of the
   [prototype](https://github.com/jomcgi-org/homelab/blob/4c56bc15c5/docs/design/unification-plan/showcase-src/pieces.css).
2. Write its look in `src/grammar/<name>.css`, if it has one.
3. If it needs script, write `src/script/<name>.js` and call
   `Kit.piece(selector, setup)`. `setup` gets each element of the selector when
   the page is ready.
4. Use the piece on a page in `pages/`, and add its tests.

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

The file can load before `chart.js`. At its top level it only registers.
Add the form to the table in `src/pieces/chart.css`, and a hard table to
`HARD` in `test/chart.browser.test.mjs`.

## Add a page

1. Copy `pages/report-text.html`.
2. Write a claim with its numbers in `h1`, and the source and the as-of date in
   the Foot.
3. Give each `div.table-wrap` a `tabindex`, a `role` and an `aria-label`. Use
   `table.stack` with a `data-label` on each `td` for records, and a plain table
   for a comparison of numbers. A number takes `td.num`, and a sentence takes
   `td.prose`. A table is as wide as the text, and prose wraps in its cell. A
   `td.num` never breaks on a screen. When the numbers and the longest words need
   more room, the table grows to the width of the page, and then it scrolls in
   its box.
4. Put a link alone in a cell or in a `dd` as its direct child. The kit then
   gives it 44 by 44 px. Put a sentence with a link in a `p`.
5. Give a `dl.stats` two to four numbers. A value has at most nine characters,
   such as `12,345.67`, and the lead value at most seven, such as `123,456`. A
   value never breaks. With large text on a phone, the name goes under its value.
   When four long numbers do not fit in one row, they stand two by two. A browser
   without `flex-wrap: balance` shows three and one.

The tests take each file of `pages/`. A page passes the page checks in four
states, shows its text without script ("Rules"), and prints as dark text on white
in the width of A4.

## Add a test

A test file joins its target by its name:

| File | Target | Runs in |
| --- | --- | --- |
| `test/<name>.test.mjs` | `kit_test` | Node |
| `test/<name>.browser.test.mjs` | `kit_browser_test` | Headless Chromium |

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
  it, so a page holds the data of a drawing as a table.
- **Theme.** The page follows the colour scheme of the reader. `data-theme`
  with `light` or `dark` holds it in one.
- **Text size.** Each size of text is in `rem`, so it follows the setting of the
  reader. Spaces, rules, marks and the side of a control are in px.
- **Emphasis.** Italic serif is for a comment, such as the lede. Emphasis in
  prose is weight: `em` is upright and semibold.
- **Fonts.** The four font files stand beside `kit.css`, with the names of
  [`libs.bzl`](../../../factory/discord/libs/libs.bzl). A page links the kit by
  its full URL. Text shows in a system font until the files are ready.

## States

A state is a mark and its word. Use both, and no other word. Only Blocked and
Failed take a colour.

| `data-state` | Word | Mark |
| --- | --- | --- |
| `queued` | Queued | Ring |
| `running` | Running | Half ring |
| `review` | In review | Diamond |
| `blocked` | Blocked | Triangle |
| `failed` | Failed | Cross |
| `merged` | Merged | Disc |
| `shipped` | Shipped | Flag |
