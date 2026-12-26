// The parts of the tests: the plain markup of the kit, and the same as React.
import { useLayoutEffect, useMemo, useRef, useState } from "react";
import {
  type Fact,
  Figure,
  Foot,
  Grid,
  Hero,
  Mark,
  Page,
  Row,
  Rows,
  Section,
  Sheet,
  type SheetProps,
  State,
  type Stat,
  Stats,
  type Strokes,
  type UnitItem,
  UnitPlot,
  type UnitPlotProps,
  useDraw,
} from "../src/index.ts";
import type { StateKey } from "../src/states.ts";
import { UNIT_STATES, unitItems } from "../../kit/test/units-page.mjs";

export const stateMarkup = (key: string, word: string) =>
  `<span class="state" data-state="${key}">${word}</span>`;

export const FOOT_MARKUP =
  '<footer class="foot"><dl class="prov">' +
  '<div><dt>Source</dt><dd><a href="#runs">The list of runs</a></dd></div>' +
  "<div><dt>Metric</dt><dd>Runs that ended, of 1,204 started</dd></div>" +
  '<div><dt>As of</dt><dd><time datetime="2026-12-22">22 December 2026</time></dd></div>' +
  "<div><dt>Author</dt><dd>Night crew</dd></div>" +
  "</dl></footer>";

export const FACTS: Fact[] = [
  { name: "Source", value: <a href="#runs">The list of runs</a> },
  { name: "Metric", value: "Runs that ended, of 1,204 started" },
  {
    name: "As of",
    value: <time dateTime="2026-12-22">22 December 2026</time>,
  },
  { name: "Author", value: "Night crew" },
];

/** A page has each state in a line of its own, then the Foot. */
export const plainParts = (states: [string, string][]) =>
  states.map((state) => `<div>${stateMarkup(...state)}</div>`).join("") +
  FOOT_MARKUP;

export const ReactParts = ({ states }: { states: StateKey[] }) => (
  <>
    {states.map((state) => (
      <div key={state}>
        <State state={state} />
      </div>
    ))}
    <Foot facts={FACTS} />
  </>
);

/** The drawing that the script of the kit made from a table: its form, and the
 * markup inside `div.chart`. */
export interface Drawing {
  type: string;
  html: string;
}

/** A table of the kit with its chart form. */
const table = (
  attributes: string,
  heads: string[],
  rows: [name: string, date: string, ...cells: number[]][],
) =>
  `<table class="table" ${attributes}><caption>Runs</caption>` +
  `<thead><tr><th scope="col">Week</th>${heads.map((head) => `<th scope="col" class="num" data-label="${head}">${head}</th>`).join("")}</tr></thead>` +
  `<tbody>${rows.map(([name, date, ...cells]) => `<tr data-at="${date}"><th scope="row">${name}</th>${cells.map((cell) => `<td class="num">${cell}</td>`).join("")}</tr>`).join("")}</tbody></table>`;

/** The charts of the story, as the tables that the kit draws. */
export const TABLES = [
  table(
    'data-chart="line" data-target="1.5"',
    ["Rounds"],
    [
      ["W47", "2026-11-16", 2.6],
      ["W48", "2026-11-23", 2.1],
      ["W49", "2026-11-30", 1.9],
      ["W50", "2026-12-07", 1.7],
      ["W51", "2026-12-14", 1.4],
    ],
  ),
  table(
    'data-chart="bars" data-focal-at="W51"',
    ["Merged"],
    [
      ["W48", "2026-11-23", 96],
      ["W49", "2026-11-30", 117],
      ["W50", "2026-12-07", 125],
      ["W51", "2026-12-14", 148],
    ],
  ),
  table(
    'data-chart="hbars" data-focal="Lock file" data-unit="h"',
    ["Hours"],
    [
      ["Lock file", "2026-12-14", 6.2],
      ["Flaky tests", "2026-12-14", 2.1],
      ["Rebases", "2026-12-14", 0.9],
    ],
  ),
];

const figureMarkup = (claim: string, chart: string, source: string) =>
  `<figure class="figure"><figcaption class="claim">${claim}</figcaption>${chart}<p class="source">${source}</p></figure>`;

/** A story page of the kit. `charts` are the tables, or what the kit made of
 * them. */
