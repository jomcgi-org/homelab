// The parts of the tests: the plain markup of the kit, and the same as React.
import { useLayoutEffect, useMemo, useRef, useState } from "react";
import {
  type Fact,
  Count,
  Figure,
  Foot,
  Grid,
  Hero,
  Mark,
  Meter,
  Page,
  Row,
  type RowProps,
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
  useMarks,
  Flow,
  Key,
  Table,
  type TableOrder,
  type TableText,
} from "../src/index.ts";
import type { StateKey } from "../src/states.ts";
import { ROW_LISTS } from "../../kit/test/row-forms.mjs";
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

export const countMarkup = (text: string) =>
  `<span data-roll=""><span>${text}</span></span>`;
/** A meter as the script of the kit draws it, in the numbers of React. */
export const meterMarkup = (value: number, max: number, words: string) => {
  const cells = Array.from(
    { length: max },
    (_, i) =>
      `<rect class="meter-cell" x="${i % 15}" y="${Math.floor(i / 15)}" width="1" height="1"${i < value ? ' data-on=""' : ""}></rect>`,
  );
  const drawing =
    max > 40
      ? `<svg class="meter-svg whole" aria-hidden="true"><rect x="0" y="0" height="100%" class="meter-track" width="100%"></rect><rect x="0" y="0" height="100%" class="bar" data-role="focal" width="${(value / max) * 100}%"></rect></svg>`
      : `<svg class="meter-svg" viewBox="-0.05 -0.05 15.1 ${Math.ceil(max / 15) + 0.1}" aria-hidden="true">${cells.join("")}</svg>`;
  return `<div class="meter" data-value="${value}" data-max="${max}" data-unit="slots">${drawing}<p class="meter-label">${words}</p></div>`;
};

const figureMarkup = (
  claim: string,
  chart: string,
  source: string,
  comment = "",
) =>
  `<figure class="figure"><figcaption class="claim">${claim}</figcaption>${comment && `<p class="comment">${comment}</p>`}${chart}<p class="source">${source}</p></figure>`;

/** A story page of the kit. `charts` are the tables, or what the kit made of
 * them. */
export const storyMarkup = (charts: string[]) =>
  '<div class="page" data-motion="plotted">' +
  '<header class="hero"><p class="kicker"><span class="kicker-name">Weekly report</span>' +
  '<span class="kicker-rev">rev <time datetime="2026-12-22">22 Dec</time></span></p>' +
  `<h1><em>${countMarkup("148")} runs</em> merged; review rounds fell to <em>${countMarkup("1.4")} per run</em></h1>` +
  '<p class="lede">Review met its target for the first time in five weeks.</p>' +
  '<dl class="meta"><div><dt>Period</dt><dd>14–20 Dec 2026</dd></div>' +
  '<div><dt>State</dt><dd><span class="state" data-state="shipped">Shipped</span></dd></div></dl>' +
  '<div class="actions"><a class="btn primary" href="#work">See the work</a><a href="#numbers">Numbers</a></div></header>' +
  '<section class="section"><div class="section-head"><h2 id="numbers" tabindex="-1">By the numbers</h2><span class="head-fact">against last week</span></div>' +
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
    'It has <a href="#build">its own build</a> now.',
  ) +
  `</div>${meterMarkup(22, 30, "<b>22 of 30</b> slots in use, 8 free")}<p>The lock file has its own build now.</p></div></section>${FOOT_MARKUP}</div>`;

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
            <Mark>
              <Count>148</Count> runs
            </Mark>{" "}
            merged; review rounds fell to{" "}
            <Mark>
              <Count>1.4</Count> per run
            </Mark>
          </>
        }
        actions={[
          { name: "See the work", href: "#work" },
          { name: "Numbers", href: "#numbers" },
        ]}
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
            comment={
              <>
                It has <a href="#build">its own build</a> now.
              </>
            }
            source="Source: the list of runs · Hours lost · 2026"
          >
            {ranked}
          </Figure>
        </Grid>
        <Meter value={22} max={30} unit="slots">
          <b>22 of 30</b> slots in use, 8 free
        </Meter>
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
  /** Shows a chart of the app with these marks. */
  marks?: Marked[];
  /** Shows a meter with this value, of 30 or of 300. */
  meter?: number;
  /** The numbers of a title. */
  title?: readonly string[];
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

