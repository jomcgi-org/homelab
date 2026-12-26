import { renderToStaticMarkup } from "react-dom/server";
import { expect, test } from "vitest";
import { bareSheet, listMarkup, ROW_LISTS } from "../../kit/test/row-forms.mjs";
import { lineRows, linkRows, sheet } from "../../kit/test/sheet-page.mjs";
import {
  Count,
  Figure,
  Foot,
  Grid,
  Hero,
  Mark,
  Meter,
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
  Flow,
  type FlowGroup,
  type FlowPath,
  Key,
  Table,
} from "../src/index.ts";
import { plainUnits, unitItems } from "../../kit/test/units-page.mjs";
import { kitStates } from "./files.ts";
import {
  countMarkup,
  FACTS,
  FOOT_MARKUP,
  LIST_NAMES,
  meterMarkup,
  ReactList,
  ReactRows,
  ReactSheet,
  stateMarkup,
  Story,
  storyMarkup,
  Units,
  FLOW_MARKUP,
  KEY_MARKUP,
  ReactFlow,
  ReactKey,
  TABLE_SCENES,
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
  [
    "Hero with its ways on",
    <Hero
      kicker={{ name: "", note: "" }}
      title=""
      lede=""
      facts={[]}
      actions={[
        { name: "See the work", href: "/work" },
        { name: "Numbers", href: "#numbers" },
        { name: "How it works", href: "#how" },
      ]}
    />,
    '<header class="hero"><p class="kicker"><span class="kicker-name"></span><span class="kicker-rev"></span></p><h1></h1><p class="lede"></p><dl class="meta"></dl><div class="actions"><a class="btn primary" href="/work">See the work</a><a href="#numbers">Numbers</a><a href="#how">How it works</a></div></header>',
  ],
  ["Mark", <Mark>12 of 14</Mark>, "<em>12 of 14</em>"],
  ["Count", <Count>1,367</Count>, countMarkup("1,367")],
  [
    "Stats with one number",
    <Stats numbers={[{ name: "One", value: <Count>1</Count>, lead: true }]} />,
    `<dl class="stats"><div class="stat lead"><dt>One</dt><dd class="value">${countMarkup("1")}</dd></div></dl>`,
  ],
  [
    "Meter with cells",
    <Meter value={22} max={30} unit="slots">
      22 of 30 slots
    </Meter>,
    meterMarkup(22, 30, "22 of 30 slots"),
  ],
  [
    "Meter with a bar",
    <Meter value={120} max={300} unit="slots">
      120 of 300 slots
    </Meter>,
    meterMarkup(120, 300, "120 of 300 slots"),
  ],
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
    "Section that a link goes to",
    <Section title="Speed" id="speed" />,
    '<section class="section"><div class="section-head"><h2 id="speed" tabindex="-1">Speed</h2></div><div class="section-body"></div></section>',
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
    "Figure with a comment",
    <Figure claim="A claim" comment="A comment" source="A source" />,
    '<figure class="figure"><figcaption class="claim">A claim</figcaption><p class="comment">A comment</p><p class="source">A source</p></figure>',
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

test.each([31, -1, NaN])(
  "a meter with the value %s has only its words",
  (value) => {
    const html = render(
      <Meter value={value} max={30} unit="slots">
        No number yet
      </Meter>,
    );
    expect(html).not.toContain("<svg");
    expect(html).toContain('<p class="meter-label">No number yet</p>');
  },
);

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
  // One fixed form of a number, on the server and in the page.
  const many = Array.from({ length: 1367 }, () => items[0]!);
  expect(rowsOf(many)).toEqual(["Working 0", "Done 1,367"]);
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
  expect(render(<Count {...given}>1</Count>)).toBe(
    `<span class=${root} data-roll=""><span>1</span></span>`,
  );
  expect(
    render(
      <Meter
        {...{ ...given, children: "One" }}
        value={1}
        max={2}
        unit="slots"
      />,
    ),
  ).toContain(`<div class=${rooted("meter")} data-value="1"`);
  // The id of a chapter is on its name, where a link goes.
  expect(render(<Section {...given} title="" />)).toContain(
    '<section class="section mine" aria-label="A name"><div class="section-head"><h2 id="one" tabindex="-1">',
  );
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

test("the types refuse no number, five numbers and a second lead", () => {
  const one = { name: "One", value: "1" };
  // @ts-expect-error: one to four numbers
  void (<Stats numbers={[]} />);
  void (<Stats numbers={[one]} />);
  void (<Stats numbers={[one, one, one, one]} />);
  // @ts-expect-error: one to four numbers
  void (<Stats numbers={[one, one, one, one, one]} />);
  // @ts-expect-error: only the first number leads
  void (<Stats numbers={[one, { ...one, lead: true }]} />);
  // @ts-expect-error: a number that rolls is a text
  void (<Count>{12}</Count>);
  // @ts-expect-error: a meter needs its words
  void (<Meter value={1} max={2} unit="slots" />);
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
  const still = lineRows().replace("<ul", '<ul aria-label="Work"');
  expect(canonical(render(<ReactRows still />))).toBe(canonical(still));
  // A row that goes nowhere promises nothing.
  expect(still).not.toMatch(/<a\b|chev|summary/);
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

test.each(LIST_NAMES)("a list gives the markup of the kit: %s", (name) => {
  const html = render(<ReactList name={name} />);
  expect(canonical(html)).toBe(canonical(listMarkup(name)));
  expect(html).not.toMatch(/\sstyle=/);
  // The number is text, for a reader with no CSS.
  const text = html.replace(/<[^>]*>/g, "");
  for (const row of ROW_LISTS[name].rows)
    if ("bar" in row) expect(text).toContain(row.bar.text);
});

test("a Sheet with no state and no key has no empty place for them", () => {
  const html = render(<ReactSheet state={undefined} id={undefined} />);
  const plain = html.replace(/ aria-keyshortcuts="\w+"/g, "");
  expect(canonical(plain)).toBe(canonical(bareSheet()));
  expect(html).not.toMatch(/row-id|class="state"/);
});

test.each([-1, 11, NaN])("a bar of %s of 10 is only its number", (value) => {
  const row = <Row title="A" bar={{ value, max: 10, text: "a number" }} />;
  expect(render(row)).toContain(
    '<svg class="row-bar" aria-hidden="true"></svg>a number</span>',
  );
});

test("a body that is not there makes no fold", () => {
  const html = render(<Row title="A">{false}</Row>);
  expect(html).toBe(render(<Row title="A" />));
  expect(html).not.toMatch(/details|chev/);
});

test("the types refuse a row that is two things", () => {
  void (<Row title="A" />);
  void (<Row title="A" open children="Words" />);
  // @ts-expect-error: a fold is no link
  void (<Row title="A" href="/a" children="Words" />);
  // @ts-expect-error: a fold opens no sheet
  void (<Row title="A" onOpen={() => {}} children="Words" />);
  // @ts-expect-error: only a fold is open at the start
  void (<Row title="A" href="/a" open />);
  // @ts-expect-error: a tag stands in the place of the state
  void (<Row title="A" state="queued" tag="Live" />);
  // @ts-expect-error: a bar needs the largest number of the list
  void (<Row title="A" bar={{ value: 1, text: "1" }} />);
  // @ts-expect-error: a bar needs its number as text
  void (<Row title="A" bar={{ value: 1, max: 2 }} />);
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
  // @ts-expect-error: a row that opens a sheet has the address of its page
  void (<Row state="queued" id="A-1" title="A" onOpen={() => {}} />);
});

test("Flow and Key give the markup of the kit", () => {
  expect(render(<ReactFlow />)).toBe(FLOW_MARKUP);
  expect(render(<ReactKey />)).toBe(KEY_MARKUP);
});

test.each(["plain", "stack"] as const)(
  "a table with no script gives the markup of the kit: %s",
  (scene) => {
    const { part, markup } = TABLE_SCENES[scene];
    expect(canonical(render(part))).toBe(canonical(markup));
  },
);

test("a table has its bars and its buttons in the markup of the server", () => {
  const bar = (width: string, role: string) =>
    `<svg class="cell-bar" aria-hidden="true"><rect class="bar" width="${width}" height="100%" data-role="${role}"></rect></svg>`;
  const html = render(
    <Table
      label="Two"
      columns={[{ head: "Name" }, { head: "Hours", kind: "number", bar: true }]}
      rows={[
        { cells: ["A", { text: "1,000", show: (text) => <b>{text}</b> }] },
        { cells: ["B", "250 h"], focal: true },
        { cells: ["C", "no data"] },
      ]}
      sort={{ column: 1, order: "descending" }}
    />,
  );
  expect(canonical(html)).toBe(
    canonical(
      '<div class="table-wrap" aria-label="Two" role="region" tabindex="0"><table class="table" data-bars="" data-sort=""><thead><tr>' +
        '<th scope="col"><button type="button" class="sort">Name</button></th>' +
        '<th scope="col" class="num" data-bar="" aria-sort="descending"><button type="button" class="sort">Hours</button></th></tr></thead><tbody>' +
        `<tr><th scope="row">A</th><td class="num"><b>1,000</b>${bar("100%", "ink")}</td></tr>` +
        `<tr data-focal=""><th scope="row">B</th><td class="num">250 h${bar("25%", "focal")}</td></tr>` +
        '<tr><th scope="row">C</th><td class="num gap">no data</td></tr></tbody></table></div>' +
        '<p class="sort-status" role="status" aria-live="polite"></p>',
    ),
  );
});

test("no flow, key or table has a style in the markup of the server", () => {
  for (const { part } of Object.values(TABLE_SCENES))
    expect(render(part)).not.toMatch(/<style|\sstyle=/);
});

test("the root of a flow, a key and a table takes className, id and aria-*", () => {
  const given = {
    className: "mine",
    id: "one",
    "aria-describedby": "a",
    style: { top: 0 },
    title: "No",
    onClick: () => {},
  };
  const root = 'mine" id="one" aria-describedby="a"';
  expect(render(<Flow {...given} parts={[{ name: "A" }]} />)).toBe(
    `<ol class="flow ${root}><li class="node"><span class="node-name">A</span></li></ol>`,
  );
  expect(render(<Key {...given} rows={[]} />)).toContain(
    `<table class="key ${root}><thead>`,
  );
  const table = render(<Table {...given} label="A" columns={[]} rows={[]} />);
  expect(table).toContain(
    `<div class="table-wrap ${root} aria-label="A" role="region" tabindex="0"><table class="table">`,
  );
});

test("a flow shows each node, also when a caller with no types sends more", () => {
  const many = Array.from({ length: 27 }, (_, i) =>
    i % 2 ? { verb: "to" } : { name: `N${i}` },
  );
  const html = render(<Flow parts={many as unknown as FlowPath} />);
  expect(html.match(/class="node"/g)).toHaveLength(14);
});

test("the types refuse a broken path", () => {
  const [a, to] = [{ name: "A" }, { verb: "opens" }];
  void (<Flow parts={[a, to, a, to, a]} />);
  // Twelve nodes are the most.
  // prettier-ignore
  void (<Flow parts={[a, to, a, to, a, to, a, to, a, to, a, to, a, to, a, to, a, to, a, to, a, to, a]} />);
  // prettier-ignore
  // @ts-expect-error: thirteen nodes
  void (<Flow parts={[a, to, a, to, a, to, a, to, a, to, a, to, a, to, a, to, a, to, a, to, a, to, a, to, a]} />);
  // @ts-expect-error: an edge with no verb
  void (<Flow parts={[a, {}, a]} />);
  // @ts-expect-error: no node
  void (<Flow parts={[]} />);
  // @ts-expect-error: it starts with an edge
  void (<Flow parts={[to, a]} />);
  // @ts-expect-error: it ends with an edge
  void (<Flow parts={[a, to]} />);
  // @ts-expect-error: two nodes in a row
  void (<Flow parts={[a, a]} />);
  // @ts-expect-error: two edges in a row
  void (<Flow parts={[a, to, to, a]} />);
  void (<Flow parts={[{ label: "Box", parts: [a, to, a] }]} />);
  // @ts-expect-error: the parts of a group end with a node too
  void (<Flow parts={[{ label: "Box", parts: [a, to] }]} />);
  const box: FlowGroup = { label: "Box", parts: [a] };
  // @ts-expect-error: a group in a group
  void (<Flow parts={[{ label: "Box", parts: [box] }]} />);
  // @ts-expect-error: no such role
  void (<Flow parts={[{ name: "A", role: "comparison" }]} />);
});

test("the types refuse a table that the kit cannot show", () => {
  const name = { head: "Name" };
  const hours = { head: "Hours", kind: "number" } as const;
  const rows = [{ cells: ["A", "1"] }];
  const linked = [{ cells: [<a href="#a">A</a>, "1"] }];
  // @ts-expect-error: a table needs its name
  void (<Table columns={[name, hours]} rows={rows} />);
  const labelled = [name, { ...hours, label: "Hours" }] as const;
  void (<Table stack label="" columns={labelled} rows={linked} />);
  // @ts-expect-error: a record with a cell that has no label
  void (<Table stack label="" columns={[name, hours]} rows={rows} />);
  // @ts-expect-error: a stacked table does not sort
  void (<Table stack sort label="" columns={labelled} rows={rows} />);
  const bars = { ...hours, bar: true } as const;
  void (<Table label="" columns={[name, bars]} rows={rows} />);
  // @ts-expect-error: a table with bars reads the text of a cell
  void (<Table label="" columns={[name, bars]} rows={linked} />);
  // @ts-expect-error: a table that sorts reads the text of a cell
  void (<Table sort label="" columns={[name, hours]} rows={linked} />);
  // @ts-expect-error: words have no bar
  void (<Table label="" columns={[{ head: "A", bar: true }]} rows={rows} />);
});
