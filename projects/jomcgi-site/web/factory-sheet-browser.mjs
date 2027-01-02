// The console of the built Factory pages in Chromium: an issue opens in a
// sheet over the page of the reader, and each way back gives the page as it
// was (HOME-2711). factory-ages.mjs has the invented data.
// CI target :factory_sheet_browser_test.
// Usage: node factory-sheet-browser.mjs <dist> <folder of the factory fixtures>
import assert from "node:assert/strict";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { after, before, test } from "node:test";
import { launchBrowser } from "../../shared/design-system/check/browser.mjs";
import { NOW, snapshotOf } from "./factory-ages.mjs";
import { BEACON, siteServer } from "./preview-shots.mjs";

const [dist, fixtures] = process.argv.slice(2).map((path) => resolve(path));
// Chromium treats an existing output as unpacked, so this process gets a
// folder of its own.
const root = mkdtempSync(join(process.env.TEST_TMPDIR ?? tmpdir(), "sheet-"));
process.env.TMPDIR = root;
const server = siteServer(dist, fixtures);
const ages = Object.fromEntries(
  ["old", "mixed", "fresh"].map((age) => [age, snapshotOf(age)]),
);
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

/** Opens a page on the data of an age, and gives it to `run`. With `waits` the
 * data comes when `run` calls the function that it gets. */
async function visit(
  path,
  { width = 1360, age = "old", still = true, waits = false },
  run,
) {
  const phone = width < 760;
  const context = await browser.newContext({
    viewport: { width, height: phone ? 844 : 900 },
    hasTouch: phone,
    isMobile: phone,
    reducedMotion: still ? "reduce" : "no-preference",
  });
  try {
    const page = await context.newPage();
    const data = Promise.withResolvers();
    if (!waits) data.resolve();
    const refused = [];
    page.on("console", (message) => {
      if (/Content Security Policy/.test(message.text()))
        refused.push(message.text());
    });
    page.on("pageerror", (error) => refused.push(error.message));
    await page.clock.setFixedTime(new Date(NOW));
    await page.route(BEACON, (route) =>
      route.fulfill({ contentType: "text/javascript", body: "" }),
    );
    await page.route("**/data/factory/**", async (route) => {
      await data.promise;
      const name = new URL(route.request().url()).pathname.slice(14);
      const body = ages[age].files.get(name);
      return route.fulfill(
        body
          ? { contentType: "application/json", body }
          : { status: 404, body: "" },
      );
    });
    await page.goto(`http://127.0.0.1:${server.address().port}${path}`);
    const loaded = () =>
      page.locator(".factory-bar time").first().waitFor({ state: "attached" });
    if (!waits) await loaded();
    await run(page, () => {
      data.resolve();
      return loaded();
    });
    assert.deepEqual(refused, []);
  } finally {
    await context.close();
  }
}

/** What the reader has in front of them. */
const read = (page) =>
  page.evaluate(() => ({
    address: location.pathname + location.search,
    y: Math.round(scrollY),
    open: document.querySelector("dialog")?.open ?? false,
    title: document.querySelector("dialog[open] h2")?.textContent,
    focus: document.activeElement?.getAttribute("href"),
  }));
/** Waits until the window scrolls no more. A key that the page leaves to the
 * browser scrolls a line, and the browser does that with an animation. */
const rest = (page) =>
  page.evaluate(
    () =>
      new Promise((done) => {
        let timer;
        const wait = () => {
          clearTimeout(timer);
          timer = setTimeout(() => {
            removeEventListener("scroll", wait);
            done();
          }, 400);
        };
        addEventListener("scroll", wait);
        wait();
      }),
  );
const opened = (page) =>
  page.locator("dialog[open] ol.issue-timeline").waitFor();
const closed = (page) =>
  page.waitForFunction(() => !document.querySelector("dialog[open]"));
const ROWS = '#work-results a[href^="/factory/issues/"]';
const hrefs = (page) =>
  page.$$eval(ROWS, (links) => links.map((link) => link.getAttribute("href")));