/** A mark of a chart of an app. */
export interface Marked {
  mark: "column" | "row" | "line" | "point" | "value";
  x: number;
  y: number;
  /** The path of a line. */
  d?: string;
}
/** Its marks stand in a group that moves them, as a chart library does it. */
export function MarkedChart({ marks }: { marks: Marked[] }) {
  return (
    <div ref={useMarks<HTMLDivElement>()}>
      <svg width={320} height={200}>
        <g transform="translate(10 5)">
          {marks.map(({ mark, x, y, d }, i) => {
            const key = { key: i, "data-mark": mark };
            if (mark === "line") return <path {...key} d={d} fill="none" />;
            if (mark === "point")
              return <circle {...key} cx={x} cy={y} r={4} />;
            if (mark === "value")
              return (
                <text {...key} x={x} y={y} textAnchor="middle">
                  1
                </text>
              );
            const size =
              mark === "row"
                ? { x: 0, y: y - 5, width: x, height: 10 }
                : { x: x - 5, y, width: 10, height: 180 - y };
            return <rect {...key} {...size} />;
          })}
        </g>
      </svg>
    </div>
  );
}

/** A chart that an app draws beside its table. The drawing is one of the kit,
 * and its marks have the names of an app. */
export interface Answering {
  claim: string;
  /** The svg, and the table of its numbers. */
  html: string;
}
function AnsweringChart({ html }: { html: string }) {
  const ref = useMarks<HTMLDivElement>();
  return <div ref={ref} dangerouslySetInnerHTML={{ __html: html }} />;
}
export const Answers = ({
  charts,
  level,
}: {
  charts: Answering[];
  level?: SceneProps["level"];
}) => (
  <Page motion={level}>
    {charts.map(({ claim, html }) => (
      <Figure
        key={claim}
        claim={claim}
        source="Source: planted"
        chart={<AnsweringChart html={html} />}
      />
    ))}
  </Page>
);
/** The same in the markup of the kit, which draws the tables itself. */
export const answersMarkup = (charts: { claim: string; table: string }[]) =>
  `<div class="page">${charts
    .map(({ claim, table }) => figureMarkup(claim, table, "Source: planted"))
    .join("")}</div>`;

const statOf = (value: string, i: number): Stat => ({
  name: `Number ${i + 1}`,
  value,
});

