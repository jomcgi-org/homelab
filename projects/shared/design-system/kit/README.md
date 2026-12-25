# Kit

One stylesheet and one script for a page in the house language, Survey. The
kit joins the generated colour tokens, the pieces and the look of Survey. No
reader loads it yet.

```mermaid
flowchart LR
  tokens["tokens/survey/house.css"] -->|layer tokens, byte for byte| css[kit.css]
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
| `src/script/` | The global `Kit`, and later the script of each piece |
| `pages/` | Real pages. Each one uses the kit and nothing else for its look |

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
4. Add each file to `SOURCES` in `build.mjs`. `print.css` stays last.
5. Use the piece on a page in `pages/`.

For the width of the page, use `@container page (width >= 760px)` and not a
media query.

## Add a page

1. Copy `pages/report-text.html`.
2. Write a claim with its numbers in `h1`, and the source and the as-of date in
   the Foot.
3. Give each `div.table-wrap` a `tabindex`, a `role` and an `aria-label`. Use
   `table.stack` with a `data-label` on each `td` for records, and a plain table
   for a comparison of numbers.
4. Put a link alone in a cell or in a `dd` as its direct child. The kit then
   gives it 44 by 44 px. Put a sentence with a link in a `p`.

## Rules

- **Cascade.** The order is `tokens`, `pieces`, `grammar`. A rule of a later
  layer wins at each specificity.
- **One language.** A page needs no attribute on its root.
- **Class names are a contract.** Keep them when you change a piece.
- **No colour literal** in `src/` or `pages/`. Read a role, such as
  `var(--ink)`. `src/pieces/roles.css` gives the role names to the names of
  `house.css`.
- **No inline style.** A page has no `style` attribute and no `<style>` block,
  and the script sets no style.
- **Theme.** The page follows the colour scheme of the reader, as `house.css`
  sets it.
- **Fonts.** The four files load from `https://artifact.jomcgi.dev/_lib/`. Text
  shows in a system font until they are ready.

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

## Limits

- `house.css` has no name for the roles `onFocal`, `onComparison`, `onThird`,
  `highlight`, `onHighlight`, the tints and `overprint`. A piece that needs one
  needs a change of the token files first.
- `--line` is the hairline in `house.css` and the 3:1 line in the kit.