export const storyMarkup = (charts: string[]) =>
  '<div class="page" data-motion="plotted">' +
  '<header class="hero"><p class="kicker"><span class="kicker-name">Weekly report</span>' +
  '<span class="kicker-rev">rev <time datetime="2026-12-22">22 Dec</time></span></p>' +
  "<h1><em>148 runs</em> merged; review rounds fell to <em>1.4 per run</em></h1>" +
  '<p class="lede">Review met its target for the first time in five weeks.</p>' +
  '<dl class="meta"><div><dt>Period</dt><dd>14–20 Dec 2026</dd></div>' +
  '<div><dt>State</dt><dd><span class="state" data-state="shipped">Shipped</span></dd></div></dl></header>' +
  '<section class="section" id="numbers"><div class="section-head"><h2>By the numbers</h2><span class="head-fact">against last week</span></div>' +
  '<div class="section-body"><dl class="stats">' +
  '<div class="stat lead"><dt>Runs merged</dt><dd class="value">148</dd><dd class="delta">+23 on last week</dd></div>' +
  '<div class="stat"><dt>Median review rounds</dt><dd class="value">1.4</dd><dd class="delta">−0.3, better</dd></div>' +
  '<div class="stat"><dt>Queue ejections</dt><dd class="value">19</dd></div></dl>' +
  figureMarkup(
    "Review rounds fell <em>under the 1.5 target</em> in week 51",
    charts[0] ?? "",
    'Source: <a href="#runs">the list of runs</a> · Median review rounds · Weeks 47–51, 2026',
  ) +
  '</div></section><section class="section"><div class="section-head"><h2>Merges and the queue</h2></div>' +
  '<div class="section-body"><div class="grid two">' +
  figureMarkup(
    "<em>148 runs</em> merged in week 51, the most of the four weeks in this report",
    charts[1] ?? "",
    "Source: the list of runs · Merged runs · 2026",
  ) +
  figureMarkup(
    "One lock file cost <em>6.2 of 9.2 hours</em>",
    charts[2] ?? "",
    "Source: the list of runs · Hours lost · 2026",
  ) +
  `</div><p>The lock file has its own build now.</p></div></section>${FOOT_MARKUP}</div>`;

/** A chart of the kit in a React page: the marks, and no script of the kit. */
export const KitChart = ({ type, html }: Drawing) => (
  <div
    className="chart"
    data-type={type}
    dangerouslySetInnerHTML={{ __html: html }}
  />
);

/** The same page as React. */
export const Story = ({
  charts,
  sheet,
}: {
  charts: Drawing[];
  sheet?: string;
}) => {
  const [line, columns, ranked] = charts.map((chart, i) => (
    <KitChart key={i} {...chart} />
  ));
  return (
    <Page motion="plotted" sheet={sheet}>
      <Hero
        kicker={{
          name: "Weekly report",
          note: (
            <>
              rev <time dateTime="2026-12-22">22 Dec</time>
            </>
          ),
        }}
        title={
          <>
            <Mark>148 runs</Mark> merged; review rounds fell to{" "}
            <Mark>1.4 per run</Mark>
          </>
        }
        lede="Review met its target for the first time in five weeks."
        facts={[
          { name: "Period", value: "14–20 Dec 2026" },
          { name: "State", value: <State state="shipped" /> },
        ]}
      />
      <Section title="By the numbers" fact="against last week" id="numbers">
        <Stats
          numbers={[
            {
              name: "Runs merged",
              value: "148",
              delta: "+23 on last week",
              lead: true,
            },
            {
              name: "Median review rounds",
              value: "1.4",
              delta: "−0.3, better",
            },
            { name: "Queue ejections", value: "19" },
          ]}
        />
        <Figure
          claim={
            <>
              Review rounds fell <Mark>under the 1.5 target</Mark> in week 51
            </>
          }
          source={
            <>
              Source: <a href="#runs">the list of runs</a> · Median review
              rounds · Weeks 47–51, 2026
            </>
          }
        >
          {line}
        </Figure>
      </Section>
      <Section title="Merges and the queue">
        <Grid>
          <Figure
            claim={
              <>
                <Mark>148 runs</Mark> merged in week 51, the most of the four
                weeks in this report
              </>
            }
            source="Source: the list of runs · Merged runs · 2026"
          >
            {columns}
          </Figure>
          <Figure
            claim={
              <>
                One lock file cost <Mark>6.2 of 9.2 hours</Mark>
              </>
            }
            source="Source: the list of runs · Hours lost · 2026"
          >
            {ranked}
          </Figure>
        </Grid>
        <p>The lock file has its own build now.</p>
      </Section>
      <Foot facts={FACTS} />
    </Page>
  );
};

