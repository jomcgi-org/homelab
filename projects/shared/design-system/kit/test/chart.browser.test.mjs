// The charts: their scale, their gaps and their labels. Each reads the drawing
// in the browser, and takes the scale from the numbers on the axis.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { test } from "node:test";
import { faultsOf, libDir, openPage } from "./browser.mjs";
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
  "long numbers in pairs": chartPage(
    'data-chart="paired" data-focal="Now" data-focal-at="8 Dec"',
    [
      'data-label="this week 148,220">Now',
      'data-label="last week 125,904">Then',
    ],
    Array.from({ length: 14 }, (_, i) =>
      day(
        i + 1,
        i === 4 ? "none" : (900 + ((i * 7919) % 14_000)).toLocaleString("en"),
        (900 + ((i * 7919 + 5200) % 14_000)).toLocaleString("en"),
      ),
    ),
  ),
  "ranked bars with long names": chartPage(
    'data-chart="hbars" data-focal="Conflicts on the one lock file that each service of the repository shares" data-unit="queue hours"',
    [">Hours"],
    [
      [
        "Conflicts on the one lock file that each service of the repository shares",
        null,
        "12,345.67",
      ],
      ["a/path/with/no/space/that/is/longer/than/a/phone.test.mjs", null, 7100],
      ["Rebases after a merge to the main branch", null, "no data"],
      ["Other", null, 0],
    ],
  ),
  "seven panels with long names": chartPage(
    'data-chart="multiples" data-focal="Review" data-unit="minutes"',
    [
      "Claim",
      "Wait for a free reviewer now",
      "Build",
      "Review",
      "Integration tests",
      "Merge queue",
      "Land and tell the owner",
    ].map((name) => `data-label="${name}">${name}`),
    [
      ["1 December", null, 31, 40, "1,210.5", 800, "no data", 0, 64],
      ["2 December", null, 42, "none", "900", 760, "no data", 0, 53],
      ["3 December", null, 42, 90, "1,100", "–", "80", 0, "no data"],
      ["4 December", null, 31, 70, "1,040", 610, "no data", 0, "no data"],
      ["5 December", null, 53, 60, "1,345.25", 540, "75", 0, "no data"],
    ],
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
    const table = chart.querySelector("table");
    return {
      type: chart.dataset.type,
      heads: all("thead th").map((th) => th.textContent.trim()),
      focal: table.dataset.focal,
      names: all("tbody th").map((th) => th.textContent.trim()),
      cells: all("tbody tr").map((tr) =>
        [...tr.cells].map((cell) => cell.textContent.trim()),
      ),
      axis: own(".baseline", "x1").flat(),
      leaders: own(".leader", "x1", "y2"),
      marks: all(".bar").map((e) => {
        const [x, y, width, height] = ["x", "y", "width", "height"].map(
          (name) => +e.getAttribute(name),
        );
        return { role: e.dataset.role, x, y, width, height };
      }),
      texts: all("svg text").map((e) => {
        const { x, y, width, height } = e.getBBox();
        const name = e.getAttribute("class");
        return { name, text: e.textContent, x, y, width, height };
      }),
      rows: all("tbody tr").map((tr) =>
        [...tr.cells].slice(1).map((cell) => number(cell.textContent)),
      ),
      // Ranked bars have no numbers on their axis, and start at zero.
      zero: ticks[0] ?? 0,
      perPx,
      floor: lines[0],
      points: own('.point[data-role="focal"]', "cx", "cy"),
      bars: own(".bar", "height").flat(),
      line: all('.series-line[data-role="focal"]')
        .map((e) => e.getAttribute("d"))
        .join(""),
      bands: all(".range").map((e) => e.getAttribute("d")),
      roles: all(".range").map((e) => e.dataset.role),
      floors: own(".baseline", "x1", "x2", "y1"),
      tops: own(".gridline", "y1").flat(),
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

/** The panels of small multiples: the height of each number over zero, in px,
    in the order of the rows, and the height of the whole scale. */
const panelsOf = ({ bands, floors, tops, rows }) =>
  bands.map((band, k) => {
    const runs = band.split("M").slice(1).map(pairsOf);
    const zero = runs[0][0][1];
    for (const run of runs)
      for (const [, y] of [run[0], run.at(-1)])
        assert.equal(y, zero, "a panel starts at zero");
    assert.ok(Math.abs(floors[k][2] - zero) <= 1, "zero is the axis");
    return {
      width: floors[k][1] - floors[k][0],
      left: floors[k][0],
      full: zero - tops[k],
      heights: runs.flatMap((run) => run.slice(1, -1).map(([, y]) => zero - y)),
      values: rows.map((row) => row[k]).filter(Number.isFinite),
    };
  });
const scaleOf = ({ texts }) =>
  texts
    .filter(({ name }) => name === "scale")
    .map(({ text }) => text.replaceAll("\u00a0", " "))
    .join(" ");

test("each mark has a lie factor of 0.95 to 1.05", async () => {
  const seen = { bars: 0, points: 0, bands: 0, pairs: 0, ranks: 0, panels: 0 };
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
        if (chart.type === "paired") {
          assert.equal(zero, 0, "columns start at zero");
          for (const k of [0, 1]) {
            const focal = chart.heads[k + 1] === chart.focal;
            const own = chart.marks.filter(
              ({ role }) => role === (focal ? "focal" : "comparison"),
            );
            const numbers = chart.rows
              .map((row) => row[k])
              .filter(Number.isFinite);
            assert.equal(own.length, numbers.length);
            own.forEach(({ y, height }, i) => {
              assert.ok(Math.abs(y + height - floor) <= 1, "from the axis");
              check("pairs", height * perPx, numbers[i]);
            });
          }
          continue;
        }
        if (chart.type === "hbars") {
          // No axis has numbers here: one scale holds for all the bars.
          const sum = (list) => list.reduce((a, b) => a + b, 0);
          const wide = chart.marks.map((mark) => mark.width);
          const scale = sum(rows.flat()) / sum(wide);
          assert.equal(wide.length, chart.rows.length);
          chart.marks.forEach(({ x, width }, i) => {
            const at = chart.axis[i] ?? chart.axis[0];
            assert.ok(Math.abs(x - at) <= 1, "bars start at zero");
            const [value] = chart.rows[i];
            if (value) check("ranks", width * scale, value);
            else assert.equal(width, 0);
          });
          continue;
        }
        if (chart.type === "multiples") {
          const high = Number(
            /, 0 to ([\d,]+)/.exec(scaleOf(chart))[1].replaceAll(",", ""),
          );
          for (const { full, heights, values } of panelsOf(chart)) {
            assert.equal(heights.length, values.length);
            heights.forEach((height, i) => {
              if (values[i]) check("panels", (height / full) * high, values[i]);
              else assert.equal(height, 0);
            });
          }
          continue;
        }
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
    has(3, "24, 27, 31, 18, 12, 9, Mon, Sun, this week 148, last week 125");
    has(4, "6.2 hours, 2.1, 1.7, 0.9, 0.5, Lock-file conflicts, Other");
    has(5, "Claim, Build, Check, Review, Land, 1, 8, 7, 14 min");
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
  // The table with bars is no chart, and it stays in sight.
  assert.deepEqual([drawn.drawings, drawn.tables], [6, 1]);
  assert.deepEqual([plain.drawings, plain.tables], [0, 7]);
  assert.equal(drawn.spokenTables, 7);
  assert.equal(plain.spokenTables, 7);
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
    .locator('[data-type="bars"] .bar')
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
    // The box can get another height, and a resize shows one frame later.
    await tab.evaluate(async (name) => {
      dispatchEvent(new Event(name));
      for (const _ of [1, 2]) await new Promise(requestAnimationFrame);
    }, event);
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
    [chartPage('data-chart="paired"', heads, rows), /no data-label/],
    [one('data-chart="paired"'), /a pair needs two series/],
    [one('data-chart="hbars" data-focal="A"'), /not there/],
    [one('data-chart="hbars"', [day(1, 3), day(2, -4)]), /under zero/],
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

test("a form in a file of its own draws, before chart.js and after it", async () => {
  const js = readFileSync(join(libDir, "kit.js"), "utf8");
  const scope = '(() => {\n"use strict";\n';
  // It draws the highest value of the table with what its arguments give.
  const form = `${scope}Kit.charts.set("planted", {
    draw(plot, { rows }, { keyRows }) {
      const [top] = keyRows(rows.map((row) => row.values[0]));
      plot.label("value", 20, 40, rows[top].text);
    } });})();\n`;
  const second = js.indexOf(scope, 1);
  const early = js.slice(0, second) + form + js.slice(second);
  assert.ok(early.indexOf('"planted"') < early.indexOf("table[data-chart]"));
  for (const body of [early, js + form]) {
    const tab = await openPage("<!doctype html><title>Empty</title>");
    const errors = [];
    tab.on("console", (message) => errors.push(message.text()));
    await tab.route(KIT_JS, (route) =>
      route.fulfill({ contentType: "text/javascript", body }),
    );
    const rows = [day(1, 5), day(2, 7), day(3, 6)];
    await tab.setContent(chartPage('data-chart="planted"', [">Wait"], rows));
    await tab.waitForFunction(() => globalThis.Kit);
    await tab.evaluate(() => document.fonts.ready.then(() => {}));
    assert.deepEqual(errors, []);
    assert.deepEqual(await tab.locator("svg text").allTextContents(), ["7"]);
    assert.equal(await tab.locator(".chart-table > table").count(), 1);
    await tab.context().close();
  }
});

test("a value and a name of a pair stand at a column of their series", async () => {
  let values = 0;
  for (const page of [REPORT, HARD["long numbers in pairs"]])
    for (const width of WIDTHS) {
      const chart = (await draw(page, { width })).find(
        ({ type }) => type === "paired",
      );
      const { texts, marks, leaders, cells, focal, heads } = chart;
      const of = (name) => marks.filter(({ role }) => role === name);
      const filled = cells
        .map((row) => row[heads.indexOf(focal)])
        .filter((cell) => /^\d/.test(cell));
      const printed = texts.filter(({ name }) => name === "value");
      assert.ok(printed.length);
      for (const { text, x, y, width: w, height } of printed) {
        const near = of("focal").some(
          (bar, i) =>
            filled[i] === text &&
            Math.abs(y + height - bar.y) < 14 &&
            x > bar.x - Math.max(9, w / 2) &&
            x + w < bar.x + bar.width + Math.max(9, w / 2),
        );
        assert.ok(near, `${width} px: ${text}`);
        for (const bar of marks)
          assert.ok(
            x >= bar.x + bar.width ||
              x + w <= bar.x ||
              y + height <= bar.y + 0.5,
            `${width} px: ${text} is on a column`,
          );
        values += 1;
      }
      assert.equal(leaders.length, 2);
      leaders.forEach(([x, foot], k) => {
        const role = heads[k + 1] === focal ? "focal" : "comparison";
        const at = of(role).some(
          (bar) =>
            x > bar.x &&
            x < bar.x + bar.width &&
            bar.y > foot &&
            bar.y - foot < 30,
        );
        assert.ok(at, `${width} px: the leader of ${heads[k + 1]}`);
      });
      // A strip for each row with two numbers, and as high as the lower one.
      const strips = of("both");
      assert.equal(strips.length, filled.length);
      for (const strip of strips) {
        const over = marks.filter(
          (bar) =>
            bar.role !== "both" &&
            bar.x < strip.x + strip.width / 2 &&
            bar.x + bar.width > strip.x + strip.width / 2,
        );
        assert.equal(over.length, 2);
        const low = Math.max(...over.map((bar) => bar.y));
        assert.ok(Math.abs(strip.y - low) < 0.05);
        assert.ok(Math.abs(strip.width / over[0].width - 0.42) < 0.01);
      }
    }
  assert.ok(values > 14);
});

test("a pair with no place for its names says so on the console", async () => {
  const tab = await openPage("<!doctype html><title>Empty</title>");
  const errors = [];
  tab.on("console", (message) => errors.push(message.text()));
  const long = "a name that is much too long for the width of a phone";
  await tab.setContent(
    chartPage(
      'data-chart="paired"',
      [`data-label="${long}">Now`, 'data-label="then">Then'],
      [day(1, 3, 4), day(2, 4, 5)],
    ),
  );
  await tab.locator(".chart .bar").first().waitFor({ state: "attached" });
  assert.match(errors[0], /^No place for the names a name that/);
  await tab.context().close();
});

test("a ranked bar has its whole name and its value, and one has the unit", async () => {
  const [name] = Object.keys(HARD).filter((key) => key.startsWith("ranked"));
  for (const width of WIDTHS) {
    const [{ texts, names, marks }] = await draw(HARD[name], { width });
    const of = (kind) => texts.filter((each) => each.name === kind);
    const whole = (words) => words.join("").replace(/\s/g, "");
    const labels = of("bar-label");
    assert.equal(whole(labels.map(({ text }) => text)), whole(names));
    assert.deepEqual(
      of("value").map(({ text }) => text),
      ["12,345.67 queue hours", "7100", "0"],
    );
    assert.deepEqual(
      of("gap").map(({ text }) => text),
      ["no data"],
    );
    assert.deepEqual(
      marks.map(({ role }) => role),
      ["focal", "ink", "ink", "ink"],
    );
    // On a phone the names stand over their bars.
    assert.equal(labels.length > names.length, width === 390);
    // A name with no space breaks after a slash, and not in a word.
    const path = names.find((each) => each.includes("/"));
    const lines = labels.map(({ text }) => text);
    lines.splice(
      0,
      lines.findIndex((text) => text.includes("/")),
    );
    while (lines.join("").length > path.length) lines.pop();
    assert.equal(lines.join(""), path);
    assert.equal(lines.length > 1, width === 390);
    assert.ok(lines.slice(0, -1).every((line) => line.endsWith("/")));
  }
});

const SEVEN = HARD["seven panels with long names"];

test("the panels share one scale, and a phone has two in a row", async () => {
  for (const page of [REPORT, SEVEN])
    for (const width of WIDTHS) {
      const chart = (await draw(page, { width })).at(-1);
      const panels = panelsOf(chart);
      const seen = new Map();
      let shared = 0;
      panels.forEach(({ heights, values }, k) =>
        values.forEach((value, i) => {
          const other = seen.get(value) ?? { k, height: heights[i] };
          assert.ok(
            Math.abs(heights[i] - other.height) < 0.05,
            `${width} px: ${value} has two heights`,
          );
          shared += other.k !== k;
          seen.set(value, other);
        }),
      );
      assert.ok(shared, "one value is in two panels");
      for (const { width: wide } of panels) assert.ok(wide >= 148, `${wide}`);
      const lanes = new Set(panels.map(({ left }) => left)).size;
      const wide = page === REPORT ? 5 : 4;
      assert.equal(lanes, width === 390 ? 2 : wide);
      assert.equal(chart.texts.filter(({ name }) => name === "tick").length, 0);
    }
});

test("a panel has its whole name, its last number and the words of its gap", async () => {
  for (const width of WIDTHS) {
    const chart = (await draw(SEVEN, { width })).at(-1);
    const of = (kind) => chart.texts.filter(({ name }) => name === kind);
    assert.equal(
      of("series-label")
        .map(({ text }) => text)
        .join(" "),
      chart.heads.slice(1).join(" "),
    );
    assert.deepEqual(
      of("value").map(({ text }) => text),
      ["53", "60", "1,345.25", "540 minutes", "75", "0", "53"],
    );
    assert.deepEqual(
      chart.roles,
      chart.heads.slice(1).map((name) => (name === "Review" ? "focal" : "ink")),
    );
    assert.equal(
      scaleOf(chart),
      "Each panel: 1 December to 5 December, 0 to 1,500 minutes",
    );
    const gaps = of("gap").map(({ text }) => text);
    assert.ok(gaps.includes("no data") && gaps.includes("–"), gaps.join());
    assert.equal(chart.bands[4].split("M").length - 1, 2);
  }
  const [plain] = await draw(SEVEN.replace(' data-focal="Review"', ""));
  assert.deepEqual([...new Set(plain.roles)], ["focal"]);
});

test("the frames of a pair start and end on one line, and each source follows", async () => {
  const tab = await openPage(REPORT, { width: 1360 });
  const pairs = await tab.evaluate(() =>
    [...document.querySelectorAll(".grid.two")].map((pair) =>
      [...pair.querySelectorAll(":scope > .figure")].map((figure) => {
        const frame = figure
          .querySelector(".chart-plot")
          .getBoundingClientRect();
        const drawing = figure
          .querySelector(".chart-svg")
          .getBoundingClientRect();
        const source = figure.querySelector(".source").getBoundingClientRect();
        return {
          top: frame.top,
          bottom: frame.bottom,
          height: drawing.height,
          lean: drawing.top - frame.top - (frame.bottom - drawing.bottom),
          gap: source.top - frame.bottom,
        };
      }),
    ),
  );
  await tab.context().close();
  const near = (a, b) => Math.abs(a - b) < 0.75;
  // One pair of the page has a drawing that is shorter than the other one.
  assert.ok(pairs.some(([a, b]) => Math.abs(a.height - b.height) > 40));
  for (const [a, b] of pairs) {
    assert.ok(
      near(a.top, b.top) && near(a.bottom, b.bottom),
      "one frame is longer",
    );
    assert.ok(
      near(a.gap, b.gap) && a.gap < 20,
      "a source line is far from its frame",
    );
    assert.ok(
      near(a.lean, 0) && near(b.lean, 0),
      "a drawing is not in the middle",
    );
  }
});

test("the report with charts has no fault", async () => {
  assert.deepEqual(await faultsOf(REPORT), []);
});
