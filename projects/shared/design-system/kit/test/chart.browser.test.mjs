// The charts: their scale, their gaps and their labels. Each reads the drawing
// in the browser, and takes the scale from the numbers on the axis.
import assert from "node:assert/strict";
import { test } from "node:test";
import { faultsOf, openPage } from "./browser.mjs";
import { KIT_CSS } from "./rules.mjs";

const REPORT = "report-charts.html";
const KIT_JS = KIT_CSS.replace(/css$/, "js");

/** A page with one chart. A row is [name, date or null, ...cells]. */
const chartPage = (attributes, heads, rows) =>
  `<!doctype html><html lang="en"><meta charset="utf-8"><title>Chart</title>
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <link rel="stylesheet" href="${KIT_CSS}"><script defer src="${KIT_JS}"></script>
  <body><main class="page"><figure class="figure">
  <table class="table" ${attributes}><caption>Planted</caption>
  <thead><tr><th>Day</th>${heads.map((head) => `<th ${head}</th>`).join("")}</tr></thead>
  <tbody>${rows
    .map(
      ([name, date, ...cells]) =>
        `<tr${date ? ` data-at="${date}"` : ""}><th>${name}</th>${cells.map((cell) => `<td>${cell}</td>`).join("")}</tr>`,
    )
    .join("")}</tbody></table></figure></main>`;
const day = (number, ...cells) => [
  `${number} Dec`,
  `2026-12-${String(number).padStart(2, "0")}`,
  ...cells,
];

// The last value stands on the first of the other line, and the note on a peak.
const HARD = {
  "two lines that end together": chartPage(
    'data-chart="line" data-focal="Now" data-target="30" data-target-label="target 30" data-note-at="3 Dec" data-note="cache key fixed"',
    ['data-label="now">Now', 'data-label="a year ago">Then'],
    [
      day(1, 12, 40),
      day(2, 31, 14),
      day(3, 48, 33),
      day(4, 9, 12),
      day(5, 29, 30),
      day(6, 28, 29),
    ],
  ),
  "long numbers in a line": chartPage(
    'data-chart="line"',
    [">Requests"],
    Array.from({ length: 28 }, (_, i) =>
      day(i + 1, (12_000 + ((i * 7919) % 4000)).toLocaleString("en")),
    ),
  ),
  "long numbers over columns": chartPage(
    'data-chart="bars" data-focal-at="7 Dec"',
    [">Requests"],
    Array.from({ length: 14 }, (_, i) =>
      day(i + 1, (900 + ((i * 7919) % 14_000)).toLocaleString("en")),
    ),
  ),
  "numbers under zero": chartPage(
    'data-chart="line"',
    [">Change"],
    [day(1, "−4"), day(2, "2"), day(3, "−12"), day(4, "7%")],
  ),
};

/** Runs in the page: the marks and the texts of each chart, in px. */
function chartsOf() {
  const number = (text) =>
    parseFloat(text.replaceAll(",", "").replace("−", "-"));
  return [...document.querySelectorAll(".chart")].map((chart) => {
    const all = (selector) => [...chart.querySelectorAll(selector)];
    const own = (selector, ...names) =>
      all(selector).map((e) => names.map((name) => +e.getAttribute(name)));
    // The first line is the axis, and each line has its number.
    const lines = own(".baseline, .gridline", "y1").flat();
    const ticks = all('.tick[data-axis="value"]').map((e) =>
      number(e.textContent),
    );
    const perPx =
      (ticks.at(-1) - ticks[0]) / (lines[0] - lines[lines.length - 1]);
    const svg = chart.querySelector("svg").getBoundingClientRect();
    return {
      type: chart.dataset.type,
      rows: all("tbody tr").map((tr) =>
        [...tr.cells].slice(1).map((cell) => number(cell.textContent)),
      ),
      zero: ticks[0],
      perPx,
      floor: lines[0],
      points: own('.point[data-role="focal"]', "cx", "cy"),
      bars: own(".bar", "height").flat(),
      line: all('.series-line[data-role="focal"]')
        .map((e) => e.getAttribute("d"))
        .join(""),
      bands: all(".range").map((e) => e.getAttribute("d")),
      inside: [svg.left, svg.top, svg.right, svg.bottom],
      labels: all("svg text").map((e) => {
        const { left, top, right, bottom } = e.getBoundingClientRect();
        return { text: e.textContent, box: [left, top, right, bottom] };
      }),
    };
  });
}

async function draw(page, options) {
  const tab = await openPage(page, options);
  const charts = await tab.evaluate(chartsOf);
  await tab.context().close();
  assert.ok(charts.length);
  return charts;
}

const pairsOf = (path) =>
  [...path.matchAll(/(-?[\d.]+) (-?[\d.]+)/g)].map((m) => [+m[1], +m[2]]);

