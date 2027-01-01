// The marks of the states and the ring of the search field on the built Factory
// pages, in Chromium (HOME-2680). The size, the colour and the draw of the
// charts of Metrics (HOME-2710), and of the overview and a project page
// (HOME-2712), with three invented snapshots. The first HTML of each kind of
// address, whose head stands still until the data is there (HOME-2769). The
// places of the head and of the panel of a session (HOME-2772), and the row of
// its turns on a narrow page (HOME-2775). The heights of its last controls
// (HOME-2777).
// CI target :factory_browser_test.
// Usage: node factory-browser.mjs <dist> <folder of the factory fixtures>
import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { after, before, test } from "node:test";
import axe from "axe-core";
import { launchBrowser } from "../../shared/design-system/check/browser.mjs";
import {
  overviewFiles,
  VARIANT_NOW,
  VARIANTS,
  variantFiles,
} from "./factory-variants.mjs";
import { BEACON, siteServer } from "./preview-shots.mjs";

const [dist, fixtures] = process.argv.slice(2).map((path) => resolve(path));

// Chromium treats an existing output as unpacked, so this process gets a
// folder of its own.
const root = mkdtempSync(join(process.env.TEST_TMPDIR ?? tmpdir(), "marks-"));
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

/** Opens a page of the site and gives what `read` returns there. */
async function look(path, { width, shows }, read) {
  const context = await browser.newContext({
    viewport: { width, height: 900 },
  });
  try {
    const page = await context.newPage();
    const refused = [];
    page.on("console", (message) => {
      if (/Content Security Policy/.test(message.text()))
        refused.push(message.text());
    });
    await page.route(BEACON, (route) =>
      route.fulfill({ contentType: "text/javascript", body: "" }),
    );
    await page.goto(`http://127.0.0.1:${server.address().port}${path}`);
    await page.locator(shows).first().waitFor();
    const found = await page.evaluate(read);
    assert.deepEqual(refused, []);
    return found;
  } finally {
    await context.close();
  }
}

