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
  [16, 360, false],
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

async function measureTable(body, width) {
  const tab = await openPage(page(body), { width });
  const result = await tab.evaluate(() => {
    const wrap = document.querySelector(".table-wrap");
    const probe = document.createElement("p");
    probe.textContent = "x ".repeat(900);
    wrap.before(probe);
    const cell = document.querySelector("td:not(.num)");
    const lines = cell.getBoundingClientRect().height / 20;
    const text = probe.getBoundingClientRect().width;
    probe.remove();
    return {
      wraps: lines > 2,
      over: Math.round(wrap.getBoundingClientRect().width - text),
      scrolls: wrap.scrollWidth > wrap.clientWidth,
    };
  });
  const numbers = { selector: "td.num", whole: true };
  assert.deepEqual(await tab.evaluate(broken, numbers), []);
  await tab.context().close();
  return result;
}

test("Table: prose wraps in its cell, and the table is as wide as the text", async () => {
  const body = table(
    ["Gate", "What it reads", "Limit"],
    ["<th scope='row'>Contrast</th>", `<td>${PROSE}</td>`, num("1,284 ms")],
  );
  assert.deepEqual(await measureTable(body, 1360), {
    wraps: true,
    over: 0,
    scrolls: false,
  });
});

test("Table: numbers that cannot wrap make the table grow, and then scroll", async () => {
  const count = 9;
  const body = table(
    ["Service", ...Array.from({ length: count }, (_, i) => `p${i + 1}`)],
    ["<td>Hub</td>", ...Array.from({ length: count }, () => num("1,284 ms"))],
  );
  const wide = await measureTable(body, 1360);
  assert.ok(wide.over > 50, `${wide.over} px over the text`);
  assert.equal(wide.scrolls, false);
  assert.equal((await measureTable(body, 390)).scrolls, true);
});