test("Back gives the same list: its filter, its scroll place and its row", async () => {
  for (const width of [390, 1360])
    await visit("/factory/work?sort=oldest", { width }, async (page) => {
      // A list that the reader made longer stays so.
      await page.getByRole("button", { name: "Show 50 more" }).click();
      const list = await hrefs(page);
      assert.equal(list.length, 100);
      const row = page.locator(ROWS).nth(70);
      await row.evaluate((link) => link.scrollIntoView({ block: "center" }));
      const before = await read(page);
      await row.click();
      await opened(page);
      const open = await read(page);
      assert.deepEqual([open.address, open.y], [list[70], before.y]);
      await page.goBack();
      await closed(page);
      assert.deepEqual(await read(page), { ...before, focus: list[70] });
      assert.equal((await hrefs(page)).length, 100);

      // The keys go through the list. Escape goes back to the last issue.
      await page.keyboard.press("Enter");
      await opened(page);
      await page.keyboard.press("ArrowRight");
      await page.waitForURL(`**${list[71]}`);
      await page.keyboard.press("Escape");
      await closed(page);
      const after = await read(page);
      assert.deepEqual([after.address, after.y], [before.address, before.y]);
      assert.equal(after.focus, list[71]);
    });
});

test("the tools of Work stay in view, and a row is one box for a finger", async () => {
  const box = (page, selector) =>
    page.$$eval(selector, (found) =>
      found
        .filter((element) => element.checkVisibility())
        .map((element) => {
          const { x, y, width, height } = element.getBoundingClientRect();
          return { x, y, width, height, words: element.textContent };
        }),
    );
  for (const age of Object.keys(ages))
    for (const width of [390, 1360])
      await visit("/factory/work", { width, age }, async (page) => {
        const [day] = await box(page, ".factory-bar-time");
        assert.equal(day.words, `Data to ${age === "old" ? 6 : 20} Jun`);
        // Three lines on a phone and one on a wide window, one under the other.
        const lines = await page
          .locator(ROWS)
          .first()
          .evaluate((row) =>
            [".state", "[class$=id]", "[class$=title]", "[class$=facts]"].map(
              (part) => row.querySelector(part).getBoundingClientRect().y,
            ),
          );
        const apart = lines.map((y, index) => y - (lines[index - 1] ?? y) > 12);
        assert.deepEqual(
          apart,
          width === 390
            ? [false, false, true, true]
            : [false, false, false, false],
          `${lines}`,
        );
        if (width === 390)
          for (const { height, words } of [
            ...(await box(page, ROWS)),
            ...(await box(page, ".factory-bar a, .work-tools a")),
            ...(await box(
              page,
              ".work-tools :is(.astryx-text-input, .astryx-selector)",
            )),
          ])
            assert.ok(height >= 44, `${words}: ${height}`);
        await page.evaluate(() => scrollTo(0, 1500));
        const [tools] = await box(page, ".work-tools");
        assert.ok(tools.y >= 0 && tools.y < 60, `${tools.y}`);
        assert.ok(tools.height < 200, `${tools.height}`);
        const parts = await box(
          page,
          ".work-tools nav, .work-fields, .work-count",
        );
        assert.equal(parts.length, 3);
        // Another list starts under the tools, and the tools do not move.
        await page.locator(".work-tools [data-tab-value=Stopped]").click();
        await page.waitForFunction(() =>
          document.querySelector(".work-count").textContent.startsWith("6 "),
        );
        const [still] = await box(page, ".work-tools");
        assert.ok(Math.abs(still.y - tools.y) < 1, `${still.y} ${tools.y}`);
        const [first] = await box(page, ROWS);
        assert.ok(
          Math.abs(first.y - still.y - still.height) <= 2,
          `${first.y}`,
        );
        assert.equal(
          await page.evaluate(() => document.documentElement.scrollWidth),
          width,
        );
      });
});

