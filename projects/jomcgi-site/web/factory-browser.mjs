// The marks of the states and the ring of the search field on the built Factory
// pages, in Chromium (HOME-2680). The size, the colour and the draw of the
// charts of Metrics, with three invented snapshots (HOME-2710).
// CI target :factory_browser_test.
// Usage: node factory-browser.mjs <dist> <folder of the factory fixtures>
import assert from "node:assert/strict";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { after, before, test } from "node:test";
import { launchBrowser } from "../../shared/design-system/check/browser.mjs";
import { VARIANTS, variantFiles } from "./factory-variants.mjs";
import { BEACON, siteServer } from "./preview-shots.mjs";

const [dist, fixtures] = process.argv.slice(2).map((path) => resolve(path));
const { issues } = JSON.parse(
  readFileSync(join(fixtures, "manifest.json"), "utf8"),
);
const STATES = ["Working", "In review", "In merge queue", "Shipped", "Stopped"];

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

/** Opens a page of the site and gives what `read` returns there. `missing` is
 * an issue whose record does not load. */
async function look(path, { width, shows, missing }, read) {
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
    if (missing)
      await page.route(`**/${issues[missing]}`, (route) =>
        route.fulfill({ status: 404, body: "" }),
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

/** The look of each square of the floor and of its key. It runs in the page. */
function squares() {
  const look = (element, pseudo) => {
    const { backgroundColor, boxShadow, opacity, width } = getComputedStyle(
      element,
      pseudo,
    );
    return { look: [backgroundColor, boxShadow, opacity].join(" "), width };
  };
  const all = (selector, pseudo) =>
    Object.fromEntries(
      [...document.querySelectorAll(selector)].map((element) => [
        element.dataset.state ?? "unread",
        look(element, pseudo),
      ]),
    );
  return {
    floor: all(".floor-grid a[data-key]"),
    key: all(".floor-key li", "::before"),
  };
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

test("the key has the square of each state in the floor", async () => {
  const { floor, key } = await look(
    "/factory",
    { width: 1360, shows: ".floor-key a" },
    squares,
  );
  assert.deepEqual(Object.keys(key), STATES);
  assert.equal(new Set(STATES.map((state) => key[state].look)).size, 5);
  for (const state of STATES) {
    assert.equal(key[state].look, floor[state].look, state);
    assert.equal(key[state].width, "10px", state);
  }
});

test("an issue that did not load is not a stopped one", async () => {
  for (const width of [390, 1360]) {
    const { floor, key } = await look(
      "/factory",
      {
        width,
        shows: ".floor-key [data-state='unread']",
        missing: "DEMO-104",
      },
      squares,
    );
    assert.equal(floor.unread.look, key.unread.look);
    assert.match(floor.unread.look, /^rgba\(0, 0, 0, 0\) .* 1px inset 1$/);
    assert.notEqual(floor.unread.look, floor.Stopped.look);
    assert.notEqual(key.unread.look, key.Stopped.look);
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
  const context = await browser.newContext({
    viewport: { width, height: width === 390 ? 844 : 900 },
    reducedMotion: reduced ? "reduce" : "no-preference",
  });
  try {
    const page = await context.newPage();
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
    return await run(page);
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
