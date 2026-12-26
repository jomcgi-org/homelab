# React parts

The pieces of the [kit](../kit/README.md) that a React page needs and that
Astryx does not have: `State`, `Foot`, `UnitPlot`, the parts of a story page,
`Meter`, `Rows` with `Row`, `Sheet`, `Callout`, `Part`, `Flow` with its `Key`, and `Table`. One import gives the markup of the kit and its
look. The [Factory pages](../../../jomcgi-site/README.md) use `State`.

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
nothing else. `Callout` takes only its tone and its content.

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
  actions={[
    { name: "See the work", href: "/work" },
    { name: "Numbers", href: "#numbers" },
  ]}
/>
```

`actions` are the ways on, under the sheet. The first one is the main button, and
one or two links can follow it.

## Mark

A key number in the title of a `Hero` or in the claim of a `Figure`. The kit
draws the marker under it in these two places only.

```tsx
<Mark>1.4 per PR</Mark>
```

## Count

A number in text that rolls once at Plotted. It goes in a `Mark`, in the title of a
`Hero` or in a number of `Stats`, and it has the times of the kit.

```tsx
<Mark>
  <Count>1,367</Count> issues
</Mark>
```

Its child is the text that the reader sees, and the app writes the separator. A
screen reader gets that text at each moment. The number stands still below Plotted,
with less motion, with no script, and when the reader saw it before the script.

## Stats

One to four key numbers, and the first one can lead. A value has at most nine
characters, and the lead has at most seven. A link in a name or in a change has a
target of 44 px on a phone.

```tsx
<Stats
  numbers={[
    { name: "PRs merged", value: "148", delta: "+23 on last week", lead: true },
    { name: "Review rounds", value: "1.4" },
  ]}
/>
```

In a `Page` with `motion="plotted"`, each number that is a text rolls once to its value, with the
times and the rules of [Count](../kit/README.md#motion). The value is in the
markup from the start, for a reader with no script and for a screen reader.

## Section

A chapter with its head line. The kit counts the chapters of a `Page`: A1, A2. The
`id` goes on the name of the chapter, and not on the root. A link to it moves the
focus to the name, and an app that scrolls by script calls `focus()` on it.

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
  comment="The night crew closed the old gate."
  source="Source: the list of runs · Median rounds · Weeks 47 to 51, 2026"
  chart={<RoundsChart />}
/>
```

`comment` is one sentence about the finding, between the claim and the chart.

