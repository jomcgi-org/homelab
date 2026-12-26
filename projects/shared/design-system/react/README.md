# React parts

The pieces of the [kit](../kit/README.md) that a React page needs and that
Astryx does not have: `State` and `Foot`. One import gives the markup of the kit
and its look. The [Factory pages](../../../jomcgi-site/README.md) use `State`.

```mermaid
flowchart LR
  kit["kit/ (markup and CSS)"] -->|copied block, held by a test| react["react/ (this package)"]
  react -->|one import| app[A React app]
  react -->|one import| roam[A Roam plugin]
```

## What belongs here

| Belongs here | Goes elsewhere |
| --- | --- |
| A piece of the kit that Astryx lacks, as a React component | A look, or a change of one: the [kit](../kit/README.md) |
| The type of what a caller can say, such as the nine states | A theme for Astryx: `astryx/` beside this folder |
| | A component that only one app needs: that app |

Joe decided on 2026-12-25 that the shared React parts live here
([record](https://factory-plan.jomcgi.dev/factory/issue/HOME-2643#comment-38114)).

## State

A state of work: its mark and its word. `state` takes a key of the table
[States](../kit/README.md#states), and the word comes with it.

```tsx
<State state="review" />
```

`WORDS` has the word of each key, for a place that shows the word and not the
mark, such as a tab or a sentence.

## Foot

The source, the metric, the as-of date and the author, once for the page. A
value is text, one link or one `time` element.

```tsx
<Foot
  facts={[
    { name: "Source", value: <a href="/runs">The list of runs</a> },
    {
      name: "As of",
      value: <time dateTime="2026-12-22">22 December 2026</time>,
    },
  ]}
/>
```

Both components pass `className`, `id` and `aria-*` to their root element, and
nothing else.

## Add it to an app

1. Add `"@homelab/design-system-react": "workspace:*"` to the `dependencies` of
   the app, and update `pnpm-lock.yaml`.
2. Add `:node_modules/@homelab/design-system-react` to the `deps` of the app in
   its `BUILD`.
3. Import from the package. The import loads the CSS too:

   ```tsx
   import { Foot, State } from "@homelab/design-system-react";
   ```

A part gives its own elements all of their look. The app gives the text, the
ground and the room around them
([What the host gives](../kit/README.md#what-the-host-gives)):

| The app gives | Without it |
| --- | --- |
| `container: page / inline-size` on an element around the Foot | The Foot keeps two columns on a wide page |
| `--section-gap` on an element around the Foot | The Foot has no space above it |
| `font-family`, `font-size` and `line-height`, and `var(--ink)` on `var(--ground)` | The words have the font and the colour of the app |
| `img-src data:` in its content policy | A state has no mark |
| The styles of Astryx, when it has them, before the import of this package | A layer that is named later wins, so the reset of Astryx takes the line of a link away |

A rule of the app with no cascade layer wins over the package. So the app has no
rule of its own for the classes `state`, `foot` and `prov`.

## Rules

- **Imports.** The token source, the tools, the kit and the check read nothing
  from `react/` or `astryx/`. This package reads nothing from `astryx/`, and
  `react` is its only dependency.
- **Look.** `src/parts.css` is one [block](../kit/README.md#blocks) of the kit
  and nothing else. The source has no colour, no font and no `style`. If a look
  is wrong, repair the kit and write the block again.

## Add a part

1. Write `src/<Name>.tsx` with the markup in the comment of the piece in
   `kit/src/pieces/`. Give its root the result of `rootProps`.
2. Export it in `src/index.ts`.
3. Add the name of the piece to the marker in `src/parts.css`. From the root of
   the repository, run:

   ```bash
   node projects/shared/design-system/kit/blocks.mjs --write projects/shared/design-system/react/src/parts.css
   ```

4. Add its plain markup and its React form to `test/parts.tsx`, and a test to
   `test/markup.test.tsx`.

## Tests

`ci test -- //projects/shared/design-system/react/...` runs them on BuildBuddy.

| Target | Fails when |
| --- | --- |
| `:test` | The markup, a key or a word differs from the kit, a rule above does not hold, or a Vite app cannot build with the package |
| `:browser_test` | A picture of the parts differs from the picture of the plain markup with `kit.css` in one pixel, at 390 px, light or dark, two states have the same mark, or a link or a margin of the Foot loses its look in a page with no reset or with the reset of Astryx |
| `:style_block_test` | The block differs from the sources of the kit |
| `:typecheck` | The types are wrong, or a state that does not exist compiles |
