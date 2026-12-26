import { renderToStaticMarkup } from "react-dom/server";
import { expect, test } from "vitest";
import { linkRows, sheet } from "../../kit/test/sheet-page.mjs";
import {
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
  State,
  type StateKey,
  Stats,
  type UnitItem,
  UnitPlot,
  WORDS,
} from "../src/index.ts";
import { plainUnits, unitItems } from "../../kit/test/units-page.mjs";
import { kitStates } from "./files.ts";
import {
  FACTS,
  FOOT_MARKUP,
  ReactRows,
  ReactSheet,
  stateMarkup,
  Story,
  storyMarkup,
  Units,
} from "./parts.tsx";

/** React writes the attribute `dateTime`. HTML reads both forms as one name. */
const render = (part: React.ReactNode) =>
  renderToStaticMarkup(part).replaceAll(" dateTime=", " datetime=");

test("the keys and the words are the table of the kit", () => {
  const table = kitStates();
  expect(table).toHaveLength(9);
  expect(Object.entries(WORDS)).toEqual(table);
});

test.each(kitStates())("State gives the markup of the kit: %s", (key, word) => {
  expect(render(<State state={key as StateKey} />)).toBe(
    stateMarkup(key, word),
  );
});

test("Foot gives the markup of the kit", () => {
  expect(render(<Foot facts={FACTS} />)).toBe(FOOT_MARKUP);
});

test("the root takes className, id and aria-*, and nothing else", () => {
  const given = {
    className: "mine",
    id: "one",
    "aria-label": "A name",
    // A caller without types can send these.
    style: { top: 0 },
    title: "No",
    "data-state": "failed",
    children: "Another word",
    onClick: () => {},
  };
  const root = 'id="one" aria-label="A name"';
  expect(render(<State {...given} state="queued" />)).toBe(
    `<span class="state mine" ${root} data-state="queued">Queued</span>`,
  );
  expect(render(<Foot {...given} facts={[]} />)).toBe(
    `<footer class="foot mine" ${root}><dl class="prov"></dl></footer>`,
  );
});

test("the types refuse a wrong key and another word", () => {
  // The type check fails when one of these lines compiles.
  // @ts-expect-error: no such state
  void (<State state="paused" />);
  // @ts-expect-error: the word comes from the kit
  void (<State state="queued">Waiting</State>);
  // @ts-expect-error: a state needs its key
  void (<State />);
});

test("a story gives the markup of the kit", () => {
  const charts = ["line", "bars", "hbars"].map((type) => ({ type, html: "" }));
  const page = render(<Story charts={charts} />);
  expect(page).toBe(
    storyMarkup(
      charts.map(({ type }) => `<div class="chart" data-type="${type}"></div>`),
    ),
  );
  // The script sets the letter of the sheet, and the markup has no style.
  const other = render(<Story charts={charts} sheet="C" />);
  expect(other).toBe(page);
  expect(page).not.toMatch(/<style|\sstyle=/);
});

test.each([
  ["Page", <Page>Words</Page>, '<div class="page">Words</div>'],
  [
    "Page as main, at a level",
    <Page as="main" motion="quiet" />,
    '<main class="page" data-motion="quiet"></main>',
  ],
  [
    "Hero",
    <Hero
      kicker={{ name: "Report", note: "week 51" }}
      title="A claim"
      lede="A comment"
      facts={[{ name: "Period", value: "One week" }]}
    />,
    '<header class="hero"><p class="kicker"><span class="kicker-name">Report</span><span class="kicker-rev">week 51</span></p><h1>A claim</h1><p class="lede">A comment</p><dl class="meta"><div><dt>Period</dt><dd>One week</dd></div></dl></header>',
  ],
  ["Mark", <Mark>12 of 14</Mark>, "<em>12 of 14</em>"],
  [
    "Stats",
    <Stats
      numbers={[
        { name: "One", value: "1", delta: "+1", lead: true },
        { name: "Two", value: "0" },
      ]}
    />,
    '<dl class="stats"><div class="stat lead"><dt>One</dt><dd class="value">1</dd><dd class="delta">+1</dd></div><div class="stat"><dt>Two</dt><dd class="value">0</dd></div></dl>',
  ],
  [
    "Section",
    <Section title="Speed" fact="five weeks">
      <p>Words</p>
    </Section>,
    '<section class="section"><div class="section-head"><h2>Speed</h2><span class="head-fact">five weeks</span></div><div class="section-body"><p>Words</p></div></section>',
  ],
  [
    "Section with no fact",
    <Section title="Speed" />,
    '<section class="section"><div class="section-head"><h2>Speed</h2></div><div class="section-body"></div></section>',
  ],
  [
    "Figure",
    <Figure claim="A claim" source="A source">
      <div className="chart" />
    </Figure>,
    '<figure class="figure"><figcaption class="claim">A claim</figcaption><div class="chart"></div><p class="source">A source</p></figure>',
  ],
  [
    "Figure with a chart of the app",
    <Figure claim="A claim" source="A source" chart={<svg />} />,
    '<figure class="figure"><figcaption class="claim">A claim</figcaption><div class="chart"><div class="chart-plot"><svg></svg></div></div><p class="source">A source</p></figure>',
  ],
  ["Grid", <Grid>Two</Grid>, '<div class="grid two">Two</div>'],
])("%s gives the markup of the kit", (_, part, markup) => {
  expect(render(part)).toBe(markup);
});

const NOUN = { one: "job", many: "jobs" };