test("the arrows never put a row under the tools", async () => {
  for (const width of [390, 1360])
    await visit("/factory/work", { width }, async (page) => {
      const clear = async () => {
        const [row, tools] = await page.evaluate(() =>
          [document.activeElement, document.querySelector(".work-tools")].map(
            (element) => {
              const { top, bottom } = element.getBoundingClientRect();
              return { top, bottom };
            },
          ),
        );
        assert.ok(row.top >= tools.bottom - 1, `${row.top} ${tools.bottom}`);
        assert.ok(row.bottom <= page.viewportSize().height);
      };
      for (const key of ["ArrowDown", "ArrowUp"])
        for (let step = 0; step < 20; step++) {
          await page.keyboard.press(key);
          await clear();
        }
      // The first row has no row over it, and the page still does not scroll.
      await rest(page);
      const { y, focus } = await read(page);
      assert.ok(y > 0, `${y}`);
      await page.keyboard.press("ArrowUp");
      await rest(page);
      const after = await read(page);
      assert.deepEqual([after.y, after.focus], [y, focus]);
      await page.keyboard.press("/");
      assert.equal(
        await page.evaluate(() => document.activeElement.type),
        "search",
      );
      await rest(page);
      assert.equal((await read(page)).y, y);
    });
});

test("the head of a page stands still when its data comes", async () => {
  // The title and the first line of the page, with the box of each.
  const head = (page) =>
    page.evaluate(() => {
      const title = document.querySelector("#factory-content h1");
      const { left, top } = title.getBoundingClientRect();
      const { fontSize, fontFamily } = getComputedStyle(title);
      const { className, tagName } = title.parentElement;
      return {
        words: title.textContent,
        left,
        top,
        look: [tagName, className, fontSize, fontFamily].join(" "),
      };
    });
  for (const [path, before, after] of [
    ["/factory/work", /^Work in progress$/, /^Work in progress 41$/],
    ["/factory/issues/DEMO-90", /^DEMO-90$/, /^Move a book/],
    // The first issue of its project has one neighbour.
    ["/factory/issues/DEMO-1", /^DEMO-1$/, /^Show the date/],
    ["/factory/metrics", /^Metrics$/, /^26 issues merged/],
    ["/factory/goals/quiet-shelf", /^Project$/, /^8 of 14 issues/],
  ])
    for (const width of [390, 800, 1360])
      await visit(path, { width, waits: true }, async (page, load) => {
        await page.locator("h1", { hasText: before }).waitFor();
        await page.evaluate(() => document.fonts.ready);
        const waiting = await head(page);
        await load();
        await page.locator("h1", { hasText: after }).waitFor();
        await page.evaluate(() => document.fonts.ready);
        const loaded = await head(page);
        assert.equal(loaded.look, waiting.look, `${path} ${width}`);
        for (const side of ["left", "top"])
          assert.ok(
            Math.abs(loaded[side] - waiting[side]) <= 1,
            `${path} ${width}: ${side} ${waiting[side]} ${loaded[side]}`,
          );
      });
});

test("a list that ends before the next issue gets longer under the sheet", async () => {
  await visit("/factory/work?sort=oldest", {}, async (page) => {
    const row = page.locator(ROWS).nth(49);
    await row.click();
    await opened(page);
    await page.keyboard.press("ArrowRight");
    await page.waitForURL("**/factory/issues/DEMO-51");
    await page.goBack();
    await closed(page);
    assert.equal((await read(page)).focus, "/factory/issues/DEMO-51");
    assert.ok(await page.locator(ROWS).nth(50).isVisible());
  });
});

