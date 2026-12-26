// The marks of the states and the ring of the search field on the built Factory
// pages, in Chromium (HOME-2680). The size, the colour and the draw of the
// charts of Metrics (HOME-2710), and of the overview and a project page
// (HOME-2712), with three invented snapshots.
// CI target :factory_browser_test.
// Usage: node factory-browser.mjs <dist> <folder of the factory fixtures>
import assert from "node:assert/strict";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { after, before, test } from "node:test";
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
async function visit(path, files, { width, reduced = false }, ready, run) {
  const phone = width === 390;
  const context = await browser.newContext({
    viewport: { width, height: phone ? 844 : 900 },
    ...{ isMobile: phone, hasTouch: phone },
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
              for (const mark of figure.querySelectorAll("[data-mark]")) {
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
        // The card of the pointer has the same numbers.
        const svg = await plot.locator("svg").boundingBox();
        await page.mouse.move(svg.x + svg.width / 2, svg.y + svg.height / 2);
        await page
          .getByText(/^\d,\d{3}$/)
          .locator("visible=true")
          .nth(1)
          .waitFor();
      },
    );
});

const PLOT = ".unit-key + .chart-plot";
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
    await page.keyboard.press("Enter");
    await page.waitForURL("**/factory/issues/DEMO-1400");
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