A chart of the kit has its frame already, so it goes in as a child: a whole
`div.chart` with its `data-type`. It draws once at Plotted. A chart in `chart`
draws when the app gives it a draw ([The draw](#the-draw)), and answers a touch
when its marks say their rows ([The answer](#the-answer)).

## Meter

How much of a whole is in use. Up to 40 units it has one cell for each, and over
that one bar. It fills once at Plotted. The words are its text for a screen reader,
so write the value and the unit in them.

```tsx
<Meter value={22} max={30} unit="slots">
  <b>22 of 30</b> slots in use, 8 free
</Meter>
```

With a value that is not between 0 and `max` it shows only its words.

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

## UnitPlot

One square for each item of a list, oldest first. A reader peeks at a square,
holds it, and goes from there to the page of its item. The bound of the grid, the
marks and the states are in
[Unit plot](../kit/README.md#unit-plot) of the kit.

```tsx
<UnitPlot
  claim={
    <>
      <b>73%</b> 998 shipped of 1,367 issues
    </>
  }
  source="One square for each issue, oldest first, newest on the right."
  hint="Touch a square to read its issue."
  items={[
    {
      id: "JOB-12",
      state: "shipped",
      title: "Queue: count the long list",
      href: "/issues/JOB-12",
      facts: ["opened 14 Nov", "merged 15 Nov"],
    },
  ]}
  states={[
    { state: "running", name: "Working" },
    { state: "shipped", name: "Shipped" },
  ]}
  noun={{ one: "issue", many: "issues" }}
  onOpen={(id, link) => openSheet(id, link)}
/>
```

- **Order.** The app gives the oldest item first. The part reads no date.
- **Counts.** A count has a comma at each thousand, on a server and in each
  browser. The app writes its claim the same way.
- **Facts.** The answer has room for the first two. The list has each one.
- **`leads`.** With `"shipped"` the shipped work has the leading colour, for a
  story. With `"open"` the open work has it, for a console.
- **`dense`.** The grid is 130 px high at most, also on a phone.
- **`links` and `onHold`.** The items that an item names: the next section.
- **`onOpen`.** It gets the id and the link that the reader pressed. A press with a
  modifier key or the middle button goes to the address, as on each link. With no
  `onOpen` the link is a plain link, and so is each link of the list.
- **Keys.** The plot is one stop of the Tab key. Up and Down go to the item
  before and after, Left and Right to the next column, Home and End to the two
  ends. Enter opens the held item, and Escape releases it.
- **One answer.** The plot shares the one answer of the page with each chart that
  answers: [The answer](#the-answer).
- **Elements.** Each state is one path, so 20,000 items have as many elements as
  5,000. The lines of the list come when the reader opens it.
- **A page of the server.** The markup has the table and the list. The script puts
  the grid in the place of the table, so the page under it moves.
- **A screen reader.** The claim names the plot, the table has the counts, and a
  live region says the held item. It is silent for a peek.
- **The draw.** One clip draws the grid from the oldest square in 700 ms. In a grid
  that scrolls it draws the part in view.

### The thread

A held item shows its linked items: the look, the bound and the row are in
[The thread](../kit/README.md#the-thread) of the kit. `links` has the ids that an
item names, by its id.

An app that knows each link gives them all. An app that must read an item first
gives them after the hold:

```tsx
const [links, setLinks] = useState<ReadonlyMap<string, readonly string[]>>(
  new Map(),
);
const held = useRef<string>(undefined);

<UnitPlot
  {...plot}
  links={links}
  onHold={async (id) => {
    held.current = id;
    setLinks(new Map());
    if (id === undefined) return;
    const names = await readLinks(id).catch(() => []);
    if (held.current === id) setLinks(new Map([[id, names]]));
  }}
/>;
```

```mermaid
sequenceDiagram
  participant Reader
  participant UnitPlot
  participant App
  Reader->>UnitPlot: holds JOB-12
  UnitPlot->>Reader: the ring and the answer, at once
  UnitPlot->>App: onHold("JOB-12")
  App->>UnitPlot: links with an entry for JOB-12
  UnitPlot->>Reader: the lines, the row and the count
```

- **No entry.** The links are not known yet. The page says nothing about that. An
  empty list says that the item has no links, so give one also after a failure.
- **A late answer.** The app drops an answer for an item that the reader holds no
  more.
- **`onHold`.** It gets the id at the start of each hold, and `undefined` at a
  release. A peek does not call it.
- **The room.** With `links` the answer has room for the row, before and after the
  links come. With no `links` it has no such room.
- **A new hold.** The lines draw at the start of each hold, also at a second hold of
  the same item. New data with the same links draws nothing again, and the row
  stays where the reader put it.
- **A narrow phone.** On a page 320 px wide, "12 of 40 linked" can break its line.

## Callout

A note that stands out of the text, such as a limit or a warning. The tone is
`note`, `good`, `warn` or `bad`. The title is the word for the tone, because a
colour never says it alone.

```tsx
<Callout tone="warn" title="Watch">
  The log of one week is not there.
</Callout>
```

## Part

A chapter or a figure that says the state of its data: it loads, there is none, it
is late, or it did not come. [Data states](../kit/README.md#data-states) of the kit
has the diagram, the words and what each piece shows.

```tsx
const [state, setState] = useState<PartState>({ load: "loading" });

<Part
  name="work"
  title="Work"
  fact="at this moment"
  why="No item is in work."
  {...state}
  at="2026-12-22T09:08Z"
  fresh="PT15M"
  onRetry={() => {
    setState({ load: "loading" });
    void read();
  }}
>
  <Rows label="Work">{rows}</Rows>
</Part>;
```

| Prop | It says |
| --- | --- |
| `name` | The name of the part, for `data-part` |
| `load` | `loading`, `empty` or `failed`. Without it the part has its data |
| `why` | What is not there, and why. An empty part needs it, and it can be there from the start |
| `cause` | With `failed`: `offline`, `timeout`, `access`, `missing` or `source`. Without it the part says that the cause is not known |
| `at`, `fresh` | The time of the data with its zone, and how long it stays fresh, such as `PT15M`, `PT1H` or `P7D`. `at` needs `fresh` |
| `onRetry` | Loads the data again. With it a part that failed has the button "Try again" |

With `title` the part is a chapter, with the props of [Section](#section). With
`source` it is a figure, with `claim`, `comment` and `chart` of
[Figure](#figure).

- **While it loads.** Give `Stats` its names with `""` for each value and each
  change, and `Rows` as many `<li className="row" />` as the list shows first. Then
  nothing moves when the data comes.
- **A chart.** The part takes `chart` out of the page while it has no data. The
  frame keeps the height of the last drawing. With its data the chart answers as in
  a `Figure` ([The answer](#the-answer)). A held answer goes when the part loads
  again, and new data does not bring it back.
- **A figure in a chapter.** Give the figure a `Part` of its own. A `Figure` in a
  chapter with no data keeps its chart, and the message stands over it.
- **Try again.** The focus goes to the part, because the button goes. The count of
  tries goes up at each new `failed`. So show `loading` between two failures: React
  shows only the last of two states that an app sets at the same time.
- **Data with no types.** A value that the part cannot read writes one error on the
  console. It hides no data, and a code of the server never shows.
- **A page of the server.** It has the place of each part and no word of its state.
  The script adds the word.
- **Not here.** The board, the age of a date in the text, the events `kit:state` and
  `kit:retry`, and the moves Settle and Wash.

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
[`plotted.js`](../kit/README.md#motion). `useMarks` gives them to an SVG chart that
the app draws. Give each mark its name, and put the ref around the chart:

```tsx
function Merges({ weeks }: { weeks: Week[] }) {
  return (
    <div ref={useMarks<HTMLDivElement>()}>
      <svg>
        {weeks.map(({ x, y, height }) => (
          <rect key={x} data-mark="column" x={x} y={y} height={height} />
        ))}
      </svg>
    </div>
  );
}
```

| `data-mark` | The draw |
| --- | --- |
| `column` | Grows from its foot, from the left to the right |
| `row` | Grows from its left end, from the top down |
| `line` | The pen draws it. A part that starts after the last one goes on with the same line, over the gap |
| `point` | Grows when the pen gets to it |
| `value` | Fades in when its column, its row or its place on the line is there |

A mark with no name stands from the first frame, such as an axis. Over 100 marks,
one clip shows them all in 700 ms.

`useDraw` is for a chart with another form. It takes a function that reads the
marks from the page and returns their strokes, and it gives the ref of the part:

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

## The answer

A chart in `chart` of a `Figure` or a `Part` answers a finger, a mouse and the arrow
keys as a chart of the kit. [Touch](../kit/README.md#touch) has the peek, the hold and the
release. The app calls nothing. The part needs two things in `chart`:

1. A `table`. The answer has the texts of its cells and of its column heads, and no
   other number. A table in an element with `aria-hidden="true"` does not count, so
   give a chart of Astryx that attribute.
2. An SVG with marks that say their row of the table.

```tsx
<Figure
  claim="Merges rose for four weeks"
  source="Source: the list of merges"
  chart={
    <>
      <svg aria-hidden="true">
        {weeks.map(({ x, y, height, merged }, i) =>
          merged === null ? (
            <circle key={x} data-mark="place" data-index={i} cx={x} cy={0} />
          ) : (
            <rect key={x} data-mark="column" data-index={i} x={x} y={y} />
          ),
        )}
        <line data-mark="floor" x2="100%" y1={floor} y2={floor} />
      </svg>
      <WeeksTable weeks={weeks} />
    </>
  }
/>
```

| Name | It says |
| --- | --- |
| `data-mark="column"`, `"point"` | A mark of its row. A point gets a ring |
| `data-mark="row"` | A bar of a ranked list. The rows go down, and the own row keeps its ink, also as a `tr` with `data-own` |
| `data-mark="place"` | Where a row stands that has no mark of its own. It gets a small ring when its cell has a number, and only the hair at a gap |
| `data-mark="floor"` | The axis. The hair ends there and stands on the grid, under the marks. Without it the hair ends at the foot of the columns |
| `data-index` | The row of the table body, from 0. A mark without it is in no answer |
| `data-series` | The column of the table after the names, from 0. The first one can leave it out |
| `data-role` | `focal`, `comparison` or `ink`: the hue of the ring and of the mark in the box |

- **The name.** The claim names the plot for a screen reader, and a live region
  says a held answer. The SVG has `aria-hidden`, and the table is the full text.
- **A date.** A row can have `data-at` or a `time`. Two rows with one name are then
  two rows in new data.
- **New marks.** The answer reads the marks again when the app changes them or when
  the plot changes its size, and it stays at its row. The SVG keeps its nodes: the
  part adds the hair, the rings and the box, and takes them away.
- **Another role.** A mark can have a role of the app. Its ring is a `circle` with
  this role and no `data-mark`, and its mark in the box is a `rect` with it in
  `[data-answer]`. The app gives the two their colour.
- **A rule for `text`.** A rule of the app for each `text` of the SVG also takes the
  words of the box. Leave `[data-answer]`, the group around the box, out of it.
- **Bars in a table.** They are the table, so they do not answer.
- **With a `UnitPlot`.** The charts and the unit plots of a page share one answer.
  A hold in one part, also by a key, releases the hold of another part. While a
  part holds, no part peeks, and one live region speaks. A finger that slides over
  a unit plot peeks, so the slide first releases the hold. When the browser takes a
  drag in one of the parts, the answer before it comes back, and a held square has
  its thread again. `useTurn` and `takeTurn` in `src/answers.ts` are the turn of a
  part that draws its own answers.
- **In a modal dialog.** The live region of the charts is in `body`, which is inert
  behind a modal `dialog`. So a held answer of a chart in such a dialog is not
  spoken.
- **Not here.** A line with a range, and small multiples.

## Figures in ready HTML

`useFigures` gives each figure in ready HTML the draw and the answer of a `Figure`,
for a page such as a post that the build makes from markdown. Put its ref on the
element that holds the HTML, and no `Figure` of React in that element:

```tsx
function Post({ html }: { html: string }) {
  return (
    <div
      ref={useFigures<HTMLDivElement>()}
      dangerouslySetInnerHTML={{ __html: html }}
    />
  );
}
```

The hook makes no chart from a table, so the build writes the SVG. This is the
contract for one figure:

```html
<figure class="figure">
  <figcaption class="claim">Merges rose for four weeks</figcaption>
  <div class="chart">
    <div class="chart-plot">
      <svg aria-hidden="true" width="320" height="170">
        <rect data-mark="column" data-index="0" data-role="focal" />
        <line data-mark="floor" x2="320" y1="150" y2="150" />
      </svg>
      <table class="table">
        <thead><tr><th>Week</th><th>Merges</th></tr></thead>
        <tbody><tr><th>Week 49</th><td>31</td></tr></tbody>
      </table>
    </div>
  </div>
  <p class="source">Source: the list of merges</p>
</figure>
```

| The figure needs | For |
| --- | --- |
| `figure.figure` with one `div.chart` | The hook to find it. The draw starts at 35% of this frame |
| An `svg` in the frame, with a `data-mark` and a `data-index` on each mark of a row | The draw and the answer. The names are those of [The answer](#the-answer) and [The draw](#the-draw) |
| `data-mark` only on elements of an SVG, and `"line"` only on a `path`, a `line` or another shape | The draw |
| A `table` with a row in its `tbody`, and not in `aria-hidden="true"` | The texts of the answer |

The build also writes `div.chart-plot` in the frame: the finger, the pointer and
the focus work on it, and without it on the whole frame. `.claim` is the name of the
plot for a screen reader. The site lets no `style` attribute in, so the HTML has
none.

- **A chart of the kit.** `div.chart` has its `data-type` and the drawing of the
  kit. It draws with the strokes of the kit, also with no named mark. It answers
  when its marks have the names too.
- **A figure that misses a thing** stays as it is: a whole figure that does not draw
  or answer. In a development build the console has one line for it: its claim and
  what it misses. A production build says nothing.
- **New HTML.** The hook lets go of each figure that is gone, and a held answer in
  it ends. Each new figure draws once and answers. New HTML has new figures, so the
  same post with other data draws again.
- **A page of the server.** The HTML is whole with no script. A figure that was in
  the window when the browser painted does not draw.

## Rows and the sheet

A row is a link to its item. With `onOpen` a plain click, Enter and Space open
the item over the list instead. A click with a modifier key or with the middle
button follows the link, so the reader gets a new tab. A row with children is a
fold, and a row with no `href` and no children is a line. The mark at its end
[says what a press does](../kit/README.md#rows-and-the-sheet), and a line has none.

```tsx
<Rows label="Work in progress">
  <Row
    href="/work/HOME-12"
    state="review"
    id="HOME-12"
    title="Show why a change left the queue"
    facts="opened 2 Dec"
    onOpen={(row) => open("HOME-12", row)}
  />
</Rows>
<Sheet
  open={item !== undefined}
  onClose={close}
  origin={row}
  state="review"
  id="HOME-12"
  title="Show why a change left the queue"
  back="Back to Work"
  route={[
    { name: "Queue", state: "done" },
    { name: "Review", state: "now" },
    { name: "Shipped", state: "next" },
  ]}
  onPrevious={before}
  onNext={after}
>
  The body
</Sheet>
```

A row needs only its title, so it can be a project, a post or a model:

| Prop | What it gives | Example |
| --- | --- | --- |
| No `state`, no `id` | The row has no empty place for them, and a `Sheet` too | `<Row href="/notes" title="Notes" facts="38 posts" />` |
| `tag` | A mark or a word of the page in the place of the state. The types refuse both in one row | `<Row href="/crew" tag="Live" title="Night crew" />` |
| Children | A fold: the body opens under the row, also with no script. `open` opens it at the start. The types refuse a fold with an `href` | `<Row title="Old hub" facts="2021 to 2024"><p>It ran in one room.</p></Row>` |
| `bar` | The number of a ranked list as text, and its bar from zero. `max` is the largest number of the list. `focal` marks the row of the claim | `<Row title="Kestrel" bar={{ value: 1105, max: 1240, text: "1,105", focal: true }} />` |

Some rows of a list can have a state or a key, and other ones not. The titles
start on one line all the same. A `value` that is not from 0 to `max` has no bar,
only its text, so `text` can be "no data".

The [kit README](../kit/README.md#rows-and-the-sheet) has the keys, the drag and
the moves. The package has no router, so the address belongs to the app:

1. `onOpen(row)`: push the address of the item, and keep `row` for `origin`. When
   the first address is one of an item, find its row after the first render.
2. `open`: true while the address is one of an item. Read it again at `popstate`.
3. `onClose`: `history.back()`. If the reader came straight to the address,
   replace it with the address of the list.
4. `onPrevious`, `onNext`: replace the address, and give the new row as `origin`.

`test/app/work.tsx` has these four lines with a history of its own.

- **Keep `Sheet` in the page** while `open` is false. It renders nothing then, but
  it needs its last item for the way back to the row. A `Sheet` that leaves the
  page closes with a cut.
- **The ends of a list.** The bar shows two controls when one of `onPrevious` and
  `onNext` is there. Leave the other one out at an end.
- **`origin`** can be another element, such as a mark of a chart. The sheet then
  grows from its box, with no copy of a row. Without `origin` it fades.
- **`id`** is the key of the item. A new one cuts the content over and scrolls to
  the top. So `Row` and `Sheet` pass only `className` and `aria-*` to their root.
  A `Sheet` with no `id` knows its item by a `title` that is a text, and then by its
  `origin`.
- **Style.** The script sets custom properties with the name `--sheet-*` on the
  dialog, through the CSSOM, and no other style. The server render has no `style`
  attribute.

## Flow

A path through a system: its parts, and what each one does to the next. It goes in
a `Figure` as a child, with its `Key` after it.

```tsx
<Figure claim="Each change passes the push guard" source="Source: the chart">
  <Flow
    parts={[
      { name: "Tracker" },
      { verb: "starts" },
      {
        label: "Sandbox",
        parts: [
          { no: 1, name: "Coder" },
          { verb: "pushes through" },
          { no: 2, name: "Push guard", note: "new", role: "focal" },
        ],
      },
      { verb: "opens" },
      { no: 3, name: "Pull request" },
    ]}
  />
  <Key rows={keyRows} />
</Figure>
```

- **The list.** It starts and ends with a node or a group, and an edge with its verb
  stands between two of them. The types hold this. Give a list that stands in a
  constant the type `FlowPath`.
- **`role`.** One node is `focal`, and its note says why it matters. A node that is
  `future` is not there yet.
- **`no`.** The number of the node in the key. A node that the key does not name has
  none.
- **At most 12 nodes.** The types refuse a longer list. They do not count the nodes
  in the groups. The part shows each node that it gets and cuts none, so divide a
  longer flow into two figures.

## Key

The numbers of a `Flow`, each with its part as a sentence.

```tsx
<Key
  rows={[
    { no: 1, part: "The coder writes the change." },
    {
      no: 2,
      part: (
        <>
          The push guard reads <a href="/rules">the rules</a>.
        </>
      ),
    },
  ]}
/>
```

## Table

Rows of numbers or words, in a box that scrolls when the page is too narrow.

```tsx
<Table
  label="Kinds of work"
  columns={[
    { head: "Work" },
    { head: "Merged PRs", kind: "number", bar: true },
    { head: "Median wait", kind: "number" },
  ]}
  rows={[
    { cells: ["Deps", "1,204", "2 h"], focal: true },
    {
      cells: [
        { text: "Fix", show: (text) => <a href="/fix">{text}</a> },
        "38",
        "4 h",
      ],
    },
  ]}
  sort={{ column: 1, order: "descending" }}
/>
```

- **Cells.** One for each column, and the first one is the name of the row. A cell
  that is missing is empty, and one too many does not show. `kind` is `"number"` or
  `"prose"`, for a sentence.
- **`bar`.** Each number of the column gets a bar from zero, in proportion to the
  largest one. The bar of a `focal` row has the focal hue. With no such row, each bar
  has it. Words in the place of a number stay, with no bar.
- **A number is its text.** A table with a bar or a sort reads the number from the
  text of the cell, as the script of the kit does: `"1,234"`, `"92%"`, `"−3"`. So the
  bar cannot differ from the number that the reader sees. Use one unit in a column.
  For a link or a `State`, give the text and `show`.
- **A fault.** A column with a number under zero, or with no number, has no bars, and
  the console says so.
- **`sort`.** Each head is a button. The first press puts the largest number first, or
  the names from A to Z, and the next one turns the order. A row with no number stays
  last, and equal rows keep the order of `rows`. Give `sort` alone when the order of
  `rows` is no sort. At Quiet and at Plotted the rows slide to their
  new places in 200 ms, as in the [kit](../kit/README.md#motion). A press during the
  move ends it and sorts again.
- **`stack`.** Each row is a record on a narrow page. Then each column after the first
  one needs a `label`, and the table does not sort.
- **The draw.** In a `Page` with `motion="plotted"` the bars draw once, as a chart does
  ([The draw](#the-draw)), when 35% of the table is in the window. A press on the
  table ends the draw.
- **A page of the server.** The markup has the bars and the buttons. With no script the
  table has the order of `rows`, and the buttons do nothing.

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
| A motion level: `motion` of a `Page` around the `Sheet`, or `data-motion` on `html` | The sheet opens and closes with a cut |
| `Sheet` inside the element with `container: page / inline-size`, as `Rows` | The copy of the row has the narrow layout on a wide page |
| A `Page` around the `Sheet`, or `--sheet` on another element around it, such as `"D"` | The bar of the sheet has no letter |
| The styles of Astryx, when it has them, before the import of this package | A layer that is named later wins, so the reset of Astryx takes the line of a link away |

A rule of the app with no cascade layer wins over the package. So the app has no
rule of its own for the classes of the kit in the markup of a part, such as
`state`, `foot`, `page`, `section`, `stat`, `value`, `figure`, `comment`, `source`,
`chart`, `hair`, `ring`, `scrub`, `meter`, `grid`, `row`, `actions`, `btn`, `steps`
and `sheet`. The same is true for `callout`, `load`, `fail`, `why` and `count`, and
for the parts of a row: `row-tag`, `row-number`, `row-bar` and `bar`.
A flow, a key and a table add `flow`, `node`, `edge`, `group`, `key`, `table`, `sort` and `gap`.

## Rules

- **Imports.** The token source, the tools, the kit and the check read nothing
  from `react/` or `astryx/`. This package reads nothing from `astryx/`, and
  `react` is its only dependency.
- **Look.** `src/parts.css` is one [block](../kit/README.md#blocks) of the kit
  and nothing else. The source has no colour, no font and no `style`, with three
  exceptions: `Page` sets the custom properties `--sheet` and `--arrive`,
  `UnitPlot` sets `--unit-view`, and `src/move.ts` sets `--sheet-*` on the dialog.
  If a look is wrong, repair the kit and write the block again.
- **Strokes.** `src/strokes.ts`, `src/marks.ts` and `src/count.ts` follow `plotted.js` of the kit.
  `src/slide.ts` follows the Sort of `motion.js`.
  Change a stroke or a time there first. The kit has no script for the unit plot,
  so its arithmetic and its stroke are in `src/units.ts`.
- **Answers.** `src/answer.ts` and `src/answers.ts` follow `scrub.js` of the kit.
  Change a state, a key or a size there first.
- **Data states.** `src/load.ts` follows `part.js` of the kit, and a test compares
  the words. Change a word or a time there first.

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
| `:browser_test` | A picture of the parts differs from the picture of the plain markup with `kit.css` in one pixel, light or dark, at 390 px and for a story also at 1360 px. Two states have the same mark. The frames of two charts of an app do not line up. A link or a margin of the Foot loses its look in a page with no reset or with the reset of Astryx. A figure, a meter or a number draws at a wrong time, draws two times, or has other strokes than the kit. A named mark of an app draws at a wrong time. A jump to a chapter does not move the focus. A block arrives after the first arrival. |
| `:answers_test` | A chart of an app and the same chart of the kit give another answer to a mouse, a key, a click or a finger, or an answer differs in one pixel at 390 px or 1360 px, light or dark. A page has two answers, or a chart and a unit plot hold or peek at the same time. A held answer leaves its row in new data, or stays on paper. A press does not end the draw first |
| `:figures_test` | A figure in ready HTML and the same `Figure` have another picture, another answer or other strokes at 390 px or 1360 px. It draws two times, or below Plotted. Ready HTML, a figure and a unit plot hold or peek at the same time. A listener or an old figure stays after new HTML or after the end, also in the strict mode of React. A figure that misses a thing changes or makes an error. The hook writes a style |
| `:sheet_test` | At 390 px or 1360 px, the sheet does not open from its row and close back into it: the focus, the keys, the history, the drag, the place of the list, or a move that uses another property |
| `:rows_test` | A picture of a list or of a sheet with no state and no key differs from the kit, light or dark, at 390 px or 1360 px. A list changes under the reset of Astryx. The titles of a list start on two lines. A mark does not say what a press does. A fold does not open with no script. The copy of a row in a move has other columns than its list |
| `:units_test` | The drawing of a unit plot differs from the markup of the kit, or a press, a key or a finger on it has another answer than the kit says |
| `:part_test` | The markup or a picture of a part differs from the kit in a state, light or dark, at 390 px or 1360 px. A word comes at a wrong time of the test clock. "Try again" loses the focus or is lower than 44 px on a phone. A part moves when its data comes. A chart in a part answers a mouse, a finger or a key in another way than in a figure. A picture of a callout differs |
| `:table_test` | A flow, a key or a table differs from the kit after its script: in one pixel at 390 px or 1360 px, light or dark, in the rules of a sort with a mouse or a key, in the slide of its rows, or in the draw of its bars. A reset takes a bar away from its number. React changes a pixel of the page of the server |
| `:style_block_test` | The block differs from the sources of the kit |
| `:typecheck` | The types are wrong, or a state that does not exist compiles |