/** One figure of a page, for the tests of the draw. */
export interface SceneProps {
  level?: "quiet" | "plotted";
  /** The figure starts under the first screen. */
  below?: boolean;
  /** A chart of the kit. With `false` its figure is not there yet. */
  chart?: Drawing | false;
  /** Shows a chart of the app that has its own strokes. */
  own?: boolean;
  /** The values of the key numbers. */
  values?: readonly [string, string, string?, string?];
  /** The paragraphs of the first section. */
  words?: string[];
  onPress?: () => void;
}

const ownStrokes: Strokes = (part, { out }) =>
  [...part.children].map((mark, i) => ({
    mark,
    frames: { opacity: [0, 1] },
    time: 300,
    delay: i * 100,
    easing: out,
  }));
function OwnChart() {
  const ref = useDraw<HTMLUListElement>(ownStrokes);
  return (
    <ul className="own" ref={ref}>
      <li>One</li>
      <li>Two</li>
    </ul>
  );
}

const statOf = (value: string, i: number): Stat => ({
  name: `Number ${i + 1}`,
  value,
});

export const Scene = ({
  level,
  below,
  chart,
  own,
  values,
  words,
  onPress,
}: SceneProps) => {
  const text = {
    claim: (
      <>
        The number is <Mark>12</Mark>
      </>
    ),
    source: "Source: planted",
  };
  return (
    <Page motion={level}>
      {words && (
        <Section title="Words">
          {words.map((each) => (
            <p key={each}>{each}</p>
          ))}
        </Section>
      )}
      {below && <div className="room" />}
      {values && (
        <Stats
          numbers={[
            statOf(values[0], 0),
            statOf(values[1], 1),
            values[2] === undefined ? undefined : statOf(values[2], 2),
            values[3] === undefined ? undefined : statOf(values[3], 3),
          ]}
        />
      )}
      {own ? (
        <Figure {...text} chart={<OwnChart />} />
      ) : (
        chart !== false && (
          <div onPointerDown={onPress}>
            <Figure {...text}>{chart && <KitChart {...chart} />}</Figure>
          </div>
        )
      )}
      <div className="room" />
    </Page>
  );
};

/** A unit plot of a page, for its tests. */
export interface UnitsProps extends Pick<
  UnitPlotProps,
  "leads" | "dense" | "onOpen"
> {
  /** The length of an invented list. */
  count: number;
  /** What stands in place of some items, by their index. */
  other?: Record<number, Partial<UnitItem>>;
  level?: SceneProps["level"];
  /** The plot starts under the first screen. */
  below?: boolean;
}
const LISTS = new Map<number, UnitItem[]>();
export const unitList = (count: number): UnitItem[] => {
  const list = LISTS.get(count) ?? (unitItems(count) as UnitItem[]);
  LISTS.set(count, list);
  return list;
};
const KEY = UNIT_STATES.map(([state = "", name = ""]) => ({
  state: state as StateKey,
  name,
}));
const NOUN = { one: "issue", many: "issues" };
export const Units = ({ count, other, level, below, ...given }: UnitsProps) => {
  const items = useMemo(
    () =>
      other
        ? unitList(count).map((item, i) => ({ ...item, ...other[i] }))
        : unitList(count),
    [count, other],
  );
  const shipped = items.filter(({ state }) => state === "shipped").length;
  return (
    <Page motion={level}>
      {below && <div className="room" />}
      <Section title="The project" fact="one square each">
        <UnitPlot
          {...given}
          claim={
            <>
              <b>73%</b> {shipped} shipped of {items.length} issues
            </>
          }
          source="One square for each issue, oldest first, newest on the right."
          hint="Touch a square to read its issue."
          items={items}
          states={KEY}
          noun={NOUN}
        />
      </Section>
      <div className="room" />
    </Page>
  );
};