test("each state has its own mark, in the look of the kit", async () => {
  for (const width of [390, 1360]) {
    const labels = await look(
      "/factory/work",
      { width, shows: ".work-row .state" },
      () => {
        const title = getComputedStyle(document.querySelector("h1")).color;
        return [...document.querySelectorAll(".work-row .state")].map(
          (label) => {
            const word = getComputedStyle(label);
            const mark = getComputedStyle(label, "::before");
            return {
              key: label.dataset.state,
              mask: mark.maskImage,
              size: `${mark.width} ${mark.height}`,
              word: `${word.fontSize} ${word.fontWeight}`,
              ink: word.color === title,
            };
          },
        );
      },
    );
    assert.equal(
      labels
        .map(({ key }) => key)
        .sort()
        .join(" "),
      "merging review running shipped stopped",
    );
    assert.equal(new Set(labels.map(({ mask }) => mask)).size, 5);
    for (const { key, mask, size, word, ink } of labels) {
      assert.match(mask, /^url\("data:image\/svg/, key);
      assert.deepEqual([size, word, ink], ["14px 14px", "14px 600", true], key);
    }
  }
});

test("the marks of a list share one left edge", async () => {
  const { rows, short } = await look(
    "/factory/work",
    { width: 1360, shows: ".work-row .state" },
    () => {
      const edges = () =>
        [...document.querySelectorAll(".work-row")].map((row) => [
          row.querySelector("time").textContent,
          row.querySelector(".state").getBoundingClientRect().left,
        ]);
      const rows = edges();
      // The fixture has one project, so one row gets a shorter name.
      document.querySelector(".work-beside").textContent = "Short";
      return { rows, short: edges() };
    },
  );
  assert.ok(rows.some(([fact]) => fact.startsWith("Merged ")));
  assert.ok(rows.some(([fact]) => !fact.startsWith("Merged ")));
  for (const list of [rows, short])
    assert.equal(new Set(list.map(([, left]) => left)).size, 1, `${list}`);
});

test("the search field has one focus ring and keeps its size", async () => {
  for (const width of [390, 1360]) {
    const { rest, focus } = await look(
      "/factory/work",
      { width, shows: ".work-fields input" },
      () => {
        const input = document.querySelector(".work-fields input");
        const box = input.closest(".astryx-text-input");
        const read = () => {
          // The component moves to its focus colours over a short time.
          for (const move of box.getAnimations()) move.finish();
          const { borderColor, boxShadow, outlineStyle, outlineWidth } =
            getComputedStyle(box);
          const { x, y, width, height } = box.getBoundingClientRect();
          return {
            input: getComputedStyle(input).outlineStyle,
            ring: outlineStyle === "none" ? "none" : outlineWidth,
            box: [borderColor, boxShadow, x, y, width, height].join(" "),
          };
        };
        const rest = read();
        input.focus();
        return { rest, focus: read() };
      },
    );
    assert.equal(rest.ring, "none");
    assert.deepEqual(focus, { input: "none", ring: "2px", box: rest.box });
  }
});

/** Counts each animation that a script starts on a mark or a value of a chart,
 * by the place of its figure. It runs in the page before the scripts of it. */
function countStrokes() {
  window.strokes = {};
  const animate = Element.prototype.animate;
  Element.prototype.animate = function (...given) {
    const figure = this.closest("figure");
    if (figure && this.closest("svg")) {
      const place = [...document.querySelectorAll("figure")].indexOf(figure);
      window.strokes[place] = (window.strokes[place] ?? 0) + 1;
    }
    return animate.apply(this, given);
  };
}

/** Opens a page with the files of an invented snapshot, and gives it to `run`
 * when `ready` is true in the page. */
async function visit(
  path,
  files,
  { width, reduced = false, colorScheme },
  ready,
  run,
) {
  const phone = width === 390;
  const context = await browser.newContext({
    viewport: { width, height: phone ? 844 : 900 },
    ...{ isMobile: phone, hasTouch: phone },
    colorScheme,
    reducedMotion: reduced ? "reduce" : "no-preference",
  });
  try {
    const page = await context.newPage();
    const faults = [];
    page.on("pageerror", (error) => faults.push(String(error)));
    page.on("console", (message) => {
      if (/Content Security Policy/.test(message.text()))
        faults.push(message.text());
    });
    // The age of the data counts from the clock of the reader.
    await page.clock.setFixedTime(new Date(VARIANT_NOW));
    await page.addInitScript(countStrokes);
    await page.route(BEACON, (route) =>
      route.fulfill({ contentType: "text/javascript", body: "" }),
    );
    await page.route("**/data/factory/**", (route) => {
      const body = files.get(new URL(route.request().url()).pathname);
      return route.fulfill(
        body
          ? { contentType: "application/json", body }
          : { status: 404, body: "" },
      );
    });
    await page.goto(`http://127.0.0.1:${server.address().port}${path}`);
    await page.waitForFunction(ready);
    await run(page);
    assert.deepEqual(faults, []);
  } finally {
    await context.close();
  }
}

/** Opens Metrics with an invented snapshot and gives the page to `run`. */
const metrics = (variant, options, run) =>
  visit(
    "/factory/metrics",
    variantFiles(variant),
    options,
    // Seven charts: six plots and the table of the models.
    () =>
      [...document.querySelectorAll(".metrics figure")].filter((figure) =>
        figure.querySelector("[data-mark]"),
      ).length === 7,
    run,
  );

/** Puts each figure in the window, and waits until its draw has ended. */
async function readAll(page) {
  for (const figure of await page.locator(".metrics figure").all()) {
    await figure.locator(".chart").scrollIntoViewIfNeeded();
    // The draw starts at a report of the browser after the scroll.
    await page.waitForTimeout(150);
    await page.waitForFunction(
      () =>
        !document
          .getAnimations()
          .some(
            ({ playState, effect }) =>
              playState === "running" && effect.target.closest("figure svg"),
          ),
    );
  }
}

test("the first screen of Metrics on a phone has the claim and a number", async () => {
  for (const variant of VARIANTS)
    await metrics(variant, { width: 390 }, async (page) => {
      const { claim, numbers, wide } = await page.evaluate(() => {
        const box = (element) => element.getBoundingClientRect();
        return {
          claim: box(document.querySelector("h1")).bottom,
          numbers: [...document.querySelectorAll(".metrics-keys dl > div")].map(
            (number) => [box(number).top, box(number).bottom],
          ),
          wide: document.documentElement.scrollWidth,
        };
      });
      assert.equal(numbers.length, 3);
      assert.ok(claim < 844, `${variant}: the claim ends at ${claim}`);
      assert.ok(numbers[0][1] < 844, `${variant}: ${numbers[0]}`);
      assert.ok(numbers[1][0] < 844, `${variant}: ${numbers[1]}`);
      assert.equal(wide, 390);
    });
});

test("Metrics has readable text, high lead charts and few colours", async () => {
  for (const variant of VARIANTS)
    for (const width of [390, 1360])
      await metrics(variant, { width }, async (page) => {
        const found = await page.evaluate(() => {
          const words = document.createTreeWalker(
            document.querySelector(".metrics"),
            NodeFilter.SHOW_TEXT,
          );
          const small = [];
          while (words.nextNode()) {
            const { parentElement, data } = words.currentNode;
            const size = parseFloat(getComputedStyle(parentElement).fontSize);
            const least = parentElement.closest("svg") ? 12 : 14;
            if (data.trim() && size < least) small.push(`${data}: ${size} px`);
          }
          const colours = [...document.querySelectorAll(".metrics figure")].map(
            (figure) => {
              const used = new Set();
              // A value is text, in ink.
              for (const mark of figure.querySelectorAll(
                '[data-mark]:not([data-mark="value"])',
              )) {
                const { fill, stroke } = getComputedStyle(mark);
                for (const paint of [fill, stroke])
                  if (paint !== "none") used.add(paint);
              }
              return used.size;
            },
          );
          const lead = [...document.querySelectorAll("[data-tall] svg")];
          return {
            small,
            colours,
            heights: lead.map((svg) =>
              Math.round(svg.getBoundingClientRect().height),
            ),
          };
        });
        assert.deepEqual(found.small, []);
        assert.deepEqual(found.heights, [230, 230, 230]);
        // The focal hue, the grey of the others and the ground of the chart.
        for (const count of found.colours) assert.ok(count <= 3, `${count}`);
      });
});

test("each chart of Metrics draws once", async () => {
  for (const width of [390, 1360])
    await metrics("fresh", { width }, async (page) => {
      await readAll(page);
      const first = await page.evaluate(() => ({ ...window.strokes }));
      assert.deepEqual(Object.keys(first), ["0", "1", "2", "3", "4", "5", "6"]);
      await page.evaluate(() => scrollTo(0, 0));
      await readAll(page);
      assert.deepEqual(await page.evaluate(() => window.strokes), first);
    });
});

test("with less motion asked, no chart of Metrics moves", async () => {
  await metrics("fresh", { width: 390, reduced: true }, async (page) => {
    await readAll(page);
    assert.deepEqual(await page.evaluate(() => window.strokes), {});
  });
});

test("a press on a chart of Metrics ends its draw", async () => {
  await metrics("fresh", { width: 1360 }, async (page) => {
    const chart = page.locator(".metrics figure .chart").first();
    // The draw would take longer than the test if nothing ended it.
    await page.evaluate(() => {
      const play = Animation.prototype.play;
      Animation.prototype.play = function () {
        this.playbackRate = 0.001;
        return play.call(this);
      };
    });
    await chart.scrollIntoViewIfNeeded();
    const moving = () =>
      chart.evaluate(
        (element) => element.getAnimations({ subtree: true }).length,
      );
    await page.waitForFunction(() =>
      document
        .getAnimations()
        .some(({ effect }) => effect.target.closest?.("[data-mark]")),
    );
    assert.notEqual(await moving(), 0);
    await chart.click();
    assert.equal(await moving(), 0);
  });
});

/** Runs on a figure: the rows of the table that a screen reader gets, each with
 * its name and "head cell" for each number. Bars give the cells alone. */
function rowsOf(figure) {
  const table = [...figure.querySelectorAll("table")].find(
    (each) => !each.closest('[aria-hidden="true"]'),
  );
  const heads = [...table.tHead.rows[0].cells].map((cell) => cell.textContent);
  const bare = figure.querySelector('[data-mark="row"]') !== null;
  return [...table.tBodies[0].rows].map((row) =>
    [...row.cells].map(({ textContent: text }, i) =>
      i && !bare && /\d/.test(text) ? `${heads[i]} ${text}` : text,
    ),
  );
}
/** Runs on a figure: the words of its answer, or null. */
function wordsOf(figure) {
  if (!figure.querySelector(".chart[data-scrub]")) return null;
  const own = figure.querySelector("tr[data-own]");
  const words = own ? own.cells : figure.querySelectorAll("[data-answer] text");
  return [...words].map((each) => each.textContent.trim());
}
/** A finger or a mouse, and the keys, get the texts of each row of the table of
 * a chart, and nothing else. */
async function answers(page, figure, width) {
  await figure.scrollIntoViewIfNeeded();
  const plot = figure.locator(".chart-plot");
  const claim = await figure.locator("figcaption").textContent();
  assert.equal(await plot.getAttribute("aria-label"), claim);
  const rows = (await figure.evaluate(rowsOf)).map((row) => row.join(" "));
  assert.ok(rows.length > 1, claim);
  // The box breaks a long name into lines, so the words count and not the lines.
  const words = async () => (await figure.evaluate(wordsOf))?.join(" ");
  const places = await figure.evaluate((each) => {
    const down = each.querySelector('[data-mark="row"]') !== null;
    const { left, right, top, bottom } = each
      .querySelector(".chart-plot svg")
      .getBoundingClientRect();
    const at = {};
    for (const mark of each.querySelectorAll("svg [data-mark][data-index]")) {
      const box = mark.getBoundingClientRect();
      if (mark.dataset.mark !== "value")
        at[mark.dataset.index] = down
          ? { x: (left + right) / 2, y: (box.top + box.bottom) / 2 }
          : { x: (box.left + box.right) / 2, y: (top + bottom) / 2 };
    }
    return at;
  });
  // The first press ends the draw, and it has its answer.
  const press = width === 390 ? page.touchscreen.tap : page.mouse.click;
  const { x, y } = places[1];
  await press.call(width === 390 ? page.touchscreen : page.mouse, x, y);
  assert.equal(await words(), rows[1], `a press: ${claim}`);
  await page.keyboard.press("Escape");
  assert.equal(await words(), undefined, `Escape: ${claim}`);

  if (width !== 390) {
    for (const [i, row] of rows.entries()) {
      await page.mouse.move(places[i].x, places[i].y);
      assert.equal(await words(), row, `the mouse: ${claim}`);
    }
    await page.mouse.move(0, 0);
    assert.equal(await words(), undefined, `the mouse leaves: ${claim}`);
  }
  await plot.focus();
  const down = await figure.locator('[data-mark="row"]').count();
  for (const row of rows) {
    await page.keyboard.press(down ? "ArrowDown" : "ArrowRight");
    assert.equal(await words(), row, `the keys: ${claim}`);
  }
  await page.keyboard.press("Home");
  assert.equal(await words(), rows[0], `Home: ${claim}`);
  const small = await figure.evaluate(
    (each) =>
      [...each.querySelectorAll("[data-answer] text")].filter(
        (text) => parseFloat(getComputedStyle(text).fontSize) < 14,
      ).length,
  );
  assert.equal(small, 0, claim);
  assert.equal(
    await page.locator(".chart[data-scrub]").count(),
    1,
    "one answer for the page",
  );
  await page.keyboard.press("Escape");

  // The marks stand in the order of their rows. All the marks of a row are at one
  // place, and the texts above do not show that.
  const { order, starts } = await figure.evaluate((each) => {
    const isDown = each.querySelector('[data-mark="row"]') !== null;
    const order = [];
    const starts = [];
    for (const mark of each.querySelectorAll("svg [data-mark][data-index]")) {
      if (mark.dataset.mark === "value") continue;
      const { left, right, top, bottom } = mark.getBoundingClientRect();
      const row = (order[mark.dataset.index] ??= []);
      row.push(isDown ? (top + bottom) / 2 : (left + right) / 2);
      if (mark.matches(".way-mark")) starts[mark.dataset.index] = left;
    }
    return { order, starts };
  });
  assert.equal(order.length, rows.length, claim);
  for (const [i, places] of order.entries()) {
    const least = Math.min(...places);
    assert.ok(Math.max(...places) - least < 1, `row ${i}: ${claim}`);
    if (i) assert.ok(least > Math.max(...order[i - 1]), `row ${i}: ${claim}`);
  }
  // The steps of a way go on in time.
  for (const [i, start] of starts.entries())
    if (i) assert.ok(start >= starts[i - 1], `step ${i}: ${claim}`);
}

/** A project of 90 days with more than 1,000 issues. */
const longBurnUp = Array.from({ length: 90 }, (_, day) => ({
  date: new Date(Date.UTC(2026, 8, 1 + day)).toISOString().slice(0, 10),
  shipped: 900 + day * 10,
  total: 1400 + day * 12,
}));

test("the plot of a project has readable numbers and dates that fit", async () => {
  const files = variantFiles("fresh", undefined, (goal) => ({
    ...goal,
    burnUp: longBurnUp,
  }));
  for (const width of [390, 1360])
    await visit(
      "/factory/goals/reading-list",
      files,
      { width },
      () => document.querySelector(".burn-up-ends"),
      async (page) => {
        const plot = page.locator(".burn-up-plot");
        const found = await plot.evaluate((element) => {
          const texts = (selector) =>
            [...element.querySelectorAll(selector)].map((text) => {
              const { left, right } = text.getBoundingClientRect();
              return { text: text.textContent, left, right };
            });
          const { left, right, height } = element
            .querySelector("svg")
            .getBoundingClientRect();
          return {
            box: { left, right, height },
            values: texts('[aria-label="left axis"] text'),
            dates: texts('[aria-label="bottom axis"] text'),
            ends: texts(".burn-up-ends text"),
            wide: document.documentElement.scrollWidth,
          };
        });
        const { box, values, dates, ends } = found;
        assert.equal(Math.round(box.height), 230);
        assert.equal(found.wide, width);
        assert.deepEqual(
          ends.map(({ text }) => text),
          ["2,468 scope", "1,790 merged"],
        );
        assert.ok(values.some(({ text }) => /^\d,\d{3}$/.test(text)));
        for (const { text } of values) assert.doesNotMatch(text, /\d{4}/);
        for (const { text, left, right } of [...values, ...dates, ...ends])
          assert.ok(
            left >= box.left && right <= box.right,
            `${width}: ${text}`,
          );
        assert.ok(dates.length >= 2, `${width}: ${dates.length} dates`);
        dates.slice(1).forEach(({ text, left }, index) => {
          assert.ok(left >= dates[index].right + 4, `${width}: ${text}`);
        });
        await answers(page, page.locator("figure:has(.burn-up-plot)"), width);
        const { last, end, top } = await plot.evaluate((element) => {
          const merged = [...element.querySelectorAll('[data-series="0"]')];
          const label = [
            ...element.querySelectorAll(".burn-up-ends text"),
          ].find((text) => text.textContent.endsWith("merged"));
          return {
            last: Number(merged.at(-1).getAttribute("cy")),
            end: Number(label.getAttribute("y")),
            top: [...element.querySelectorAll("[data-series]")].at(-1).dataset
              .series,
          };
        });
        assert.ok(Math.abs(last - end) < 0.5, `Merged: ${last}, not ${end}`);
        // The dot of Merged is over that of Scope when the two meet.
        assert.equal(top, "0");
      },
    );
});

const PLOT = ".unit-key + .chart-plot";
/** Waits until the answer of a held square is in the window. A hold moves the
 * page by the least that shows it, so the page is at rest then. */
const inWindow = (page) =>
  page.waitForFunction(() => {
    const { top, bottom } = document
      .querySelector(".unit-answer")
      .getBoundingClientRect();
    return top >= 0 && Math.floor(bottom) <= innerHeight;
  });
/** Opens the overview, or a project page, with an invented snapshot. */
const overview = (
  { variant = "old", count, path = "/factory", ...options },
  run,
) =>
  visit(
    path,
    overviewFiles(variant, { count }),
    options,
    () => document.querySelector(".foot") && document.fonts.status === "loaded",
    run,
  );

test("the transition fits the first screen and labels the same week in both schemes", async () => {
  for (const width of [390, 1360])
    for (const colorScheme of ["light", "dark"]) {
      const options = { width, colorScheme, reduced: true };
      const check = async (page) => {
        const mark = page.locator(".dashboard-chart-note").first();
        await mark.waitFor();
        assert.equal(await mark.textContent(), "T3 from 15 Dec");
        const fits = await mark.evaluate((note) => {
          const box = note.getBoundingClientRect();
          const plot = note.closest("svg").getBoundingClientRect();
          return (
            box.left >= plot.left &&
            box.right <= plot.right &&
            box.bottom <= plot.bottom &&
            parseFloat(getComputedStyle(note).fontSize) >= 14
          );
        });
        assert.ok(fits);
        assert.equal(
          await page.locator("#factory-content > .notice").count(),
          0,
        );
        assert.equal(
          await page.evaluate(() => document.documentElement.scrollWidth),
          width,
        );
      };
      await overview(
        { ...options, variant: "mixed", count: 1400 },
        async (page) => {
          await check(page);
          assert.match(
            await page.locator(".overview header").innerText(),
            /Interactive T3 sessions/,
          );
          const box = await page.locator(PLOT).boundingBox();
          assert.ok(box.y + 14 < (await page.viewportSize()).height);
        },
      );
      await metrics("mixed", options, check);
    }
});

test("the first screen of a phone has the claim and the start of the plot", async () => {
  await overview({ count: 1400, width: 390 }, async (page) => {
    const { claim, plot, high } = await page.evaluate((plot) => {
      const box = (at) => document.querySelector(at).getBoundingClientRect();
      const [claim, start] = [box("h1 em"), box(`${plot} svg`)];
      return { claim: claim.bottom, plot: start.top, high: innerHeight };
    }, PLOT);
    assert.ok(claim < high / 2, `the claim ends at ${claim}`);
    // Two rows of squares or more.
    assert.ok(plot + 14 <= high, `the plot starts at ${plot} of ${high}`);
  });
});

test("the plot is not higher than its limit, with few and with many issues", async () => {
  for (const [width, most] of [
    [390, 260],
    [1360, 130],
  ])
    for (const count of [5, 1400])
      await overview({ count, width }, async (page) => {
        const found = await page.evaluate((plot) => {
          const { height, right } = document
            .querySelector(`${plot} svg .chart-marks`)
            .getBoundingClientRect();
          return {
            ...{ height, right },
            sideways: document.documentElement.scrollWidth - innerWidth,
          };
        }, PLOT);
        const at = `${count} issues, ${width} px: ${JSON.stringify(found)}`;
        assert.ok(found.height > 0 && found.height <= most, at);
        assert.ok(found.right <= width && found.sideways <= 0, at);
      });
});

test("a square answers a finger, a mouse and the keys, and opens its issue", async () => {
  const answer = (page) => page.locator(".unit-answer code");
  await overview({ count: 1400, width: 390 }, async (page) => {
    await page.locator(PLOT).scrollIntoViewIfNeeded();
    await page.locator(PLOT).tap({ position: { x: 120, y: 60 } });
    const key = await answer(page).textContent();
    const link = page.locator(".unit-answer a");
    assert.equal(await link.getAttribute("href"), `/factory/issues/${key}`);
    // The answer stays on the screen of the finger.
    await link.tap();
    await page.waitForURL(`**/factory/issues/${key}`);
    // The page goes away with no error, and it comes back.
    await page.goBack();
    await page.locator(PLOT).waitFor();
  });
  // A mouse that moves waits for the end of the draw.
  const still = { count: 1400, width: 1360, reduced: true };
  await overview(still, async (page) => {
    await page.locator(PLOT).scrollIntoViewIfNeeded();
    await page.locator(PLOT).hover({ position: { x: 300, y: 60 } });
    const under = await answer(page).textContent();
    await page.locator(PLOT).hover({ position: { x: 500, y: 60 } });
    assert.notEqual(await answer(page).textContent(), under);
    await page.mouse.move(0, 0);
    await page.locator(PLOT).focus();
    await page.keyboard.press("Home");
    assert.equal(await answer(page).textContent(), "DEMO-1");
    await page.keyboard.press("ArrowDown");
    assert.equal(await answer(page).textContent(), "DEMO-2");
    await page.keyboard.press("End");
    assert.equal(await answer(page).textContent(), "DEMO-1400");
    // The sheet puts the focus on its back control. The press that opens the
    // sheet does not press that control too.
    await page.evaluate(() =>
      addEventListener(
        "click",
        ({ target }) => {
          if (target.closest(".sheet-back"))
            document.body.setAttribute("data-back", "");
        },
        true,
      ),
    );
    await page.keyboard.press("Enter");
    await page.waitForURL("**/factory/issues/DEMO-1400");
    assert.equal(await page.locator("dialog[open] .sheet-back").count(), 1);
    assert.equal(
      await page.evaluate(() => document.body.hasAttribute("data-back")),
      false,
    );
  });
});

test("each chart of Metrics answers with the texts of its table", async () => {
  for (const width of [390, 1360])
    await metrics("fresh", { width }, async (page) => {
      const plots = page.locator(".metrics figure:has(.dashboard-chart-plot)");
      assert.equal(await plots.count(), 6);
      for (const figure of await plots.all())
        await answers(page, figure, width);
      // Bars in a table are the table, so they have no answer.
      const bars = page.locator("figure:has(.dashboard-chart-rows)");
      const plot = bars.locator(".chart-plot");
      assert.equal(await plot.getAttribute("tabindex"), null);
    });
});

test("a week without a measurement answers with the words of its row", async () => {
  const gaps = variantFiles("fresh", (story) => {
    story.charts.firstPassReviewRate.splice(2, 1);
    return story;
  });
  await visit(
    "/factory/metrics",
    gaps,
    { width: 390 },
    () => document.querySelector('[data-mark="place"]'),
    async (page) => {
      const figure = page.locator('figure:has([data-mark="place"])');
      const rows = await figure.evaluate(rowsOf);
      assert.equal(rows[2][1], "no data");
      await answers(page, figure, 390);
    },
  );
});

test("the pace and the way of the overview answer, one at a time", async () => {
  for (const width of [390, 1360])
    await overview({ variant: "fresh", width }, async (page) => {
      const pace = page.locator("figure:has(.dashboard-chart-plot)");
      await pace.locator("svg").first().waitFor();
      await answers(page, pace, width);
      await answers(page, page.locator("figure:has(.issue-way)"), width);
    });
});

test("a held issue reads its record once, and shows the issues that it names", async () => {
  const names = Array.from({ length: 14 }, (_, i) => `DEMO-${700 + i * 5}`);
  const count = 1400;
  const text = `Follows ${names.join(", ")}. <img src=x onerror=alert(1)> DEMO-9999`;
  const files = overviewFiles("old", { count, names: { "DEMO-600": text } });
  const { issues } = JSON.parse(files.get("/data/factory/manifest.json"));
  const own = `/data/factory/${issues["DEMO-600"]}`;
  for (const width of [390, 1360])
    await visit(
      "/factory",
      files,
      { width },
      () =>
        document.querySelector(".foot") && document.fonts.status === "loaded",
      async (page) => {
        const reads = [];
        page.on("request", (request) => {
          const { pathname } = new URL(request.url());
          if (pathname.startsWith("/data/factory/objects/"))
            reads.push(pathname);
        });
        const plot = page.locator(PLOT);
        await plot.scrollIntoViewIfNeeded();
        await plot.focus();
        // The ring of a held square gives the size of the grid.
        await page.keyboard.press("Home");
        await inWindow(page);
        const { x, y } = await page.evaluate((plot) => {
          const box = document
            .querySelector(`${plot} svg`)
            .getBoundingClientRect();
          const marks = document
            .querySelector(`${plot} .chart-marks`)
            .getBoundingClientRect();
          const ring = document.querySelector(".unit-now");
          // The ring of the first square is the pitch and 7 px.
          const pitch = Number(/h(\d+)/.exec(ring.getAttribute("d"))[1]) - 7;
          const rows = Math.round(marks.height / pitch);
          return {
            x: box.left + (Math.floor(599 / rows) + 0.5) * pitch,
            y: box.top + ((599 % rows) + 0.5) * pitch,
          };
        }, PLOT);
        const high = () =>
          page.evaluate(() => document.documentElement.scrollHeight);
        const before = await high();
        if (width === 390) await page.touchscreen.tap(x, y);
        else await page.mouse.click(x, y);
        const answer = page.locator(".unit-answer");
        assert.match(await answer.innerText(), /DEMO-600/);
        await page.locator(".unit-line").first().waitFor({ state: "attached" });
        assert.equal(await page.locator(".unit-line").count(), 12);
        assert.match(await answer.innerText(), /12 of 14 linked/);
        assert.equal(await high(), before);
        assert.equal(reads.filter((path) => path === own).length, 1);
        assert.doesNotMatch(await page.content(), /onerror|DEMO-9999/);
        const buttons = page.locator(".unit-links button");
        const small = await buttons.evaluateAll(
          (all) =>
            all.filter((button) => {
              const { width, height } = button.getBoundingClientRect();
              return width < 44 || height < 44;
            }).length,
        );
        assert.equal(small, 0);
        const next = await buttons.nth(1).textContent();
        await buttons.nth(1).click();
        assert.equal(await answer.locator("code").textContent(), next);
        await page.keyboard.press("Escape");
        assert.equal(await answer.locator("code").count(), 0);
      },
    );
});

test("a held square and a held column of the overview take turns", async () => {
  const names = { "DEMO-1": "Follows DEMO-4 and DEMO-9." };
  const files = overviewFiles("fresh", { count: 449, names });
  /** What answers: a chart, a square, and the parts that speak. */
  const turns = (page) =>
    page.evaluate(() => {
      const has = (selector) =>
        [...document.querySelectorAll(selector)].some(
          (status) => status.textContent,
        );
      return {
        charts: document.querySelectorAll(".chart[data-scrub]").length,
        square: document.querySelector(".unit-answer code")?.textContent ?? "",
        lines: document.querySelectorAll(
          ".chart-lines:not([data-off]) .unit-line",
        ).length,
        speaks: [
          ...(has("body > .chart-status") ? ["chart"] : []),
          ...(has('.chart[data-type="units"] > .chart-status')
            ? ["square"]
            : []),
        ],
      };
    });
  const column = { charts: 1, square: "", lines: 0, speaks: ["chart"] };
  for (const width of [390, 1360])
    await visit(
      "/factory",
      files,
      { width },
      () =>
        document.querySelector(".foot") && document.fonts.status === "loaded",
      async (page) => {
        const press = (x, y) =>
          width === 390 ? page.touchscreen.tap(x, y) : page.mouse.click(x, y);
        const plot = page.locator(PLOT);
        const pressSquare = async () => {
          await plot.scrollIntoViewIfNeeded();
          const { x, y } = await plot.locator("svg").boundingBox();
          await press(x + 60, y + 20);
        };
        const pressColumn = async (selector) => {
          const figure = page.locator(selector);
          await figure.locator("svg").first().waitFor();
          await figure.scrollIntoViewIfNeeded();
          const mark = figure.locator("svg [data-mark][data-index='1']");
          const at = await mark.first().boundingBox();
          await press(at.x + at.width / 2, at.y + at.height / 2);
        };
        for (const chart of [
          "figure:has(.dashboard-chart-plot)",
          "figure:has(.issue-way)",
        ]) {
          await plot.scrollIntoViewIfNeeded();
          await plot.focus();
          await page.keyboard.press("Home");
          await inWindow(page);
          await page
            .locator(".chart-lines:not([data-off]) .unit-line")
            .first()
            .waitFor({ state: "attached" });
          assert.deepEqual(await turns(page), {
            ...{ charts: 0, square: "DEMO-1", lines: 2 },
            speaks: ["square"],
          });
          await pressColumn(chart);
          assert.deepEqual(await turns(page), column, chart);
          if (width !== 390) {
            await plot.hover({ position: { x: 300, y: 40 } });
            assert.deepEqual(await turns(page), column, `no peek: ${chart}`);
          }
          await pressSquare();
          const last = await turns(page);
          assert.match(last.square, /^DEMO-\d+$/);
          assert.deepEqual([last.charts, last.speaks], [0, ["square"]]);
          await page.keyboard.press("Escape");
        }
      },
    );
});

test("each figure of the overview draws once, and not with less motion", async () => {
  const through = async (page) => {
    for (const figure of await page.locator(".overview figure").all()) {
      await figure.scrollIntoViewIfNeeded();
      await page.waitForTimeout(1_500);
    }
    return page.evaluate(() => ({ ...window.strokes }));
  };
  await overview({ variant: "fresh", width: 1360 }, async (page) => {
    const first = await through(page);
    assert.deepEqual(Object.keys(first), ["0", "1", "2"]);
    await page.evaluate(() => scrollTo(0, 0));
    assert.deepEqual(await through(page), first);
  });
  const still = { variant: "fresh", width: 1360, reduced: true };
  await overview(still, async (page) => {
    assert.deepEqual(await through(page), {});
  });
});

test("the text of the overview and of a project is 14 px or more, in each age", async () => {
  for (const variant of VARIANTS)
    for (const path of ["/factory", "/factory/goals/reading-list"])
      for (const width of [390, 1360])
        await overview({ variant, path, width }, async (page) => {
          const chart =
            path === "/factory" ? ".dashboard-chart-plot" : ".burn-up-plot";
          await page.locator(`${chart} svg text`).first().waitFor();
          const small = await page.evaluate(() =>
            [...document.querySelectorAll("#factory-content *")]
              .filter((each) =>
                [...each.childNodes].some(
                  (node) => node.nodeType === 3 && node.data.trim(),
                ),
              )
              .filter(
                (each) => parseFloat(getComputedStyle(each).fontSize) < 14,
              )
              .map((each) => `${each.localName}: ${each.textContent}`),
          );
          assert.deepEqual(small, [], `${variant} ${path} ${width}`);
        });
});

/** An address of each kind, and the title of the waiting form before and after
 * the script reads the address. The fourth part is the title with the data,
 * for a page whose title does not change. */
const KINDS = [
  ["/factory", "Factory", "Factory"],
  ["/factory/work", "Work in progress", "Work in progress"],
  ["/factory/metrics", "Metrics", "Metrics"],
  // A long name of a project that the page does not know adds a line on a phone.
  ["/factory/goals/quiet-shelf", "Project", "Project"],
  ["/factory/issues/DEMO-104", "Issue", "DEMO-104"],
  ["/factory/sessions/demo-build", "Session", "Session"],
  ["/factory/experiments", "Experiments", "Experiments", "Experiments"],
  [
    "/factory/experiments/HOME-900001-abc1",
    "Experiment run",
    "HOME-900001-abc1",
  ],
];
/** The words and the top of the first heading, when the fonts are there. */
const headOf = (page) =>
  page.evaluate(async () => {
    await document.fonts.ready;
    const heading = document.querySelector("#factory-content h1");
    return {
      title: heading.textContent,
      top: heading.getBoundingClientRect().top,
    };
  });

test("each address has the first HTML of its own page, and its head stands still", async () => {
  const { port } = server.address();
  for (const width of [390, 1360])
    for (const [path, first, waiting, same] of KINDS) {
      const at = `${path} at ${width}`;
      const url = `http://127.0.0.1:${port}${path}`;
      const look = async (javaScriptEnabled, run) => {
        const context = await browser.newContext({
          viewport: { width, height: 900 },
          reducedMotion: "reduce",
          javaScriptEnabled,
        });
        try {
          const page = await context.newPage();
          await page.route(BEACON, (route) =>
            route.fulfill({ contentType: "text/javascript", body: "" }),
          );
          return await run(page);
        } finally {
          await context.close();
        }
      };
      const html = await look(false, async (page) => {
        await page.goto(url);
        return headOf(page);
      });
      assert.equal(html.title, first, at);

      await look(true, async (page) => {
        // React reports HTML that is not the first render as an error.
        const faults = [];
        page.on("pageerror", (error) => faults.push(String(error)));
        page.on("console", (message) => {
          if (message.type() === "error") faults.push(message.text());
        });
        const { promise: held, resolve: release } = Promise.withResolvers();
        await page.route("**/data/factory/**", async (route) => {
          await held;
          await route.continue();
        });
        const asked = page.waitForRequest("**/data/factory/manifest.json");
        await page.goto(url);
        await asked;
        const form = page.locator("#factory-content h1");
        await form.getByText(waiting, { exact: true }).waitFor();
        const started = await headOf(page);
        assert.equal(await page.locator(".pending").count(), 1, at);
        release();
        await page.locator(".pending").waitFor({ state: "detached" });
        const loaded = await headOf(page);
        if (same) assert.equal(loaded.title, same, at);
        else assert.notEqual(loaded.title, waiting, at);
        for (const { title, top } of [started, loaded])
          assert.ok(
            Math.abs(top - html.top) <= 1,
            `${at}: "${title}" is at ${top}, and the first HTML at ${html.top}`,
          );
        assert.equal(page.url(), url);
        assert.deepEqual(faults, [], at);
      });
    }
});

test("a session has its head first, and its panel below on a phone or beside", async () => {
  /** The edges of each part of the page, before and after a long way down. */
  const placesOf = async () => {
    await document.fonts.ready;
    const edges = (selector) => {
      const { top, right, bottom, left } = document
        .querySelector(`.record-page > ${selector}`)
        .getBoundingClientRect();
      return { top, right, bottom, left };
    };
    const [trail, head, panel, transcript] = [
      ".trail",
      ".record-lead",
      "nav.context",
      "#transcript",
    ].map(edges);
    window.scrollTo({ top: 1500, behavior: "instant" });
    await new Promise((done) => requestAnimationFrame(done));
    return { trail, head, panel, transcript, later: edges("nav.context") };
  };
  const near = (found, wanted, what) =>
    assert.ok(
      Math.abs(found - wanted) <= 1,
      `${what} is at ${found}, not at ${wanted}`,
    );
  for (const width of [390, 1000, 1024, 1360]) {
    const { trail, head, panel, transcript, later } = await look(
      "/factory/sessions/demo-build",
      { width, shows: "#transcript" },
      placesOf,
    );
    const at = `at ${width} px the panel`;
    assert.ok(trail.bottom <= head.top, at);
    if (width < 1024) {
      assert.ok(head.bottom <= panel.top, at);
      assert.ok(panel.bottom <= transcript.top, at);
      near(panel.left, head.left, at);
      near(later.top, panel.top - 1500, `${at} after a scroll`);
    } else {
      // The panel has 5 px on each side for a focus ring. It starts with the
      // trail, 3.5rem beside the transcript, and stays below the bar.
      near(panel.top, trail.top - 5, at);
      near(panel.left, transcript.right + 56 - 5, at);
      assert.ok(head.bottom <= transcript.top, at);
      near(later.top, 4.5 * 16 - 5, `${at} after a scroll`);
    }
  }
});

/** The files of the fixture, with `count` turns in the session `demo-build`. */
function filesWithTurns(count) {
  const read = (name) => JSON.parse(readFileSync(join(fixtures, name), "utf8"));
  const files = new Map();
  const write = (value) => {
    const text = JSON.stringify(value);
    const path = `objects/${createHash("sha256").update(text).digest("hex")}.json`;
    files.set(`/data/factory/${path}`, text);
    return path;
  };
  const manifest = read("manifest.json");
  manifest.story = write(read(manifest.story));
  for (const kind of ["goals", "issues", "sessions"])
    for (const [id, path] of Object.entries(manifest[kind])) {
      const record = read(path);
      if (id === "demo-build")
        record.turns = Array.from({ length: count }, (_, i) => ({
          ...record.turns[i % record.turns.length],
          number: i + 1,
        }));
      manifest[kind][id] = write(record);
    }
  files.set("/data/factory/manifest.json", JSON.stringify(manifest));
  return files;
}
/** Opens the session of 100 turns, and gives the page to `run`. */
const visitTurns = (options, run, part = "") =>
  visit(
    `/factory/sessions/demo-build${part}`,
    filesWithTurns(100),
    options,
    () => document.querySelectorAll("#transcript .turn").length === 100,
    run,
  );
/** The row of the turns and its numbers, as the reader sees them. */
const rowOf = (page) =>
  page.evaluate(async () => {
    await document.fonts.ready;
    const row = document.querySelector("ol.turns");
    const box = (element) => {
      const { left, right, top, width, height } =
        element.getBoundingClientRect();
      return { left, right, top, width, height };
    };
    return {
      ...box(row),
      numbers: [...row.querySelectorAll("a")].map(box),
      moved: row.scrollLeft,
      over: row.scrollWidth - row.clientWidth,
      bar: getComputedStyle(row).scrollbarWidth,
      column: box(document.querySelector("#transcript")).left,
      turn: box(document.querySelector("#transcript .turn")).top,
      down: scrollY,
      pageOver: document.documentElement.scrollWidth - innerWidth,
    };
  });
const isInView = (row, number, at) => {
  const { left, right } = row.numbers[number - 1];
  assert.ok(
    left >= row.left && right <= row.right,
    `${at}: ${number} is from ${left} to ${right}, the row from ${row.left} to ${row.right}`,
  );
};

test("on a narrow page the turns are one row, and the edge of the screen cuts a number", async () => {
  for (const colorScheme of ["light", "dark"])
    await visitTurns({ width: 390, colorScheme }, async (page) => {
      const row = await rowOf(page);
      assert.ok(row.turn < 844, `the first turn is at ${row.turn}`);
      assert.equal(new Set(row.numbers.map(({ top }) => top)).size, 1);
      // The room of a focus ring is 5 px on each side.
      assert.ok(row.height <= row.numbers[0].height + 10, `${row.height} px`);
      assert.ok(Math.abs(row.numbers[0].left - row.column) <= 1);
      assert.equal(row.pageOver, 0);
      assert.equal(row.bar, "none");
      await page.evaluate(axe.source);
      const faults = await page.evaluate(async () =>
        (await window.axe.run()).violations.map(({ id, nodes }) => [
          id,
          ...nodes.map(({ target }) => target.join(" ")),
        ]),
      );
      assert.deepEqual(faults, []);
    });
  // The two ends of each range of page.css.
  const ends = [320, 327, 328, 375, 376, 423, 424, 640, 641, 799, 800, 1023];
  for (const width of ends)
    await visitTurns({ width }, async (page) => {
      const row = await rowOf(page);
      assert.equal(row.right, width);
      for (const number of row.numbers)
        assert.ok(number.width >= 44 && number.height >= 44, `${width} px`);
      const cut = row.numbers.find(({ right }) => right > width);
      const seen = (width - cut.left) / cut.width;
      assert.ok(seen > 0.4 && seen < 0.7, `${width} px: ${seen} of a number`);
      assert.equal(row.pageOver, 0, `${width} px`);
    });
});

test("the number of the current turn is in view in the row, and the page stands at the turn", async () => {
  const topOf = (page, number) =>
    page
      .locator(`#turn-${number}`)
      .evaluate((turn) => turn.getBoundingClientRect().top);
  await visitTurns(
    { width: 390 },
    async (page) => {
      isInView(await rowOf(page), 90, "at the address of turn 90");
      // A jump lands 4.5rem below the top of the screen, under the bar.
      const top = await topOf(page, 90);
      assert.ok(Math.abs(top - 72) <= 1, `turn 90 is at ${top}`);

      await page.evaluate(() => (location.hash = "turn-3"));
      await page.locator('.turns a[aria-current][href="#turn-3"]').waitFor();
      isInView(await rowOf(page), 3, "after a move to turn 3");
      assert.ok(Math.abs((await topOf(page, 3)) - 72) <= 1);
    },
    "#turn-90",
  );
});

test("a key, a finger and a wheel move the row, and none changes the page", async () => {
  await visitTurns({ width: 390 }, async (page) => {
    const address = page.url();
    await page.locator(".turns a").first().focus();
    for (let i = 0; i < 40; i += 1) await page.keyboard.press("Tab");
    assert.equal(
      await page.evaluate(() => document.activeElement.getAttribute("href")),
      "#turn-41",
    );
    const focused = await rowOf(page);
    isInView(focused, 41, "after 40 presses of Tab");

    const session = await page.context().newCDPSession(page);
    /** A quick stroke of 200 px to the left. */
    const stroke = async (y) => {
      const touch = (type, touchPoints) =>
        session.send("Input.dispatchTouchEvent", { type, touchPoints });
      await touch("touchStart", [{ x: 300, y }]);
      for (let x = 280; x >= 100; x -= 20) await touch("touchMove", [{ x, y }]);
      await touch("touchEnd", []);
    };
    await stroke(focused.top + 20);
    await page.waitForFunction(
      (from) => document.querySelector(".turns").scrollLeft > from,
      focused.moved + 100,
    );
    assert.equal((await rowOf(page)).down, focused.down);
    assert.equal(page.url(), address);
    // On the transcript the same stroke goes to the next session.
    await stroke(focused.turn + 20);
    await page.waitForURL("**/factory/sessions/demo-correction");
  });
  await visitTurns({ width: 768 }, async (page) => {
    const row = await rowOf(page);
    assert.equal(row.bar, "thin");
    await page.mouse.move(400, row.top + 20);
    await page.mouse.wheel(300, 0);
    await page.waitForFunction(
      () => document.querySelector(".turns").scrollLeft > 100,
    );
    assert.equal((await rowOf(page)).down, row.down);
  });
});

test("on a wide page the numbers of the turns wrap beside the transcript", async () => {
  for (const width of [1024, 1360])
    await visitTurns({ width }, async (page) => {
      const row = await rowOf(page);
      assert.ok(new Set(row.numbers.map(({ top }) => top)).size > 5);
      assert.equal(row.over, 0);
      assert.equal(row.numbers[0].height, 32);
      assert.equal(row.pageOver, 0);
    });
});

test("on a narrow page the last turn and a tool call have the height of a finger", async () => {
  for (const colorScheme of ["light", "dark"])
    await visitTurns({ width: 390, colorScheme }, async (page) => {
      const [row, last, transcript, ...calls] = await page.evaluate(
        async () => {
          await document.fonts.ready;
          return [
            ...document.querySelectorAll(
              "ol.turns, a.turn-latest, #transcript, #transcript summary",
            ),
          ].map((element) => {
            const { top, bottom, height } = element.getBoundingClientRect();
            return { top, bottom, height };
          });
        },
      );
      assert.ok(last.height >= 44, `the last turn: ${last.height} px`);
      // Its box takes no press from the row or from the transcript.
      assert.ok(last.top >= row.bottom - 0.5, `${last.top}, ${row.bottom}`);
      assert.ok(last.bottom <= transcript.top);
      assert.ok(calls.length > 1);
      for (const { height } of calls)
        assert.ok(height >= 44, `a tool call: ${height} px`);
    });
});
