// Stats and Table when the text needs more room than usual.
import assert from "node:assert/strict";
import { test } from "node:test";
import { openPage } from "./browser.mjs";
import { KIT_CSS } from "./rules.mjs";

const page = (body) =>
  `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Room</title><link rel="stylesheet" href="${KIT_CSS}"></head><body><main class="page"><section class="section"><div class="section-body">${body}</div></section></main></body></html>`;

/** Runs in the page: what stands on two lines, by whole text or by word. */
function broken({ selector, whole }) {
  const range = document.createRange();
  return [...document.querySelectorAll(selector)].flatMap(({ firstChild }) =>
    [...firstChild.data.matchAll(whole ? /.+/g : /\S+/g)]
      .filter(({ 0: text, index }) => {
        range.setStart(firstChild, index);
        range.setEnd(firstChild, index + text.length);
        const tops = [...range.getClientRects()].map((r) => Math.round(r.top));
        return new Set(tops).size > 1;
      })
      .map(([text]) => text),
  );
}

const STATS = [
  ["Measurements", "123,456", "0 failures, 0 warnings"],
  ["Reconciliations", "12,345.67", "in the last 28 days"],
  ["Infrastructure cost", "88,888 ms", "in the last 28 days"],
  ["Notifications", "99.95%"],
];
const stats = page(
  `<dl class="stats">${STATS.map(
    ([name, value, delta], i) =>
      `<div class="stat${i ? "" : " lead"}"><dt>${name}</dt><dd class="value">${value}</dd>${delta ? `<dd class="delta">${delta}</dd>` : ""}</div>`,
  ).join("")}</dl>`,
);

for (const [base, width, under] of [
  [16, 320, true],
  [16, 360, false],
  [16, 375, false],
  [16, 390, false],
  [24, 390, true],
  [24, 800, false],
  [24, 1360, false],
])
  test(`Stats: a base size of ${base} px at ${width} px`, async () => {
    const tab = await openPage(stats, { width });
    await tab.evaluate((size) => {
      document.documentElement.style.fontSize = `${size}px`;
    }, base);
    const words = { selector: ".stat dt, .stat .delta" };
    assert.deepEqual(await tab.evaluate(broken, words), []);
    const values = { selector: ".stat .value", whole: true };
    assert.deepEqual(await tab.evaluate(broken, values), []);
    const seen = await tab.evaluate(() => {
      const box = (e) => e.getBoundingClientRect();
      const under = [...document.querySelectorAll(".stat")].map(
        (e) =>
          box(e.querySelector("dt")).top >=
          box(e.querySelector(".value")).bottom - 1,
      );
      return {
        under: [...new Set(under)],
        beyond: document.documentElement.scrollWidth - innerWidth,
      };
    });
    assert.deepEqual(seen, { under: [under], beyond: 0 });
    await tab.context().close();
  });

const PROSE =
  "The gate reads each pair in five views, and it fails the run when one value is under its floor.";
const table = (head, row) =>
  `<p>${PROSE} ${PROSE}</p><div class="table-wrap" tabindex="0" role="region" aria-label="Room"><table class="table"><thead><tr>${head.map((text) => `<th scope="col">${text}</th>`).join("")}</tr></thead><tbody><tr>${row.join("")}</tr></tbody></table></div>`;
const num = (text) => `<td class="num">${text}</td>`;

async function measureTable(body, width, media = "screen") {
  const tab = await openPage(page(body), { width });
  await tab.emulateMedia({ media });
  const result = await tab.evaluate(() => {
    const wrap = document.querySelector(".table-wrap");
    const probe = document.createElement("p");
    probe.textContent = "x ".repeat(900);
    wrap.before(probe);
    const text = probe.getBoundingClientRect().width;
    // The room of 22 characters in the text of a cell.
    probe.style.cssText = "width: 22ch; font-size: var(--fact-size)";
    const floor = probe.getBoundingClientRect().width;
    probe.remove();
    const cell = document.querySelector("td.prose");
    const { paddingLeft, paddingRight } = cell ? getComputedStyle(cell) : {};
    return {
      floor:
        cell &&
        cell.getBoundingClientRect().width -
          parseFloat(paddingLeft) -
          parseFloat(paddingRight) >=
          floor - 0.5,
      over: Math.round(wrap.getBoundingClientRect().width - text),
      scrolls: wrap.scrollWidth > wrap.clientWidth,
      page: document.documentElement.scrollWidth - innerWidth,
    };
  });
  if (media === "screen") {
    const numbers = { selector: "td.num", whole: true };
    assert.deepEqual(await tab.evaluate(broken, numbers), []);
  }
  await tab.context().close();
  return result;
}