test("a day with no row takes its space, in each order of the rows", async () => {
  const rows = [day(1, 5), day(2, 7), day(4, 6), day(5, 3)];
  for (const order of [rows, rows.toReversed()]) {
    const [{ points }] = await draw(
      chartPage('data-chart="line"', [">Wait"], order),
    );
    const steps = points.slice(1).map(([x], i) => x - points[i][0]);
    assert.equal(steps.length, 3);
    assert.ok(steps[0] > 10);
    assert.ok(Math.abs(steps[2] - steps[0]) < 0.05, steps.join());
    assert.ok(Math.abs(steps[1] - 2 * steps[0]) < 0.05, steps.join());
  }
});

test("a row with no value breaks the line and the band", async () => {
  const [chart] = await draw(
    chartPage(
      'data-chart="line" data-focal="Median" data-range="Low High"',
      [">Median", ">Low", ">High"],
      [
        day(1, 5, 2, 9),
        day(2, 7, 3, 9),
        day(3, "", "", ""),
        day(4, 6, 4, 8),
        day(5, 3, 1, 8),
      ],
    ),
  );
  const { points, line, bands } = chart;
  assert.equal(points.length, 4);
  const [before, after] = [points[1][0], points[2][0]];
  const runs = line.split("M").slice(1).map(pairsOf);
  for (const parts of [runs, bands.map(pairsOf)]) {
    assert.equal(parts.length, 2);
    const xs = parts.map((part) => part.map(([x]) => x));
    assert.ok(Math.abs(Math.max(...xs[0]) - before) < 0.05);
    assert.ok(Math.abs(Math.min(...xs[1]) - after) < 0.05);
  }
});

const PAGES = { [REPORT]: REPORT, ...HARD };
const WIDTHS = [390, 1360];

test("each mark has a lie factor of 0.95 to 1.05", async () => {
  const seen = { bars: 0, points: 0, bands: 0 };
  for (const [name, page] of Object.entries(PAGES))
    for (const width of WIDTHS)
      for (const chart of await draw(page, { width })) {
        const { zero, perPx, floor } = chart;
        const size = (y) => (floor - y) * perPx;
        const check = (kind, drawn, value) => {
          const factor = drawn / (value - zero);
          assert.ok(
            factor >= 0.95 && factor <= 1.05,
            `${name}, ${width} px: ${kind} of ${value}: ${factor}`,
          );
          seen[kind] += 1;
        };
        const rows = chart.rows.filter(([value]) => Number.isFinite(value));
        if (chart.type === "bars") {
          assert.equal(zero, 0, "columns start at zero");
          assert.equal(chart.bars.length, rows.length);
          chart.bars.forEach((height, i) =>
            check("bars", height * perPx, rows[i][0]),
          );
          continue;
        }
        // Over 20 rows only the last point shows, and the line has them all.
        const at =
          rows.length > 20
            ? pairsOf(chart.line.replaceAll("L", " L"))
            : chart.points;
        assert.equal(at.length, rows.length);
        at.forEach(([, y], i) => check("points", size(y), rows[i][0]));
        const ends = chart.bands.flatMap((band) => {
          const ys = pairsOf(band).map(([, y]) => y);
          const highs = ys.slice(0, ys.length / 2);
          const lows = ys.slice(ys.length / 2).reverse();
          return highs.map((high, i) => [lows[i], high]);
        });
        if (ends.length) assert.equal(ends.length, rows.length);
        ends.forEach((pair, i) =>
          pair.forEach((y, k) => check("bands", size(y), rows[i][k + 1])),
        );
      }
  assert.ok(Object.values(seen).every(Boolean), JSON.stringify(seen));
});

test("no label touches another one, and the drawing cuts none", async () => {
  for (const [name, page] of Object.entries(PAGES))
    for (const width of WIDTHS)
      for (const theme of ["light", "dark"])
        for (const { labels, inside } of await draw(page, { width, theme })) {
          const where = `${name}, ${width} px, ${theme}`;
          assert.ok(labels.length > 5, where);
          const [left, top, right, bottom] = inside;
          labels.forEach(({ text, box: a }, i) => {
            assert.ok(
              a[0] > left - 0.5 &&
                a[1] > top - 0.5 &&
                a[2] < right + 0.5 &&
                a[3] < bottom + 0.5,
              `${where}: cut: ${text}`,
            );
            for (const { text: other, box: b } of labels.slice(i + 1))
              assert.ok(
                a[0] >= b[2] || b[0] >= a[2] || a[1] >= b[3] || b[1] >= a[3],
                `${where}: "${text}" touches "${other}"`,
              );
          });
        }
});

test("the report prints every value and names what it draws", async () => {
  for (const width of WIDTHS) {
    const texts = (await draw(REPORT, { width })).map(({ labels }) =>
      labels.map(({ text }) => text),
    );
    const has = (chart, words) => {
      for (const word of words.split(", "))
        assert.ok(texts[chart].includes(word), `${width} px: ${word}`);
    };
    has(0, "2.6, 2.1, 1.9, 1.7, 1.4, target 1.5, severity rule narrowed");
    has(1, "24, 27, 31, 18, 12, 9, Mon, Tue, Wed, Thu, Fri, Sat, Sun");
    has(2, "9, 8, 7, 6, 5, 4, 4 min, 12 Dec, 21 Dec");
  }
});

