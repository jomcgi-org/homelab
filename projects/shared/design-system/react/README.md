# React parts

The pieces of the [kit](../kit/README.md) that a React page needs and that
Astryx does not have: `State`, `Foot` and the parts of a story page. One import
gives the markup of the kit and its look. The
[Factory pages](../../../jomcgi-site/README.md) use `State`.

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

Each component passes `className`, `id` and `aria-*` to its root element, and
nothing else.

## Page

The shell of a story, with the letter of its sheet and its
[motion level](../kit/README.md#motion). It is a `div`, and `as="main"` makes it
the `main` of the document.

```tsx
<Page sheet="B" motion="plotted">
  <Hero {...hero} />
  <Section title="Speed" />
</Page>
```

A script sets the letter, so a page of the server shows A until React runs. The
first screen arrives by the CSS of the kit. After that arrival the page sets
`--arrive: none` on its root, so a block that React adds later is there at once.

## Hero

The head of a story in its frame: a name with a note, the claim, a comment and
the facts. `facts` has the same type as in `Foot`.

```tsx
<Hero
  kicker={{ name: "Weekly report", note: "22 Dec" }}
  title={
    <>
      <Mark>148 PRs</Mark> merged in week 51
    </>
  }
  lede="Review met its target for the first time in five weeks."
  facts={[{ name: "Period", value: "14 to 20 Dec 2026" }]}
/>
```

## Mark

A key number in the title of a `Hero` or in the claim of a `Figure`. The kit
draws the marker under it in these two places only.

```tsx
<Mark>1.4 per PR</Mark>
```

## Stats

Two to four key numbers, and the first one can lead. A value has at most nine
characters, and the lead has at most seven.

```tsx
<Stats
  numbers={[
    { name: "PRs merged", value: "148", delta: "+23 on last week", lead: true },
    { name: "Review rounds", value: "1.4" },
  ]}
/>
```

In a `Page` with `motion="plotted"`, each number rolls once to its value, with the
times and the rules of [Count](../kit/README.md#motion). The value is in the
markup from the start, for a reader with no script and for a screen reader.

## Section

A chapter with its head line. The kit counts the chapters of a `Page`: A1, A2.

```tsx
<Section title="Speed" fact="five weeks" id="speed">
  <p>Half of the issues merge in a day.</p>
</Section>
```

## Figure

A chart with its claim and its source line. A chart that the app draws, such as
one of Astryx, goes in `chart`. The figure gives it the frame of the kit:

```tsx
<Figure
  claim={
    <>
      Review rounds fell <Mark>under the target</Mark>
    </>
  }
  source="Source: the list of runs · Median rounds · Weeks 47 to 51, 2026"
  chart={<RoundsChart />}
/>
```

A chart of the kit has its frame already, so it goes in as a child: a whole
`div.chart` with its `data-type`. It draws once at Plotted. A chart in `chart`
draws when the app gives it a draw ([The draw](#the-draw)).

## Grid

Two figures side by side on a wide page. Their frames start and end on one line,
also when one claim or one chart is higher. A drawing can measure the width of
its parent, because its place never gets wider for it.

```tsx
<Grid>
  <Figure claim="Half merge in a day" source={hours} chart={<Hours />} />
  <Figure claim="Three runs failed" source={failed} chart={<Failed />} />
</Grid>
```

A chart that is a child and no `div.chart` has no frame, and its lines do not
meet those of the other figure.

## The draw

In a `Page` with `motion="plotted"`, the marks of a chart draw once.

```mermaid
stateDiagram-v2
  [*] --> Waits: the chart mounts, with its frame and no marks
  Waits --> Draws: 35% of the chart frame is in the window
  Draws --> Whole: at most 1,000 ms
  Waits --> Whole: a press, a key, paper
  Draws --> Whole: a press, a key, paper
  [*] --> Whole: below Plotted, less motion, or seen before the script
```

`Figure` draws the marks of a kit chart with the strokes and the times of
[`plotted.js`](../kit/README.md#motion). `useDraw` gives the same draw to a chart
of the app. It takes a function that reads the marks from the page and returns
their strokes, and it gives the ref of the part:

```tsx
const columns: Strokes = (part, { out }) =>
  [...part.querySelectorAll("rect")].map((mark, i) => ({
    mark,
    frames: { transform: ["scaleY(0)", "none"] },
    time: 420,
    delay: i * 30,
    easing: out,
  }));

function Merges() {
  return <div ref={useDraw<HTMLDivElement>(columns)}>{/* the chart */}</div>;
}
```

- **The measure.** The `div.chart` counts, as in `plotted.js`, and not the claim
  or the source line. A part with no `div.chart` counts itself.
- **Strokes.** A stroke animates `transform`, `opacity`, `clip-path` or a dash.
  The app sets the `transform-origin` of a mark that grows, and keeps the draw in
  1,000 ms. After 100 strokes each later mark is there at once.
- **New marks.** The function runs again when the marks change before the end, and
  the draw goes on from the same time. After the end nothing draws again.
- **A finger.** A tap and a sideways drag are a press. A finger that lands and
  scrolls the page is no press, so the chart keeps its draw.
- **Data that comes later.** A chart that mounts after the first paint draws once,
  also when it is in the window. It never shows whole before its draw.
- **A page of the server.** The markup has the whole chart and each number. One
  that was in the window when the browser painted stays as it is, and each other
  one draws.
- **The level.** The hook reads it when the part mounts.

## Add it to an app

1. Add `"@homelab/design-system-react": "workspace:*"` to the `dependencies` of
   the app, and update `pnpm-lock.yaml`.
2. Add `:node_modules/@homelab/design-system-react` to the `deps` of the app in
   its `BUILD`.
3. Import from the package. The import loads the CSS too:

   ```tsx
   import { Figure, Hero, Page } from "@homelab/design-system-react";
   ```

A part gives its own elements all of their look. The app gives the text, the
ground and the room around them
([What the host gives](../kit/README.md#what-the-host-gives)):

| The app gives | Without it |
| --- | --- |
| `container: page / inline-size` on an element around the `Page`, or around a Foot that stands alone | Each part keeps its narrow layout on a wide page |
| `--section-gap` on an element around a Foot that is not in a `Page` | The Foot has no space above it |
| `font-family`, `font-size` and `line-height`, and `var(--ink)` on `var(--ground)` | The words have the font and the colour of the app |
| `img-src data:` in its content policy | A state has no mark |
| The styles of Astryx, when it has them, before the import of this package | A layer that is named later wins, so the reset of Astryx takes the line of a link away |

A rule of the app with no cascade layer wins over the package. So the app has no
rule of its own for the classes of the kit in the markup of a part, such as
`state`, `foot`, `page`, `section`, `stat`, `value`, `figure`, `source`, `chart`
and `grid`.

## Rules

- **Imports.** The token source, the tools, the kit and the check read nothing
  from `react/` or `astryx/`. This package reads nothing from `astryx/`, and
  `react` is its only dependency.
- **Look.** `src/parts.css` is one [block](../kit/README.md#blocks) of the kit
  and nothing else. The source has no colour, no font and no `style`, with one
  exception: `Page` sets the custom properties `--sheet` and `--arrive`. If a look
  is wrong, repair the kit and write the block again.
- **Strokes.** `src/strokes.ts` and `src/count.ts` follow `plotted.js` of the kit.
  Change a stroke or a time there first.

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
| `:browser_test` | A picture of the parts differs from the picture of the plain markup with `kit.css` in one pixel, light or dark, at 390 px and for a story also at 1180 px. Two states have the same mark. The frames of two charts of an app do not line up. A link or a margin of the Foot loses its look in a page with no reset or with the reset of Astryx. A figure or a number draws at a wrong time, draws two times, or has other strokes than the kit. A block arrives after the first arrival |
| `:style_block_test` | The block differs from the sources of the kit |
| `:typecheck` | The types are wrong, or a state that does not exist compiles |