export const Scene = ({
  level,
  below,
  chart,
  own,
  marks,
  meter,
  title,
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
      {title && (
        <h1>
          {title.map((number, i) => (
            <Mark key={i}>
              <Count>{number}</Count>
            </Mark>
          ))}
        </h1>
      )}
      {meter !== undefined && (
        <Meter value={meter} max={meter > 30 ? 300 : 30} unit="slots">
          {meter} slots
        </Meter>
      )}
      {marks && <Figure {...text} chart={<MarkedChart marks={marks} />} />}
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
  "leads" | "dense" | "links" | "onHold" | "onOpen"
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
const { format } = new Intl.NumberFormat("en-GB");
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
              <b>73%</b> {format(shipped)} shipped of {format(items.length)}{" "}
              issues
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
/** With `still` a row goes nowhere. */
export const ReactRows = ({ still = false }) => (
  <Rows label="Work">
    {ITEMS.map(([state, id, title]) => {
      const item = { state, id, title, facts: "opened 25 Nov, night crew" };
      return still ? (
        <Row key={id} {...item} />
      ) : (
        <Row key={id} {...item} href={`#${id}`} onOpen={nothing} />
      );
    })}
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
    {more.children}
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

/** A row of `kit/test/row-forms.mjs`. */
interface Listed {
  state?: StateKey;
  tag?: { shape?: string; word: string };
  id?: string;
  title: string;
  facts?: string;
  bar?: RowProps["bar"];
  body?: string;
  links?: string[];
  open?: boolean;
}
const Tag = ({ shape, word }: NonNullable<Listed["tag"]>) => (
  <>
    {shape && (
      <svg width={14} height={14} aria-hidden="true">
        <path fill="currentColor" d={shape} />
      </svg>
    )}
    {word}
  </>
);
export const LIST_NAMES = Object.keys(ROW_LISTS) as (keyof typeof ROW_LISTS)[];
/** The same list as React. */
export function ReactList({ name }: { name: keyof typeof ROW_LISTS }) {
  const { form, rows } = ROW_LISTS[name] as { form: string; rows: Listed[] };
  return (
    <Rows label={name}>
      {rows.map(({ state, tag, body, links, open, ...rest }) => {
        const item = tag
          ? { ...rest, tag: <Tag {...tag} /> }
          : { ...rest, state };
        if (form === "link")
          return <Row key={rest.title} {...item} href="#item" />;
        if (form === "line") return <Row key={rest.title} {...item} />;
        return (
          <Row key={rest.title} {...item} open={open}>
            <p>{body}</p>
            {links && (
              <ul>
                {links.map((words) => (
                  <li key={words}>
                    <a href="#item">{words}</a>
                  </li>
                ))}
              </ul>
            )}
          </Row>
        );
      })}
    </Rows>
  );
}

/** A flow with a boundary and a key, in the markup of the kit and as React. */
export const FLOW_MARKUP =
  '<ol class="flow">' +
  '<li class="node"><span class="node-name">Tracker</span></li>' +
  '<li class="edge"><span>starts</span></li>' +
  '<li class="group" aria-label="Sandbox"><ol>' +
  '<li class="node"><span class="node-no">1</span><span class="node-name">Coder</span></li>' +
  '<li class="edge"><span>pushes through</span></li>' +
  '<li class="node" data-role="focal"><span class="node-no">2</span><span class="node-name">Push guard</span><span class="node-note">new: scans the diff</span></li>' +
  "</ol></li>" +
  '<li class="edge"><span>opens</span></li>' +
  '<li class="node"><span class="node-no">3</span><span class="node-name">Pull request</span></li>' +
  '<li class="edge"><span>enters</span></li>' +
  '<li class="node"><span class="node-name">Merge queue</span></li>' +
  '<li class="edge"><span>rolls out</span></li>' +
  '<li class="node" data-role="future"><span class="node-no">4</span><span class="node-name">Rollback</span><span class="node-note">planned</span></li>' +
  "</ol>";
export const ReactFlow = () => (
  <Flow
    parts={[
      { name: "Tracker" },
      { verb: "starts" },
      {
        label: "Sandbox",
        parts: [
          { no: 1, name: "Coder" },
          { verb: "pushes through" },
          {
            no: 2,
            name: "Push guard",
            note: "new: scans the diff",
            role: "focal",
          },
        ],
      },
      { verb: "opens" },
      { no: 3, name: "Pull request" },
      { verb: "enters" },
      { name: "Merge queue" },
      { verb: "rolls out" },
      { no: 4, name: "Rollback", note: "planned", role: "future" },
    ]}
  />
);

export const KEY_MARKUP =
  '<table class="key"><thead><tr><th scope="col">Key</th><th scope="col">Part</th></tr></thead><tbody>' +
  [
    "<b>Coder.</b> Writes the change in a sandbox of its own.",
    '<b>Push guard.</b> Blocks a diff that holds a secret, as <a href="#rules">its rules</a> say.',
    "<b>Pull request.</b> Has the checks and the review of the change.",
    "<b>Rollback.</b> Takes a bad change back.",
  ]
    .map(
      (part, i) =>
        `<tr><th scope="row"><span class="node-no">${i + 1}</span></th><td class="prose">${part}</td></tr>`,
    )
    .join("") +
  "</tbody></table>";
export const ReactKey = () => (
  <Key
    rows={[
      {
        no: 1,
        part: (
          <>
            <b>Coder.</b> Writes the change in a sandbox of its own.
          </>
        ),
      },
      {
        no: 2,
        part: (
          <>
            <b>Push guard.</b> Blocks a diff that holds a secret, as{" "}
            <a href="#rules">its rules</a> say.
          </>
        ),
      },
      {
        no: 3,
        part: (
          <>
            <b>Pull request.</b> Has the checks and the review of the change.
          </>
        ),
      },
      {
        no: 4,
        part: (
          <>
            <b>Rollback.</b> Takes a bad change back.
          </>
        ),
      },
    ]}
  />
);

const boxMarkup = (name: string, attributes: string, inside: string) =>
  `<div class="table-wrap" tabindex="0" role="region" aria-label="${name}"><table ${attributes}>${inside}</table></div>`;

const PLAIN_MARKUP = boxMarkup(
  "Three machines",
  'class="table"',
  "<caption>What each machine has</caption>" +
    '<thead><tr><th scope="col">Machine</th><th scope="col" class="num">Cores</th><th scope="col" class="num">Memory</th><th scope="col">Work</th></tr></thead><tbody>' +
    '<tr><th scope="row"><a href="#one">One</a></th><td class="num">16</td><td class="num">1,024 GB</td><td class="prose">Runs the database and each service that writes to it</td></tr>' +
    '<tr data-focal=""><th scope="row"><a href="#two">Two</a></th><td class="num">32</td><td class="num">128 GB</td><td class="prose">Runs the sandboxes</td></tr>' +
    '<tr><th scope="row"><a href="#three">Three</a></th><td class="num"><a href="#cores">8</a></td><td class="num">64 GB</td><td class="prose">Waits for <a href="#work">more work</a></td></tr></tbody>',
);
const ReactPlain = () => (
  <Table
    label="Three machines"
    caption="What each machine has"
    columns={[
      { head: "Machine" },
      { head: "Cores", kind: "number" },
      { head: "Memory", kind: "number" },
      { head: "Work", kind: "prose" },
    ]}
    rows={[
      {
        cells: [
          <a href="#one">One</a>,
          16,
          "1,024 GB",
          "Runs the database and each service that writes to it",
        ],
      },
      {
        cells: [<a href="#two">Two</a>, 32, "128 GB", "Runs the sandboxes"],
        focal: true,
      },
      {
        cells: [
          <a href="#three">Three</a>,
          <a href="#cores">8</a>,
          "64 GB",
          <>
            Waits for <a href="#work">more work</a>
          </>,
        ],
      },
    ]}
  />
);

const STACK_MARKUP = boxMarkup(
  "Two rules",
  'class="table stack"',
  '<thead><tr><th scope="col">Rule</th><th scope="col">State</th><th scope="col" class="num">Faults</th><th scope="col">Why it is there</th></tr></thead><tbody>' +
    '<tr><th scope="row">No secret in a diff</th><td data-label="State"><span class="state" data-state="shipped">Shipped</span></td><td class="num" data-label="Faults">0</td><td class="prose" data-label="Why">A secret in a public place is lost at once.</td></tr>' +
    '<tr><th scope="row">A review for each head</th><td data-label="State"><span class="state" data-state="review">In review</span></td><td class="num" data-label="Faults">12</td><td class="prose" data-label="Why">A new push can hold <a href="#fault">a new fault</a>.</td></tr></tbody>',
);
const ReactStack = () => (
  <Table
    stack
    label="Two rules"
    columns={[
      { head: "Rule" },
      { head: "State", label: "State" },
      { head: "Faults", label: "Faults", kind: "number" },
      { head: "Why it is there", label: "Why", kind: "prose" },
    ]}
    rows={[
      {
        cells: [
          "No secret in a diff",
          <State state="shipped" />,
          "0",
          "A secret in a public place is lost at once.",
        ],
      },
      {
        cells: [
          "A review for each head",
          <State state="review" />,
          "12",
          <>
            A new push can hold <a href="#fault">a new fault</a>.
          </>,
        ],
      },
    ]}
  />
);

/** Rows with equal numbers, a zero, words in the place of a number, and names
 * that hold a number. The order is the sort by the first number. */
const WORK: [name: string, merged: string, share: string, wait: string][] = [
  ["Job 10", "1,204", "61.5%", "no data"],
  ["Deps", "317", "16.2%", "7"],
  ["Job 9", "317", "16.2%", "2.5"],
  ["Conflicts on the one lock file", "118", "none", "41"],
  ["a/path/with/no/space.test.mjs", "0", "−3%", "7"],
];
const HEADS = ["Work", "Merged PRs", "Share", "Median wait"];
const LINKED = "Deps";
const numbersMarkup = (
  attributes: string,
  focal: number,
  sort: string,
  rows = WORK,
) =>
  boxMarkup(
    "Kinds of work",
    `class="table" ${attributes}`,
    `<thead><tr><th scope="col">${HEADS[0]}</th><th scope="col" class="num" data-bar=""${sort}>${HEADS[1]}</th><th scope="col" class="num">${HEADS[2]}</th><th scope="col" class="num" data-bar="">${HEADS[3]}</th></tr></thead><tbody>${rows
      .map(
        ([name, ...cells], i) =>
          `<tr${i === focal ? ' data-focal=""' : ""}><th scope="row">${name === LINKED ? `<a href="#deps">${name}</a>` : name}</th>${cells.map((cell) => `<td class="num">${cell}</td>`).join("")}</tr>`,
      )
      .join("")}</tbody>`,
  );
const Numbers = ({
  focal,
  sort,
  rows = WORK,
}: {
  focal?: number;
  sort?: true | TableOrder;
  rows?: typeof WORK;
}) => (
  <Table
    label="Kinds of work"
    columns={[
      { head: "Work" },
      { head: "Merged PRs", kind: "number", bar: true },
      { head: "Share", kind: "number" },
      { head: "Median wait", kind: "number", bar: true },
    ]}
    rows={rows.map(([name, ...cells], i) => ({
      cells: [
        name === LINKED
          ? {
              text: name,
              show: (text: string): React.ReactNode => (
                <a href="#deps">{text}</a>
              ),
            }
          : name,
        ...cells,
      ] satisfies TableText[],
      focal: i === focal,
    }))}
    sort={sort}
  />
);
/** More rows than a draw has animations. */
const LONG = Array.from({ length: 120 }, (_, i): (typeof WORK)[number] => [
  `Row ${i + 1}`,
  String(20 + ((i * 7) % 23)),
  "1%",
  String(i),
]);

/** What a figure of the tests holds: the plain markup, before the script of the
 * kit, and the same as React. */
export const TABLE_SCENES = {
  flow: {
    markup: FLOW_MARKUP + KEY_MARKUP,
    part: (
      <>
        <ReactFlow />
        <ReactKey />
      </>
    ),
  },
  plain: { markup: PLAIN_MARKUP, part: <ReactPlain /> },
  stack: { markup: STACK_MARKUP, part: <ReactStack /> },
  focal: {
    markup: numbersMarkup(
      'data-bars="" data-sort=""',
      3,
      ' aria-sort="descending"',
    ),
    part: <Numbers focal={3} sort={{ column: 1, order: "descending" }} />,
  },
  bars: { markup: numbersMarkup('data-bars=""', -1, ""), part: <Numbers /> },
  sort: {
    markup: numbersMarkup('data-bars="" data-sort=""', -1, ""),
    part: <Numbers sort />,
  },
  long: {
    markup: numbersMarkup('data-bars="" data-sort=""', -1, "", LONG),
    part: <Numbers rows={LONG} sort />,
  },
  fault: {
    markup: numbersMarkup('data-bars=""', -1, "", [
      ["One", "3", "1%", "no data"],
      ["Two", "−4", "2%", "none"],
    ]),
    part: (
      <Numbers
        rows={[
          ["One", "3", "1%", "no data"],
          ["Two", "−4", "2%", "none"],
        ]}
      />
    ),
  },
};
export interface TableSceneProps {
  scene: keyof typeof TABLE_SCENES;
  level?: SceneProps["level"];
  /** The figure starts under the first screen. */
  below?: boolean;
}
const TABLE_CLAIM = "One lock file holds up the work";
const TABLE_SOURCE = "Source: planted";
export const TableScene = ({ scene, level, below }: TableSceneProps) => (
  <Page motion={level}>
    {below && <div className="room" />}
    <Section title="The work" fact="one week">
      <Figure claim={TABLE_CLAIM} source={TABLE_SOURCE}>
        {TABLE_SCENES[scene].part}
      </Figure>
    </Section>
    {below && <div className="room" />}
  </Page>
);
export const tableSceneMarkup = ({ scene, below }: TableSceneProps) => {
  const room = below ? '<div class="room"></div>' : "";
  return `<div class="page">${room}<section class="section"><div class="section-head"><h2>The work</h2><span class="head-fact">one week</span></div><div class="section-body">${figureMarkup(TABLE_CLAIM, TABLE_SCENES[scene].markup, TABLE_SOURCE)}</div></section>${room}</div>`;
};
