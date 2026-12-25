// The first phone screen of each template shows the two things that the brief
// names for its archetype. pages.browser.test.mjs has the page checks.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import { faultsOf, openPage } from "./browser.mjs";

const names = JSON.parse(
  readFileSync(new URL("../pages/templates.json", import.meta.url), "utf8"),
);

const FIRST = {
  report: ["h1", ".stat.lead"],
  explainer: ["h1", ".flow > .node"],
  decision: ["h1", ".option.pick"],
  // The count that needs action, and a row that needs it.
  console: [".lede em", '.row[data-needs="you"]'],
  charts: ["h1", ".stat.lead"],
};

/** Runs in the page: the end of the screen, and of the first of each part. */
function ends(parts) {
  // The action bar stands on the end of the screen, so it covers that part.
  const bar = document.querySelector(".actionbar")?.getBoundingClientRect().top;
  return {
    screen: Math.min(innerHeight, bar ?? innerHeight),
    parts: parts.map((part) => {
      const first = document.querySelector(part);
      return first?.checkVisibility() && first.textContent.trim()
        ? first.getBoundingClientRect().bottom
        : Number.NaN;
    }),
  };
}

/** The parts that the first phone screen does not show in full. */
async function hidden(page, parts, options) {
  const tab = await openPage(page, { width: 390, ...options });
  assert.deepEqual(tab.viewportSize(), { width: 390, height: 844 });
  const found = await tab.evaluate(ends, parts);
  await tab.context().close();
  return parts.filter((_, i) => !(found.parts[i] <= found.screen));
}

test("each template has its two things", () =>
  assert.deepEqual(Object.keys(FIRST), Object.keys(names)));

for (const [name, parts] of Object.entries(FIRST))
  test(`the first phone screen of the template ${name}`, async () => {
    for (const script of [true, false])
      assert.deepEqual(await hidden(names[name], parts, { script }), []);
  });

test("a template that is three years old has no fault", async () => {
  // Then each as-of time has its longest age and the mark for late.
  for (const page of new Set(Object.values(names)))
    assert.deepEqual(await faultsOf(page, { now: "2029-12-25T12:00Z" }), []);
});

test("the count of the console is of the rows that need the reader", async () => {
  const tab = await openPage(names.console, { script: false });
  const { count, rows } = await tab.evaluate(() => ({
    count: document.querySelector(".lede em").textContent,
    rows: document.querySelectorAll('.row[data-needs="you"]').length,
  }));
  assert.equal(count, `${rows} items`);
});

test("planted: a part below the first screen, and a part that is not there", async () => {
  const page = `<!doctype html><title>Planted</title><h1>Claim</h1>
    <p style="margin-top: 900px">Low</p><b hidden>Hidden</b>`;
  assert.deepEqual(await hidden(page, ["h1", "p", "b", "i"]), ["p", "b", "i"]);
});