test("a run in the list of a phone opens its issue, and each link has its room", async () => {
  // The runs of the fixtures, with an issue that has a page. The ledger takes
  // only keys of HOME.
  const { files } = snapshotOf("old", "HOME");
  const ledger = JSON.parse(
    readFileSync(join(fixtures, "experiments.json"), "utf8"),
  );
  const issueKey = "HOME-51";
  for (const run of ledger.runs) run.issueKey = issueKey;
  files.set("experiments.json", JSON.stringify(ledger));
  ages.runs = { files };
  const issue = `.experiments-runs a[href="/factory/issues/${issueKey}"]`;
  for (const width of [320, 390])
    await visit(
      "/factory/experiments",
      { width, age: "runs" },
      async (page) => {
        const links = page.locator(issue);
        await links.first().waitFor();
        assert.equal(await links.count(), ledger.runs.length);
        const faults = await page
          .locator(".experiments-runs tbody tr")
          .evaluateAll((rows, issue) => {
            const found = [];
            const all = rows.flatMap((row) => [...row.querySelectorAll("a")]);
            for (const link of all.filter((link) => link.matches(issue))) {
              const a = link.getBoundingClientRect();
              if (a.width < 44 || a.height < 44)
                found.push(`${a.width} x ${a.height}`);
              for (const other of all) {
                const b = other.getBoundingClientRect();
                if (
                  other !== link &&
                  a.left < b.right - 1 &&
                  b.left < a.right - 1 &&
                  a.top < b.bottom - 1 &&
                  b.top < a.bottom - 1
                )
                  found.push(`on ${other.textContent}`);
              }
            }
            return found;
          }, issue);
        assert.deepEqual(faults, [], `${width}`);
        // The name of a run starts with the words that the page shows.
        for (const link of await page.locator(".run-link").all()) {
          const [seen, name] = await link.evaluate((link) => [
            [...link.children]
              .filter((part) => part.getBoundingClientRect().width > 2)
              .map((part) => part.textContent)
              .join(" "),
            link.textContent,
          ]);
          assert.equal(await link.getAttribute("aria-label"), null);
          assert.ok(name.startsWith(`${seen} · `), `${seen} / ${name}`);
        }
        assert.ok(
          await page.evaluate(
            () => document.documentElement.scrollWidth <= innerWidth,
          ),
        );
        await links.first().tap();
        await opened(page);
        assert.equal((await read(page)).address, `/factory/issues/${issueKey}`);
        await page.goBack();
        await closed(page);
        assert.equal((await read(page)).address, "/factory/experiments");
      },
    );
});

test("a reload of the address gives the page of the issue", async () => {
  await visit("/factory/work", {}, async (page) => {
    await page.locator(ROWS).nth(3).click();
    await opened(page);
    const { address, title } = await read(page);
    await page.reload();
    await page.locator("h1", { hasText: title }).waitFor();
    assert.deepEqual(
      [(await read(page)).address, (await read(page)).open],
      [address, false],
    );
  });
});

test("a link of the Overview opens over the Overview", async () => {
  for (const age of ["old", "mixed", "fresh"])
    await visit("/factory", { age }, async (page) => {
      const link = page.locator('#factory-content a[href^="/factory/issues/"]');
      const row = link.locator("visible=true").last();
      await row.scrollIntoViewIfNeeded();
      const before = await read(page);
      const href = await row.getAttribute("href");
      await row.click();
      await opened(page);
      assert.equal((await read(page)).address, href);
      await page.keyboard.press("Escape");
      await closed(page);
      assert.deepEqual(await read(page), { ...before, focus: href });
    });
});

test("Back from a session gives the sheet at the same place", async () => {
  for (const width of [390, 1360])
    await visit("/factory/work?state=shipped", { width }, async (page) => {
      await page.locator(ROWS).nth(2).click();
      await opened(page);
      const link = page.locator('dialog a[href^="/factory/sessions/"]').first();
      await link.scrollIntoViewIfNeeded();
      const place = () =>
        page.evaluate(() => document.querySelector(".sheet-view").scrollTop);
      const [top, before] = [await place(), await read(page)];
      const href = await link.getAttribute("href");
      await link.click();
      await page.locator("#transcript").waitFor();
      assert.equal((await read(page)).address, href);
      await page.goBack();
      await opened(page);
      assert.deepEqual(await read(page), { ...before, focus: href });
      assert.ok(Math.abs((await place()) - top) <= 1);
      await page.goBack();
      await closed(page);
      assert.equal((await read(page)).address, "/factory/work?state=shipped");
    });
});