/** A chart that an app draws, as wide as its place: the drawing has a width in
 * px, as in a chart library that measures its parent. */
export function AppChart({ height }: { height: number }) {
  const place = useRef<HTMLDivElement>(null);
  const [width, setWidth] = useState(0);
  useLayoutEffect(() => {
    const parent = place.current;
    if (!parent) return;
    const eye = new ResizeObserver(() => setWidth(parent.clientWidth));
    eye.observe(parent);
    setWidth(parent.clientWidth);
    return () => eye.disconnect();
  }, []);
  return (
    <div ref={place}>
      <AppDrawing width={width} height={height} />
    </div>
  );
}
export const AppDrawing = ({ width = 0, height = 0 }) => (
  <svg width={width} height={height} display="block" fill="currentColor">
    {[0.4, 0.7, 1].map((share, i) => (
      <rect
        key={share}
        x={(i * width) / 3}
        y={height * (1 - share)}
        width={width / 4}
        height={height * share}
      />
    ))}
  </svg>
);

const PAIR = [
  {
    claim: "Half of the runs merge in a day, and the longest one needs a week",
    source: "Source: planted · Hours · 2026",
    height: 220,
  },
  {
    claim: "Three runs failed",
    source: "Source: planted · Runs that failed, of the 148 that ended · 2026",
    height: 140,
  },
];
/** Two figures side by side, each with a chart of the app. */
export const Pair = ({ framed = true }: { framed?: boolean }) => (
  <Page>
    <Section title="Two charts of the app">
      <Grid>
        {PAIR.map(({ height, ...text }) =>
          framed ? (
            <Figure
              key={height}
              {...text}
              chart={<AppChart height={height} />}
            />
          ) : (
            <Figure key={height} {...text}>
              <AppChart height={height} />
            </Figure>
          ),
        )}
      </Grid>
    </Section>
  </Page>
);
/** The same in the plain markup of the kit. `drawings` are the charts. */
export const pairMarkup = (drawings: string[]) =>
  '<div class="page"><section class="section"><div class="section-head"><h2>Two charts of the app</h2></div>' +
  `<div class="section-body"><div class="grid two">${PAIR.map(
    ({ claim, source }, i) =>
      figureMarkup(
        claim,
        `<div class="chart"><div class="chart-plot">${drawings[i] ?? ""}</div></div>`,
        source,
      ),
  ).join("")}</div></div></section></div>`;

/** The list and the sheet of `kit/test/sheet-page.mjs`. */
const ITEMS = [
  ["running", "JOB-140", "Healer: retry a dead session"],
  ["review", "JOB-139", "Cache: drop the entries that nobody read for a week"],
  ["blocked", "JOB-138", "Planner: read the calendar of the night crew"],
  ["queued", "JOB-137", "Queue: show why a change left"],
] as const;

const nothing = () => {};
export const ReactRows = () => (
  <Rows label="Work">
    {ITEMS.map(([state, id, title]) => (
      <Row
        key={id}
        href={`#${id}`}
        state={state}
        id={id}
        title={title}
        facts="opened 25 Nov, night crew"
        onOpen={nothing}
      />
    ))}
  </Rows>
);

export const ReactSheet = (more: Partial<SheetProps>) => (
  <Sheet
    open
    onClose={nothing}
    state="blocked"
    id="JOB-138"
    title="Planner: read the calendar of the night crew"
    facts="opened 25 Nov, night crew"
    back="Back to Work"
    route={[
      { name: "Queue", state: "done" },
      { name: "Working", state: "now" },
      { name: "Review", state: "next" },
    ]}
    onPrevious={nothing}
    {...more}
  >
    <dl className="spec">
      <div>
        <dt>Checks</dt>
        <dd>12 of 12 passed</dd>
      </div>
      <div>
        <dt>Branch</dt>
        <dd>night-crew</dd>
      </div>
    </dl>
    <p>
      The planner read <a href="#calendar">the calendar</a> of the night crew
      two times.
    </p>
    <ul>
      <li>
        It waits for <a href="#answer">an answer</a> now
      </li>
      <li>The next look is in one hour</li>
    </ul>
    <div className="actions">
      <button type="button" className="btn primary">
        Stop the work
      </button>
    </div>
  </Sheet>
);