test("without script a unit plot is the table and the list of the kit", () => {
  // React makes the id that joins the plot to its claim.
  const page = render(<Units count={60} />).replace(
    / id="_[^"]*"/,
    ' id="claim"',
  );
  const [figure] = /<figure.*<\/figure>/.exec(page) ?? [];
  expect(figure).toBe(plainUnits(unitItems(60)));
});

test("a unit plot counts each state, also one that the key does not name", () => {
  const items = (["shipped", "blocked", "shipped"] as const).map(
    (state, i): UnitItem => ({
      ...{ id: `JOB-${i}`, title: "A title", href: "#" },
      state,
    }),
  );
  const rowsOf = (given: UnitItem[]) =>
    [
      ...render(
        <UnitPlot
          {...{ claim: "", source: "", hint: "", noun: NOUN }}
          items={given}
          states={[
            { state: "running", name: "Working" },
            { state: "shipped", name: "Done" },
          ]}
        />,
      ).matchAll(/<th scope="row">(.*?)<\/th><td class="num">(.*?)</g),
    ].map(([, name, count]) => `${name} ${count}`);
  expect(rowsOf(items)).toEqual(["Working 0", "Done 2", "Blocked 1"]);
  expect(rowsOf([])).toEqual(["Working 0", "Done 0"]);
});

test("the root of each part of a story takes className, id and aria-*", () => {
  const given = {
    className: "mine",
    id: "one",
    "aria-label": "A name",
    style: { top: 0 },
    title: "No",
    onClick: () => {},
  };
  const root = '"mine" id="one" aria-label="A name"';
  const rooted = (kitClass: string) =>
    root.replace("mine", `${kitClass} mine`.trim());
  expect(render(<Mark {...given}>1</Mark>)).toBe(`<em class=${root}>1</em>`);
  for (const [kitClass, part] of [
    ["page", <Page {...given} />],
    [
      "hero",
      <Hero
        {...given}
        kicker={{ name: "", note: "" }}
        title=""
        lede=""
        facts={[]}
      />,
    ],
    [
      "stats",
      <Stats
        {...given}
        numbers={[
          { name: "", value: "" },
          { name: "", value: "" },
        ]}
      />,
    ],
    ["section", <Section {...given} title="" />],
    ["figure", <Figure {...given} claim="" source="" />],
    [
      "figure",
      <UnitPlot
        {...given}
        claim=""
        source=""
        hint=""
        items={[]}
        states={[]}
        noun={NOUN}
      />,
    ],
    ["grid two", <Grid {...given}>1</Grid>],
  ] as [string, React.ReactNode][]) {
    const markup = render(part);
    expect(markup).toContain(` class=${rooted(kitClass)}>`);
    expect(markup).not.toMatch(/\sstyle=|\stitle=/);
  }
});

test("the types refuse one number, five numbers and a second lead", () => {
  const one = { name: "One", value: "1" };
  // @ts-expect-error: two to four numbers
  void (<Stats numbers={[one]} />);
  void (<Stats numbers={[one, one, one, one]} />);
  // @ts-expect-error: two to four numbers
  void (<Stats numbers={[one, one, one, one, one]} />);
  // @ts-expect-error: only the first number leads
  void (<Stats numbers={[one, { ...one, lead: true }]} />);
  // @ts-expect-error: a level of the kit
  void (<Page motion="loud" />);
});

/** The markup with no space between two tags, and each tag with its attributes
 * in name order. The id of a title is a name of React. */
const canonical = (html: string) =>
  html
    .replace(/_R_\w*_/g, "sheet-title")
    .replace(/>\s+</g, "><")
    .replace(/<([a-z]\w*)((?:\s+[\w-]+(?:="[^"]*")?)+)\s*>/g, (_, tag, rest) =>
      [`<${tag}`, ...rest.match(/[\w-]+(?:="[^"]*")?/g).sort()]
        .join(" ")
        .concat(">"),
    );

test("Rows and Row give the markup of the kit", () => {
  const plain = linkRows().replace("<ul", '<ul aria-label="Work"');
  expect(canonical(render(<ReactRows />))).toBe(canonical(plain));
});

test("a Row with no onOpen is a plain link", () => {
  const html = render(<Row href="/a" state="queued" id="A-1" title="A" />);
  expect(html).toContain('<li class="row"><a href="/a"><span class="state"');
});

test("Sheet gives the markup of the kit, and no style", () => {
  const html = render(<ReactSheet />);
  // The kit has no script, so its markup promises no keys.
  const plain = html.replace(/ aria-keyshortcuts="\w+"/g, "");
  expect(canonical(plain)).toBe(canonical(sheet()));
  expect(html).not.toMatch(/\sstyle=|<dialog[^>]*\sopen/);
});

test("a closed Sheet renders nothing, and a label names an open one", () => {
  expect(render(<ReactSheet open={false} />)).toBe("");
  expect(render(<ReactSheet label="An item" />)).toContain(
    '<dialog class="sheet" aria-label="An item">',
  );
});

test("the root of a row and of a sheet takes className and aria-*", () => {
  const given = { className: "mine", "aria-describedby": "a", hidden: true };
  expect(
    render(
      <Rows {...given} label="Work">
        {null}
      </Rows>,
    ),
  ).toBe('<ul class="rows mine" aria-describedby="a" aria-label="Work"></ul>');
  expect(render(<ReactSheet {...given} />)).toMatch(
    /^<dialog class="sheet mine" aria-describedby="a" aria-labelledby="/,
  );
  // @ts-expect-error: a sheet needs a way to close
  void (<Sheet open state="queued" id="A-1" title="A" />);
  // @ts-expect-error: a row is a link
  void (<Row state="queued" id="A-1" title="A" />);
});