test("a press beside the sheet and a drag close it, and a swipe turns it", async () => {
  await visit("/factory/work", {}, async (page) => {
    await page.locator(ROWS).nth(1).click();
    await opened(page);
    await page.mouse.click(40, 400);
    await closed(page);
  });
  await visit("/factory/work", { width: 390 }, async (page) => {
    const list = await hrefs(page);
    await page.locator(ROWS).nth(1).click();
    await opened(page);
    const stroke = async (from, to) => {
      const touch = await page.context().newCDPSession(page);
      const send = (type, x, y) =>
        touch.send("Input.dispatchTouchEvent", {
          type,
          touchPoints: type === "touchEnd" ? [] : [{ x, y }],
        });
      await send("touchStart", ...from);
      for (let step = 1; step <= 6; step++)
        await send(
          "touchMove",
          from[0] + ((to[0] - from[0]) * step) / 6,
          from[1] + ((to[1] - from[1]) * step) / 6,
        );
      await send("touchEnd");
    };
    await stroke([320, 300], [120, 305]);
    await page.waitForURL(`**${list[2]}`);
    await stroke([120, 300], [320, 305]);
    await page.waitForURL(`**${list[1]}`);
    await stroke([190, 20], [190, 420]);
    await closed(page);
    assert.equal((await read(page)).focus, list[1]);
  });
});

test("the copy of a row in a move has each part where the row has it", async () => {
  for (const width of [390, 1360])
    // A title of two lines, and one of one line.
    for (const nth of [0, 3])
      await visit("/factory/work", { width, still: false }, async (page) => {
        const row = page.locator(ROWS).nth(nth);
        await row.click();
        await opened(page);
        await page.waitForFunction(
          () => !document.querySelector("dialog").getAnimations().length,
        );
        const [there, copy] = await page.evaluate(
          ([rows, nth]) => {
            // The move stops at its last frame, where the copy is on its row.
            const { animate } = Element.prototype;
            Element.prototype.animate = function (...given) {
              const move = animate.apply(this, given);
              move.pause();
              move.currentTime = move.effect.getComputedTiming().endTime - 0.01;
              return move;
            };
            document.querySelector(".sheet-back").click();
            return new Promise((done) => {
              const find = () => {
                const copy = document.querySelector(".sheet-ghost .work-row a");
                if (!copy) return requestAnimationFrame(find);
                done(
                  [document.querySelectorAll(rows)[nth], copy].map((link) =>
                    [link, ...link.children].map((part) => {
                      const { x, y, width, height } =
                        part.getBoundingClientRect();
                      return [x, y, width, height].map((side) =>
                        Math.round(side),
                      );
                    }),
                  ),
                );
              };
              find();
            });
          },
          [ROWS, nth],
        );
        assert.equal(there.length, 6);
        assert.deepEqual(copy, there, `${width} px, row ${nth}`);
      });
});

test("the sheet moves at the quiet level, and is a cut with less motion", async () => {
  const moves = (page) =>
    page.evaluate(() => {
      const times = [];
      const { animate } = Element.prototype;
      Element.prototype.animate = function (frames, options) {
        times.push(options.duration + (options.delay ?? 0));
        return animate.call(this, frames, options);
      };
      window.times = times;
    });
  const longest = (page) =>
    page.evaluate(() => Math.max(0, ...window.times.splice(0)));
  for (const still of [false, true])
    await visit("/factory/work", { still }, async (page) => {
      await moves(page);
      await page.locator(ROWS).nth(4).click();
      await opened(page);
      const open = await longest(page);
      await page.waitForFunction(
        () => !document.querySelector("dialog").getAnimations().length,
      );
      await page.keyboard.press("Escape");
      await closed(page);
      const close = await longest(page);
      // The kit has these times: 240 ms to open, 200 ms to close.
      assert.deepEqual(
        [open, close].map(Math.round),
        still ? [0, 0] : [240, 200],
      );
    });
});
