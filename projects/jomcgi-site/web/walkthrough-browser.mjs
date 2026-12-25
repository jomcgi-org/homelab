// Each chapter of the homelab walkthrough and each state that a control of it
// opens, under the shared page check, in Chromium (HOME-2698). The house page
// check measures each chapter as it opens, at 390 and 1360 px.
// CI target :walkthrough_browser_test.
// Usage: node walkthrough-browser.mjs <dist> <folder of the factory fixtures>
import assert from "node:assert/strict";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { after, before, test } from "node:test";
import { launchBrowser } from "../../shared/design-system/check/browser.mjs";
import { LIMITS } from "../../shared/design-system/check/check.mjs";
import { pageTools } from "../../shared/design-system/check/page-tools.mjs";
import { BEACON, siteServer } from "./preview-shots.mjs";

const [dist, fixtures] = process.argv.slice(2).map((path) => resolve(path));
// Chromium treats an existing output as unpacked, so this process gets a
// folder of its own.
const root = mkdtempSync(join(process.env.TEST_TMPDIR ?? tmpdir(), "walk-"));
process.env.TMPDIR = root;
const server = siteServer(dist, fixtures);
let browser;
before(async () => {
  await new Promise((done) => server.listen(0, "127.0.0.1", done));
  browser = await launchBrowser();
});
after(async () => {
  await browser?.close();
  server.closeAllConnections();
  await new Promise((done) => server.close(done));
  rmSync(root, { recursive: true, force: true });
});

/** The faults of the page as it is now. The brand link is part of each page. */
async function faults(page, width) {
  // A control moves to its new colours over a short time.
  await page.evaluate(() => {
    for (const move of document.getAnimations()) move.finish();
  });
  const tools = await page.evaluateHandle(pageTools, {
    width,
    phone: width < 1360,
    tick: ".tick",
    limits: LIMITS,
  });
  const found = await tools.evaluate((t) => t.audit());
  await tools.dispose();
  return found
    .filter(({ element }) => !element.startsWith("a.site-brand "))
    .map(({ check, element, value }) => `${check}: ${element}: ${value}`);
}

/** What is wrong with the drawing of the map. It runs in the page. */
function drawingFaults() {
  const svg = document.querySelector(".wt-map-svg");
  const all = (selector) => [...svg.querySelectorAll(selector)];
  const boxOf = (el) => {
    const { x, y, width, height } = el.getBBox();
    return { el, left: x, right: x + width, top: y, bottom: y + height };
  };
  const meet = (a, b) =>
    a.left < b.right &&
    b.left < a.right &&
    a.top < b.bottom &&
    b.top < a.bottom;
  const inside = (a, b) =>
    a.left >= b.left &&
    a.right <= b.right &&
    a.top >= b.top &&
    a.bottom <= b.bottom;
  // Each edge runs along the axes, so each part of it is a flat box.
  const edges = all("polyline, line").flatMap((el) => {
    const points =
      el.tagName === "line"
        ? [
            [el.x1, el.y1],
            [el.x2, el.y2],
          ].map((point) => point.map((value) => value.baseVal.value))
        : [...el.points].map(({ x, y }) => [x, y]);
    return points.slice(1).map(([x, y], i) => ({
      el,
      left: Math.min(x, points[i][0]) - 1,
      right: Math.max(x, points[i][0]) + 1,
      top: Math.min(y, points[i][1]) - 1,
      bottom: Math.max(y, points[i][1]) + 1,
    }));
  });
  const shapes = all("rect, circle").map(boxOf);
  // The line box of a text has room over its capitals and under its descenders.
  const labels = all("text").map((el) => {
    const box = boxOf(el);
    const height = box.bottom - box.top;
    return {
      ...box,
      top: box.top + height * 0.18,
      bottom: box.bottom - height * 0.1,
    };
  });
  const faults = [];
  for (const label of labels) {
    const { el } = label;
    const own = el.classList.contains("wt-node-badge-text")
      ? el.parentElement.querySelector("circle")
      : el.parentElement.querySelector(":scope > rect");
    const holder = shapes.find((shape) => shape.el === own);
    if (holder && !inside(label, holder))
      faults.push(`${el.textContent} passes its shape`);
    // The circle of a step number covers what is under it.
    if (own?.tagName === "circle") continue;
    for (const other of [...edges, ...shapes, ...labels])
      if (other.el !== el && other !== holder && meet(label, other))
        faults.push(
          `${el.textContent} lies over ${other.el.textContent || other.el.outerHTML}`,
        );
  }
  const frame = svg.parentElement.getBoundingClientRect();
  const active = svg
    .querySelector("[data-state='active'] rect")
    .getBoundingClientRect();
  if (active.left < frame.left || active.right > frame.right)
    faults.push("the active box is not in view");
  return faults;
}

for (const width of [320, 390, 1360])
  test(`each state is readable at ${width} px`, async () => {
    const phone = width < 1360;
    const context = await browser.newContext({
      viewport: { width, height: phone ? 844 : 900 },
      isMobile: phone,
      hasTouch: phone,
      reducedMotion: "reduce",
    });
    try {
      const page = await context.newPage();
      await page.route(BEACON, (route) =>
        route.fulfill({ contentType: "text/javascript", body: "" }),
      );
      const { port } = server.address();
      await page.goto(`http://127.0.0.1:${port}/blog/homelab-walkthrough`);
      await page.waitForLoadState("networkidle");
      await page.evaluate(() => document.fonts.ready);
      const press = (control) => (phone ? control.tap() : control.click());
      const wrong = [];
      let states = 0;
      const look = async (name, more = []) => {
        states += 1;
        for (const fault of [...(await faults(page, width)), ...more])
          wrong.push(`${name}: ${fault}`);
      };
      const chapters = page.locator(".wt-chapter-btn");
      assert.equal(await chapters.count(), 5);
      for (const chapter of await chapters.all()) {
        await press(chapter);
        const name = (await chapter.innerText()).replace(/\s+/g, " ");
        const picks = page.locator(
          ".wt-journey-btn:visible, .wt-rail-btn:visible, .wt-seg-btn:visible",
        );
        if (!(await picks.count())) await look(name);
        for (const pick of await picks.all()) {
          await press(pick);
          assert.equal(await pick.getAttribute("aria-pressed"), "true");
          const state = `${name}, ${(await pick.innerText()).replace(/\s+/g, " ")}`;
          const steps = await page.locator(".wt-dot-btn:visible").all();
          if (!steps.length) await look(state);
          for (const [i, step] of steps.entries()) {
            // A phone taps the step. A keyboard goes to the next one.
            if (phone) await press(step);
            else if (i) await page.keyboard.press("ArrowRight");
            assert.equal(await step.getAttribute("aria-current"), "step");
            await look(
              `${state}, step ${i + 1}`,
              await page.evaluate(drawingFaults),
            );
          }
        }
      }
      // Two chapters with one state, 31 steps, 5 attempts and 3 failures.
      assert.equal(states, 41);
      // The console, because the runner cuts and quotes a long message.
      if (wrong.length) console.log(wrong.join("\n"));
      assert.equal(wrong.length, 0, "a state has a fault");
    } finally {
      await context.close();
    }
  });
