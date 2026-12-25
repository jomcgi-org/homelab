// The meter: its cells, its bar and its words.
import assert from "node:assert/strict";
import { test } from "node:test";
import { faultsOf, openPage } from "./browser.mjs";
import { KIT_CSS } from "./rules.mjs";

const REPORT = "report-charts.html";
const meterPage = (value, max, words, unit = "slots") =>
  `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Meter</title>
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <link rel="stylesheet" href="${KIT_CSS}"><script defer src="${KIT_CSS.replace(/css$/, "js")}"></script></head>
  <body><main class="page"><h1>Planted</h1><div class="meter" data-value="${value}" data-max="${max}" data-unit="${unit}">
  <p class="meter-label">${words}</p></div></main></body></html>`;

/** Runs in the page: the cells and the bar of the meter, in px. */
const partsOf = () => {
  const boxes = (selector) =>
    [...document.querySelectorAll(`.meter ${selector}`)].map((e) => {
      const { x, y, width, height } = e.getBoundingClientRect();
      const { fill } = getComputedStyle(e);
      return { on: "on" in e.dataset, x, y, width, height, fill };
    });
  return {
    cells: boxes(".meter-cell"),
    bars: boxes(".bar"),
    tracks: boxes(".meter-track"),
  };
};

test("30 units are 30 cells in rows of 15, and 22 are on", async () => {
  for (const width of [390, 1360]) {
    const tab = await openPage(REPORT, { width });
    const { cells, bars } = await tab.evaluate(partsOf);
    await tab.context().close();
    assert.equal(cells.length, 30);
    assert.deepEqual(
      cells.map(({ on }) => on),
      cells.map((_, i) => i < 22),
    );
    assert.equal(bars.length, 0);
    const rows = Map.groupBy(cells, ({ y }) => Math.round(y));
    assert.deepEqual(
      [...rows.values()].map((row) => row.length),
      [15, 15],
    );
    assert.equal(new Set(cells.map(({ fill }) => fill)).size, 2);
    for (const cell of cells)
      assert.ok(Math.abs(cell.width - cell.height) < 0.1 && cell.width > 20);
  }
});

test("400 units are one bar from zero, and so is a part of a unit", async () => {
  for (const [value, max, words] of [
    [120, 400, "<b>120 of 400</b> slots in use"],
    [2.5, 10, "2.5 of 10 slots in use"],
  ]) {
    const tab = await openPage(meterPage(value, max, words));
    const { cells, bars, tracks } = await tab.evaluate(partsOf);
    await tab.context().close();
    assert.deepEqual([cells.length, bars.length], [0, 1]);
    assert.ok(Math.abs(bars[0].x - tracks[0].x) < 1.1);
    const factor = bars[0].width / tracks[0].width / (value / max);
    assert.ok(factor >= 0.95 && factor <= 1.05, `${factor}`);
  }
});

test("the page has the words of a meter, and a screen reader gets only them", async () => {
  for (const script of [true, false]) {
    const tab = await openPage(REPORT, { script });
    const meter = tab.locator(".meter");
    assert.ok(await tab.locator(".meter-label").isVisible());
    assert.equal(await meter.locator("svg").count(), script ? 1 : 0);
    assert.equal(
      await meter.ariaSnapshot(),
      "- paragraph: 22 of 30 slots in use",
    );
    await tab.context().close();
  }
});

test("a meter with a fault has its words, and the console says why", async () => {
  for (const [page, reason] of [
    [meterPage(32, 30, "32 of 30 slots"), /not between 0 and data-max/],
    [meterPage("many", 30, "many slots"), /not between 0 and data-max/],
    [meterPage(22, 30, "most slots are in use"), /do not say the value/],
    [meterPage(22, 30, "22 of 30 in use"), /do not say the value/],
  ]) {
    const tab = await openPage("<!doctype html><title>Empty</title>");
    const errors = [];
    tab.on("console", (message) => errors.push(message.text()));
    await tab.setContent(page);
    await tab.waitForFunction(() => globalThis.Kit);
    await tab.evaluate(() => {});
    assert.equal(errors.length, 1, errors.join());
    assert.match(errors[0], reason);
    assert.equal(await tab.locator(".meter svg").count(), 0);
    assert.ok(await tab.locator(".meter-label").isVisible());
    await tab.context().close();
  }
});

test("a meter with a bar has no fault", async () => {
  const page = meterPage(1200, 4000, "<b>1,200 of 4,000</b> slots in use");
  assert.deepEqual(await faultsOf(page), []);
});