const prose = `<td class="prose" data-label="Note">${PROSE}</td>`;
const numbers = (count) => [
  Array.from({ length: count }, (_, i) => `p${i + 1}`),
  Array.from({ length: count }, () => num("1,284 ms")),
];

test("Table: prose wraps in its cell, and the table is as wide as the text", async () => {
  const body = table(
    ["Gate", "What it reads", "Limit"],
    ["<th scope='row'>Contrast</th>", prose, num("1,284 ms")],
  );
  assert.deepEqual(await measureTable(body, 1360), {
    floor: true,
    over: 0,
    scrolls: false,
    page: 0,
  });
});

test("Table: numbers that cannot wrap make the table grow, and then scroll", async () => {
  const [head, row] = numbers(9);
  const body = table(["Service", ...head], ["<td>Hub</td>", ...row]);
  const wide = await measureTable(body, 1360);
  assert.ok(wide.over > 50, `${wide.over} px over the text`);
  assert.equal(wide.scrolls, false);
  assert.equal((await measureTable(body, 390)).scrolls, true);
});

test("Table: prose next to many numbers keeps the room for 22 characters", async () => {
  const [head, row] = numbers(6);
  const body = table(
    ["Service", ...head, "Note"],
    ["<th scope='row'>Artifact edge</th>", ...row, prose],
  );
  const { over, ...wide } = await measureTable(body, 1360);
  assert.deepEqual(wide, { floor: true, scrolls: false, page: 0 });
  assert.ok(over > 0 && over < 300, `${over} px over the text`);
  const phone = await measureTable(body, 390);
  assert.deepEqual([phone.scrolls, phone.page], [true, 0]);
});

test("Table: the floor of prose does not apply in a record and on paper", async () => {
  const [head, row] = numbers(8);
  const body = table(
    ["Service", ...head, "Note", "Note", "Note"],
    ["<th scope='row'>Artifact edge</th>", ...row, prose, prose, prose],
  );
  const stack = body.replace('class="table"', 'class="table stack"');
  const records = await measureTable(stack, 390);
  assert.deepEqual([records.scrolls, records.page], [false, 0]);
  // The margins of the kit leave 673 px of A4.
  assert.equal((await measureTable(body, 673, "print")).page, 0);
});

test("Table: a sentence takes the full line of its record", async () => {
  const body = table(
    ["Change", "State", "Tests", "Result"],
    [
      "<th scope='row'>Cache key</th>",
      "<td data-label='State'>Shipped</td>",
      num("26 of 26"),
      prose,
    ],
  ).replace('class="table"', 'class="table stack"');
  for (const [width, full] of [
    [390, true],
    [1360, false],
  ]) {
    const tab = await openPage(page(body), { width });
    const [record, sentence] = await tab.evaluate(() =>
      ["tbody tr", "td.prose"].map((selector) =>
        Math.round(
          document.querySelector(selector).getBoundingClientRect().width,
        ),
      ),
    );
    assert.equal(sentence === record, full, `${width}: ${sentence}, ${record}`);
    await tab.context().close();
  }
});

test("Figure: a drawing in a pair does not make its column wider", async () => {
  const figure = `<figure class="figure"><figcaption class="claim">A claim</figcaption>
    <div class="chart"><div class="chart-plot"><svg width="900" height="80"></svg></div></div>
    <p class="source">Source: planted</p></figure>`;
  const tab = await openPage(
    page(`<div class="grid two">${figure}${figure}</div>`),
    { width: 1000 },
  );
  const widths = await tab.evaluate(() =>
    [".figure", ".chart"].map(
      (part) => document.querySelector(part).getBoundingClientRect().width,
    ),
  );
  const [figures, charts] = widths;
  assert.ok(figures < 500, `${figures}`);
  assert.equal(charts, figures);
});