test("columns print the key values only, when not each one has room", async () => {
  const [{ labels }] = await draw(HARD["long numbers over columns"]);
  const values = labels
    .map(({ text }) => text)
    .filter((text) => !/ Dec$|^0$|,000$/.test(text));
  assert.deepEqual(values.sort(), ["14,333", "900"]);
});

/** The texts that a screen reader gets, and the number of tables. */
async function spoken(options) {
  const tab = await openPage(REPORT, options);
  const cdp = await tab.context().newCDPSession(tab);
  const { nodes } = await cdp.send("Accessibility.getFullAXTree");
  const seen = await tab.evaluate(() => ({
    drawings: document.querySelectorAll(".chart-svg").length,
    tables: [...document.querySelectorAll("table")].filter(
      (table) => table.closest(".chart-table") === null,
    ).length,
  }));
  await tab.context().close();
  const used = nodes.filter((node) => !node.ignored);
  const of = (role) => used.filter((node) => node.role.value === role);
  return {
    ...seen,
    spokenTables: of("table").length,
    texts: of("StaticText")
      .map((node) => node.name.value)
      .sort(),
  };
}

test("a screen reader gets each table once, and no drawing", async () => {
  const drawn = await spoken({ script: true });
  const plain = await spoken({ script: false });
  assert.deepEqual([drawn.drawings, drawn.tables], [3, 0]);
  assert.deepEqual([plain.drawings, plain.tables], [0, 3]);
  assert.equal(drawn.spokenTables, 3);
  assert.equal(plain.spokenTables, 3);
  assert.ok(plain.texts.includes("no data"));
  assert.deepEqual(drawn.texts, plain.texts);
});

test("the focal line has 1.5 times the weight of the target", async () => {
  const tab = await openPage(REPORT);
  const [line, target] = await tab.evaluate(() =>
    ['.series-line[data-role="focal"]', ".target"].map((selector) =>
      parseFloat(
        getComputedStyle(document.querySelector(selector)).strokeWidth,
      ),
    ),
  );
  assert.ok(line / target >= 1.5, `${line} and ${target}`);
  const roles = await tab
    .locator(".bar")
    .evaluateAll((bars) => bars.map((bar) => bar.dataset.role));
  assert.deepEqual(roles, "ink ink focal ink ink ink ink".split(" "));
});

test("paper gets a drawing of its own width, and the screen gets its own back", async () => {
  const tab = await openPage(REPORT, { width: 1360 });
  const width = () => tab.locator(".chart-svg").last().getAttribute("width");
  const screen = await width();
  for (const [event, want] of [
    ["beforeprint", "640"],
    ["afterprint", screen],
  ]) {
    await tab.evaluate((name) => dispatchEvent(new Event(name)), event);
    assert.equal(await width(), want);
  }
  assert.notEqual(screen, "640");
});

test("a table with a fault stays on the page, and the console says why", async () => {
  const rows = [day(1, 4, 5), day(2, 6, 7)];
  const heads = [">A", ">B"];
  const one = (attributes, cells = rows.map((row) => row.slice(0, 3))) =>
    chartPage(attributes, heads.slice(0, 1), cells);
  const cases = [
    [one('data-chart="pie"'), /no form of the kit/],
    [one('data-chart="line"', [["W1", null, 3], day(8, 4)]), /no date/],
    [one('data-chart="bars"', [day(1, 3), day(2, -4)]), /under zero/],
    [one('data-chart="bars"', [day(1, "none")]), /no number/],
    [one('data-chart="bars" data-focal-at="Wed"'), /not there/],
    [one('data-chart="line" data-focal="Wait"'), /not there/],
    [one('data-chart="line" data-target="low"'), /a target that is no number/],
    [
      one('data-chart="line" data-note-at="2 Dec" data-note="cause"', [
        day(1, 3),
        day(2, ""),
      ]),
      /a note on a row/,
    ],
    [chartPage('data-chart="bars"', heads, rows), /no series, or too many/],
    [chartPage('data-chart="line"', heads, rows), /no data-label/],
  ];
  for (const [page, reason] of cases) {
    const tab = await openPage("<!doctype html><title>Empty</title>");
    const errors = [];
    tab.on("console", (message) => errors.push(message.text()));
    await tab.setContent(page);
    await tab.waitForFunction(() => globalThis.Kit);
    await tab.evaluate(() => document.fonts.ready.then(() => {}));
    assert.equal(errors.length, 1, `${reason}: ${errors.join()}`);
    assert.match(errors[0], reason);
    assert.ok(await tab.locator("table").isVisible());
    assert.equal(await tab.locator(".chart").count(), 0);
    await tab.context().close();
  }
});

test("the report with charts has no fault", async () => {
  assert.deepEqual(await faultsOf(REPORT), []);
});
