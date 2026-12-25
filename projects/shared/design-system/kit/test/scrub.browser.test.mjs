// Touch: a chart answers a mouse, a finger and the keys. Each test sends real
// input through the browser and compares the answer with the cells of the table.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import { openPage } from "./browser.mjs";
import { chartPage, day, HARD } from "./hard-charts.mjs";

const REPORT = "report-charts.html";
const WIDTHS = [390, 1360];
/** The charts of the report, in page order. */
const [LINE, COLUMNS, RANGE, PAIRS, RANKED, PANELS] = [0, 1, 2, 3, 4, 5];
const ALL = [LINE, COLUMNS, RANGE, PAIRS, RANKED, PANELS];

/** Runs in the page: for each row of a chart, its place in the window from its
    marks and its dates, and the words that its cells give. */
function rowsOf(at) {
  const chart = document.querySelectorAll(".chart")[at];
  const { type } = chart.dataset;
  chart.scrollIntoView({ block: "center", behavior: "instant" });
  const svg = chart.querySelector("svg").getBoundingClientRect();
  const table = chart.querySelector("table");
  const text = (element) => element.textContent.replace(/\s+/g, " ").trim();
  const heads = [...table.tHead.rows[0].cells].map(text);
  const boxes = (selector) =>
    [...chart.querySelectorAll(selector)].map((e) => e.getBoundingClientRect());
  const middle = (box) => (box.left + box.right) / 2;
  const rows = [...table.tBodies[0].rows];
  const dates = rows.map((tr) =>
    Date.parse(tr.dataset.at ?? tr.querySelector("time")?.dateTime),
  );
  const { range, unit, focal } = table.dataset;
  return rows.map((tr, i) => {
    const [name, ...cells] = [...tr.cells].map(text);
    const say = (k) => `${heads[k + 1]} ${cells[k]}`;
    const y = svg.top + svg.height / 3;
    if (type === "line") {
      const points = boxes(".point").map(middle);
      const share = (dates[i] - dates[0]) / (dates.at(-1) - dates[0]);
      const x = points[0] + share * (points.at(-1) - points[0]);
      const gap = !/^\d/.test(cells[0]);
      const words = gap ? cells[0] : say(0);
      const more = range && !gap ? ` · range ${cells[1]} to ${cells[2]}` : "";
      return { name, x, y, words: `${name} · ${words}${more}`, rings: +!gap };
    }
    if (type === "bars")
      return {
        ...{ name, x: middle(boxes(".bar")[i]), y, rings: 0 },
        words: `${name} · ${say(0)}`,
      };
    if (type === "paired") {
      const [left, right] = ["comparison", "focal"].map(
        (role) => boxes(`.bar[data-role="${role}"]`)[i],
      );
      return {
        ...{ name, x: (left.left + right.right) / 2, y, rings: 0 },
        words: `${name} · ${say(1)} · ${say(0)}`,
      };
    }
    if (type === "hbars") {
      const bar = boxes(".bar")[i];
      const own = name === focal ? ` ${unit}` : "";
      return {
        ...{ name, x: svg.left + 20, y: (bar.top + bar.bottom) / 2, rings: 0 },
        words: `${name} · ${cells[0]}${own}`,
      };
    }
    // The second panel. Its path has a corner for each row.
    const path = chart.querySelectorAll(".series-line")[1];
    const [x] = path.getAttribute("d").slice(1).split("L")[i].split(" ");
    const values = cells.map((_, k) => {
      const own = heads[k + 1] === focal ? ` ${unit}` : "";
      return [k, `${cells[k]}${own}`];
    });
    // The focal series is first, and the others keep their order.
    const order = values.toSorted(
      ([a], [b]) => (heads[b + 1] === focal) - (heads[a + 1] === focal),
    );
    return {
      name,
      x: svg.left + +x,
      y: path.getBoundingClientRect().top - 20,
      heads: values.map(([, value]) => value),
      words: [
        name,
        ...order.map(([k, value]) => `${heads[k + 1]} ${value}`),
      ].join(" · "),
      rings: cells.length,
    };
  });
}

/** Runs in the page: the answer that shows, or null. */
function answerOf() {
  const charts = [...document.querySelectorAll(".chart")];
  const shown = charts.filter((e) => e.matches("[data-scrub]"));
  const parts = document.querySelectorAll(".hair, .ring, .scrub, [data-own]");
  const said = document.querySelector(".chart-status").textContent;
  if (!shown.length) return parts.length ? "parts with no answer" : null;
  if (shown.length > 1) return "more than one answer";
  const [chart] = shown;
  if ([...parts].some((part) => !chart.contains(part))) return "a part is left";
  const all = (selector) =>
    [...chart.querySelectorAll(selector)].map((e) => e.textContent);
  const { type } = chart.dataset;
  const texts = type === "hbars" ? "text[data-own]" : ".scrub text";
  return {
    at: charts.indexOf(chart),
    words: all(texts).join(" · "),
    heads: type === "multiples" ? all(":is(.value, .gap)") : undefined,
    rings: chart.querySelectorAll(".ring").length,
    hairs: chart.querySelectorAll(".hair").length,
    said,
  };
}

/** Runs in the page: what is wrong with the place of the answer. */
function placeFaults() {
  const chart = document.querySelector(".chart[data-scrub]");
  const boxOf = (e) => {
    const { left, top, right, bottom } = e.getBoundingClientRect();
    return {
      name: `${e.classList} ${e.textContent}`,
      left,
      top,
      right,
      bottom,
    };
  };
  const all = (selector) => [...chart.querySelectorAll(selector)].map(boxOf);
  const meet = (a, b) =>
    a.left < b.right &&
    b.left < a.right &&
    a.top < b.bottom &&
    b.top < a.bottom;
  const svg = boxOf(chart.querySelector("svg"));
  const [box] = all(".scrub-box");
  if (!box) return chart.dataset.type === "hbars" ? [] : ["no box"];
  const faults = [];
  if (
    box.left < svg.left - 0.1 ||
    box.right > svg.right + 0.1 ||
    box.top < svg.top - 0.1 ||
    box.bottom > svg.bottom
  )
    faults.push("the box leaves the drawing");
  for (const text of all(".scrub text"))
    if (text.left < box.left || text.right > box.right)
      faults.push(`the box cuts ${text.name}`);
  for (const mark of all(".hair, .ring, [data-own]"))
    if (meet(box, mark)) faults.push(`the box covers ${mark.name}`);
  // The letters of a line of text are lower than the line.
  for (const text of all(".chart-text text"))
    if (meet(box, { ...text, top: text.top + 3, bottom: text.bottom - 3 }))
      faults.push(`the box covers the text ${text.name}`);
  // A hair has a piece for each place with no text.
  const values = all(".chart-text text");
  for (const hair of chart.querySelectorAll(".hair")) {
    const at = svg.left + parseFloat(hair.getAttribute("d").slice(1));
    const pieces = hair.getAttribute("d").matchAll(/M\S+ (\S+?)V([^M]+)/g);
    for (const [, from, to] of pieces)
      for (const text of values)
        if (
          meet(text, {
            left: at - 0.5,
            right: at + 0.5,
            top: svg.top + +from + 0.1,
            bottom: svg.top + +to - 0.1,
          })
        )
          faults.push(`the hair goes through ${text.name}`);
  }
  for (const mark of chart.querySelectorAll(".ring + .point"))
    for (const axis of ["cx", "cy"])
      if (
        mark.getAttribute(axis) !==
        mark.previousElementSibling.getAttribute(axis)
      )
        faults.push("a ring is off its point");
  return faults;
}

/** Runs in the page: waits until it has the same scroll place in two frames. */
async function stillPage() {
  let was;
  for (let n = 0; n < 120 && was !== scrollY; n += 1) {
    was = scrollY;
    await new Promise(requestAnimationFrame);
  }
}

/** A page with its answer, and with a finger. */
async function open(options, page = REPORT) {
  const tab = await openPage(page, options);
  const cdp = await tab.context().newCDPSession(tab);
  await cdp.send("Emulation.setTouchEmulationEnabled", { enabled: true });
  const touch = async (type, ...points) => {
    await cdp.send("Input.dispatchTouchEvent", {
      type,
      touchPoints: points.map(([x, y]) => ({ x, y })),
    });
    // The browser gives the moves of a finger to the page once a frame.
    await tab.evaluate(async () => {
      for (const _ of [1, 2]) await new Promise(requestAnimationFrame);
    });
  };
  return {
    tab,
    rows: (at) => tab.evaluate(rowsOf, at),
    answer: () => tab.evaluate(answerOf),
    plot: (at) => tab.locator(".chart-plot").nth(at),
    touch,
    async tap({ x, y }) {
      await touch("touchStart", [x, y]);
      await touch("touchEnd");
    },
    /** Moves a finger in steps, and lifts it. */
    async drag(from, to, steps = 8) {
      await touch("touchStart", [from.x, from.y]);
      for (let n = 1; n <= steps; n += 1) {
        const [x, y] = ["x", "y"].map(
          (key) => from[key] + ((to[key] - from[key]) * n) / steps,
        );
        await touch("touchMove", [x, y]);
      }
      await touch("touchEnd");
    },
    close: () => tab.context().close(),
  };
}
/** A place on the page that is in no chart. */
const OUTSIDE = { x: 1, y: 4 };

test("each row answers a mouse, a finger and the keys with the text of its cells", async () => {
  let seen = 0;
  for (const width of WIDTHS) {
    const page = await open({ width });
    const { tab } = page;
    for (const at of ALL) {
      const rows = await page.rows(at);
      const check = async (row, how, held) => {
        const where = `${width} px, chart ${at}, ${row.name}, ${how}`;
        const got = await page.answer();
        assert.equal(got?.at, at, `${where}: ${JSON.stringify(got)}`);
        // The numbers of the panels are in their heads.
        if (row.heads) assert.deepEqual(got.heads, row.heads, where);
        assert.equal(got.words, row.heads ? row.name : row.words, where);
        assert.equal(got.said, held ? row.words : "", where);
        assert.equal(got.rings, row.rings, where);
        assert.equal(got.hairs, at === RANKED ? 0 : row.heads?.length || 1);
        assert.deepEqual(await tab.evaluate(placeFaults), [], where);
        seen += 1;
      };
      for (const row of rows) {
        await tab.mouse.move(row.x, row.y);
        await check(row, "mouse", false);
      }
      await tab.mouse.move(OUTSIDE.x, OUTSIDE.y);
      assert.equal(await page.answer(), null);
      for (const row of rows) {
        await page.tap(row);
        await check(row, "finger", true);
      }
      await tab.keyboard.press("Escape");
      const [on, back] =
        at === RANKED ? ["ArrowDown", "ArrowUp"] : ["ArrowRight", "ArrowLeft"];
      await page.plot(at).focus();
      for (const row of rows) {
        await tab.keyboard.press(on);
        await check(row, on, true);
      }
      await tab.keyboard.press("Escape");
      for (const row of rows.toReversed()) {
        await tab.keyboard.press(back);
        await check(row, back, true);
      }
      await tab.keyboard.press("End");
      await check(rows.at(-1), "End", true);
      await tab.keyboard.press("Home");
      await check(rows[0], "Home", true);
      await tab.keyboard.press("Escape");
    }
    await page.close();
  }
  // Five ways for 39 rows, twice, and Home and End for each chart.
  assert.equal(seen, 2 * (4 * 39 + 2 * 6));
});

test("a peek follows the mouse, and a click holds and releases", async () => {
  const page = await open({ width: 1360 });
  const { mouse } = page.tab;
  const rows = await page.rows(COLUMNS);
  const words = async () => (await page.answer())?.words;
  const move = (i, down = 0) => mouse.move(rows[i].x, rows[i].y + down);
  const click = async (i) => {
    await move(i);
    await mouse.down();
    await mouse.up();
  };
  await move(1);
  assert.equal(await words(), rows[1].words);
  // The nearest row answers at each height.
  await move(2, 90);
  assert.equal(await words(), rows[2].words);

  await click(2);
  for (const i of [3, 5, 0]) {
    await move(i);
    assert.equal(await words(), rows[2].words, "a held answer stays");
  }
  await mouse.move(OUTSIDE.x, OUTSIDE.y);
  assert.equal(await words(), rows[2].words, "away from the plot");
  await click(4);
  assert.equal(await words(), rows[4].words, "a click moves the hold");
  await click(4);
  assert.equal(await page.answer(), null, "a click on the row releases");

  await click(4);
  await mouse.click(OUTSIDE.x, OUTSIDE.y);
  assert.equal(await page.answer(), null, "a click outside releases");

  await click(4);
  await page.tab.keyboard.press("Escape");
  assert.equal(await page.answer(), null, "Escape releases");
  assert.ok(await page.plot(COLUMNS).evaluate((e) => e.matches(":focus")));

  // A press that moves takes the answer with it, past the edge of the plot.
  await move(1);
  await mouse.down();
  await move(3);
  assert.equal(await words(), rows[3].words);
  await mouse.move(1350, rows[0].y, { steps: 3 });
  await mouse.up();
  assert.equal(await words(), rows.at(-1).words);

  // In ranked bars a drag of the mouse goes down the rows.
  const ranks = await page.rows(RANKED);
  await mouse.move(ranks[0].x, ranks[0].y);
  await mouse.down();
  await mouse.move(ranks[3].x, ranks[3].y, { steps: 4 });
  await mouse.up();
  assert.equal(await words(), ranks[3].words);
  await page.close();
});

test("a finger holds with a tap or a sideways drag, and releases", async () => {
  const page = await open();
  const words = async () => (await page.answer())?.words;
  const rows = await page.rows(LINE);
  await page.tap(rows[1]);
  assert.equal(await words(), rows[1].words);
  await page.tap(rows[1]);
  assert.equal(await page.answer(), null, "a tap on the row releases");

  await page.touch("touchStart", [rows[0].x, rows[0].y]);
  assert.equal(await page.answer(), null, "a press alone shows no answer");
  for (const { x, y, words: own } of rows.slice(1, 4)) {
    // A finger is never level.
    await page.touch("touchMove", [x, y + 9]);
    assert.equal(await words(), own, "a drag follows");
  }
  await page.touch("touchEnd");
  assert.equal(await words(), rows[3].words, "it stays where the finger lifts");
  await page.tap(OUTSIDE);
  assert.equal(await page.answer(), null, "a tap outside releases");
  await page.close();
});

test("a vertical drag scrolls the page and changes no answer", async () => {
  const page = await open();
  const { tab } = page;
  const scrolled = () => tab.evaluate(() => scrollY);
  for (const at of ALL) {
    const area = page.plot(at);
    const action = await area.evaluate((e) => getComputedStyle(e).touchAction);
    assert.equal(action, "pan-y pinch-zoom");
    const [row, other] = await page.rows(at);
    const up = (from) => ({ x: from.x + 5, y: from.y - 120 });
    const before = await scrolled();
    await page.drag(row, up(row));
    assert.equal(await page.answer(), null, `chart ${at}`);
    // The browser took the finger, so this is a real scroll.
    assert.ok((await scrolled()) > before + 60, `chart ${at} scrolls`);

    await tab.evaluate(stillPage);
    const [, held] = await page.rows(at);
    assert.equal(held.name, other.name);
    await page.tap(held);
    const was = await page.answer();
    await page.drag(held, up(held));
    assert.deepEqual(await page.answer(), was, "a held answer stays");
    await tab.keyboard.press("Escape");
  }
  await page.close();
});

test("a drag stays in the panel in which it started", async () => {
  const page = await open();
  const rows = await page.rows(PANELS);
  const left = () =>
    page.tab.evaluate(
      () => document.querySelector(".scrub").getBoundingClientRect().left,
    );
  // From the second panel over the first one: the first row of the second.
  await page.touch("touchStart", [rows[3].x, rows[3].y]);
  await page.touch("touchMove", [rows[1].x, rows[1].y]);
  await page.touch("touchMove", [rows[0].x - 100, rows[0].y]);
  assert.equal((await page.answer()).words, rows[0].name);
  assert.ok((await left()) > rows[0].x);
  await page.touch("touchEnd");
  // A tap in the first panel has its answer there.
  await page.tap({ x: rows[3].x - 185, y: rows[3].y });
  assert.equal((await page.answer()).words, rows[3].name);
  assert.ok((await left()) < rows[0].x);
  await page.close();
});

test("the keys give an answer that leaves with the focus", async () => {
  const page = await open({ width: 1360 });
  const { tab } = page;
  const rows = await page.rows(LINE);
  const claim = await tab.locator(".claim").first().textContent();
  const label = await page.plot(LINE).getAttribute("aria-label");
  assert.equal(label, claim.replace(/\s+/g, " ").trim());
  assert.equal(await page.plot(LINE).getAttribute("role"), "group");

  await tab.locator("body").press("Tab");
  const focused = () =>
    tab.evaluate(() =>
      [...document.querySelectorAll(".chart-plot")].indexOf(
        document.activeElement,
      ),
    );
  assert.equal(await focused(), LINE);
  const ring = await page.plot(LINE).evaluate((e) => {
    const { outlineStyle, outlineWidth, outlineOffset } = getComputedStyle(e);
    return [outlineStyle, outlineWidth, outlineOffset].join(" ");
  });
  assert.equal(ring, "solid 2px 2px");
  await tab.keyboard.press("ArrowLeft");
  assert.equal((await page.answer()).words, rows.at(-1).words);
  await tab.keyboard.press("ArrowRight");
  assert.equal((await page.answer()).words, rows.at(-1).words, "the last row");
  // The mouse changes nothing here, and the keys go on from here.
  await tab.mouse.move(rows[1].x, rows[1].y);
  await tab.keyboard.press("ArrowLeft");
  assert.equal((await page.answer()).words, rows.at(-2).words);
  await tab.keyboard.press("Escape");
  assert.equal(await page.answer(), null);
  assert.equal(await focused(), LINE);
  await tab.keyboard.press("ArrowRight");
  assert.equal((await page.answer()).words, rows[0].words);
  // One Tab goes from this plot to the next one.
  await tab.keyboard.press("Tab");
  assert.equal(await page.answer(), null);
  assert.equal(await focused(), COLUMNS);

  // An answer of a pointer stays when the focus goes.
  await tab.mouse.click(rows[1].x, rows[1].y);
  await tab.keyboard.press("Tab");
  assert.equal((await page.answer()).words, rows[1].words);
  await page.close();
});

test("the page has one answer at a time", async () => {
  const page = await open({ width: 1360 });
  const { tab } = page;
  const [, line] = await page.rows(LINE);
  // The two charts stand side by side, so both are in the window.
  const columns = await page.rows(COLUMNS);
  await tab.mouse.click(line.x, line.y);
  await tab.mouse.move(columns[1].x, columns[1].y);
  assert.equal((await page.answer()).words, line.words, "a held one stays");
  await tab.mouse.click(columns[1].x, columns[1].y);
  assert.equal((await page.answer()).words, columns[1].words);
  await page.plot(LINE).focus();
  await tab.keyboard.press("Home");
  assert.equal((await page.answer()).at, LINE);
  await page.tap(columns[3]);
  assert.equal((await page.answer()).words, columns[3].words);
  await page.close();
});

test("an answer sets no style, and nothing of it is left after it", async () => {
  const page = await open();
  const { tab } = page;
  const look = () =>
    tab.evaluate(() => [
      document.querySelectorAll("[style]").length,
      document.documentElement.outerHTML,
    ]);
  for (const at of ALL) {
    const [, row] = await page.rows(at);
    const [styles, before] = await look();
    assert.equal(styles, 0);
    const ways = {
      peek: [
        () => tab.mouse.move(row.x, row.y),
        () => tab.mouse.move(OUTSIDE.x, OUTSIDE.y),
      ],
      tap: [() => page.tap(row), () => page.tap(row)],
      keys: [
        async () => {
          await page.plot(at).focus();
          await tab.keyboard.press("End");
        },
        () => page.plot(at).blur(),
      ],
    };
    for (const [name, [start, end]] of Object.entries(ways)) {
      await start();
      const [during, html] = await look();
      assert.equal(during, 0, `chart ${at}, ${name}`);
      assert.ok(html !== before, `chart ${at}, ${name} shows`);
      await end();
      const [, after] = await look();
      assert.ok(after === before, `chart ${at}, ${name}: something is left`);
    }
  }
  await page.close();
});

test("the page says a held answer and an answer of the keys, and no peek", async () => {
  const page = await open({ width: 1360 });
  const { tab } = page;
  const status = tab.locator('[aria-live="polite"].chart-status');
  assert.equal(await status.count(), 1);
  const said = () => status.textContent();
  const rows = await page.rows(PAIRS);
  // Each change of the words, also one that does not last.
  await status.evaluate((element) => {
    globalThis.changes = 0;
    new MutationObserver(() => (globalThis.changes += 1)).observe(element, {
      childList: true,
      characterData: true,
      subtree: true,
    });
  });
  for (const { x, y } of rows) await tab.mouse.move(x, y);
  assert.equal((await page.answer()).words, rows.at(-1).words);
  assert.equal(await tab.evaluate(() => globalThis.changes), 0);
  await tab.mouse.down();
  await tab.mouse.up();
  assert.equal(await said(), "Sun · This week 9 · Last week 10");
  await tab.keyboard.press("ArrowLeft");
  assert.equal(await said(), rows.at(-2).words);
  await tab.keyboard.press("Escape");
  assert.equal(await said(), "");
  await page.close();
});

const PART = readFileSync(
  new URL(`../pages/${REPORT}`, import.meta.url),
  "utf8",
).replaceAll(
  '<figure class="figure">',
  '<figure class="figure" data-part="a">',
);

test("a new drawing keeps a held answer, with the numbers of now", async () => {
  const page = await open({}, PART);
  const { tab } = page;
  const [, row] = await page.rows(LINE);
  const table = tab.locator(".chart table").first();
  const words = async () => (await page.answer())?.words;
  const hold = async () => {
    await page.tap((await page.rows(LINE))[1]);
    assert.equal(await words(), "W48 · Rounds 2.4");
  };
  await page.tap(row);
  assert.equal(await words(), "W48 · Rounds 2.1");
  await table
    .locator("tbody td")
    .nth(1)
    .evaluate((td) => {
      td.textContent = "2.4";
    });
  assert.equal(await words(), "W48 · Rounds 2.4");
  assert.equal((await page.answer()).said, "W48 · Rounds 2.4");
  assert.deepEqual(await tab.evaluate(placeFaults), []);
  await tab.setViewportSize({ width: 700, height: 844 });
  await tab.waitForFunction(
    () => +document.querySelector(".chart-svg").getAttribute("width") > 400,
  );
  assert.equal(await words(), "W48 · Rounds 2.4");

  // The row keeps its answer when it moves, and takes it away when it goes.
  await table.evaluate((e) => e.tBodies[0].rows[0].remove());
  assert.equal(await words(), "W48 · Rounds 2.4");
  await table.evaluate((e) => e.tBodies[0].rows[0].remove());
  assert.equal(await page.answer(), null);
  await tab.reload();
  await tab.evaluate(() => document.fonts.ready.then(() => {}));

  for (const load of ["loading", "empty", "failed"]) {
    await table
      .locator("tbody td")
      .nth(1)
      .evaluate((td) => {
        td.textContent = "2.4";
      });
    await hold();
    const set = (value) =>
      tab
        .locator(".figure")
        .first()
        .evaluate((figure, to) => {
          if (to) figure.dataset.load = to;
          else delete figure.dataset.load;
        }, value);
    await set(load);
    assert.equal(await page.answer(), null, load);
    await tab.mouse.move(row.x, row.y);
    await page.plot(LINE).focus();
    await tab.keyboard.press("ArrowRight");
    assert.equal(await page.answer(), null, `${load} has no row`);
    await tab.mouse.move(OUTSIDE.x, OUTSIDE.y);
    await set("");
    assert.equal(await page.answer(), null, "it does not come back");
  }
  await page.close();
});

test("a text that the box must cover hides, and comes back", async () => {
  // A column that reaches the top of its scale, and the answer beside it.
  const page = await open({}, PART.replace(">31</td>", ">40</td>"));
  const under = () =>
    page.tab.evaluate(() =>
      [...document.querySelectorAll("[data-under]")].map(
        (e) => `${e.textContent} ${getComputedStyle(e).visibility}`,
      ),
    );
  const [, row] = await page.rows(COLUMNS);
  await page.tap(row);
  assert.deepEqual(await under(), ["40 hidden"]);
  // It still leaves its own row free.
  const faults = await page.tab.evaluate(placeFaults);
  assert.deepEqual(
    faults.filter((line) => !line.startsWith("the box covers the text")),
    [],
  );
  await page.tab.keyboard.press("Escape");
  assert.deepEqual(await under(), []);
  await page.close();
});

test("the leader of a name that the box covers hides with the name", async () => {
  const page = await open({}, HARD["long names in pairs"]);
  const shown = () =>
    page.tab.evaluate(() =>
      [".series-label", ".leader"].map(
        (kind) =>
          [...document.querySelectorAll(`.chart-svg ${kind}`)].filter(
            (element) => getComputedStyle(element).visibility !== "hidden",
          ).length,
      ),
    );
  assert.deepEqual(await shown(), [2, 2]);
  await page.plot(0).focus();
  // The box of the last row stands on the name of the second series.
  await page.tab.keyboard.press("End");
  assert.deepEqual(await shown(), [1, 1]);
  await page.tab.keyboard.press("Escape");
  assert.deepEqual(await shown(), [2, 2]);
  await page.close();
});

test("paper has no answer", async () => {
  const page = await open();
  const [, row] = await page.rows(RANGE);
  await page.tap(row);
  assert.ok(await page.answer());
  for (const event of ["beforeprint", "afterprint"]) {
    await page.tab.evaluate((name) => dispatchEvent(new Event(name)), event);
    assert.equal(await page.answer(), null, event);
  }
  await page.close();
});

test("each drawing sends kit:draw, and the first one too", async () => {
  // This script is before the kit, so it hears of each drawing.
  const page = await open(
    {},
    PART.replace(
      '<link rel="stylesheet"',
      `<script>globalThis.seen = [];
       document.addEventListener("kit:draw", ({ target, detail }) => seen.push([
         target.className, Object.keys(detail).join(), detail.paper,
         detail.data?.rows.length, detail.places?.rows.length,
         detail.plot.svg.isConnected]));</script><link rel="stylesheet"`,
    ),
  );
  const seen = () => page.tab.evaluate(() => globalThis.seen.splice(0));
  const first = await seen();
  assert.ok(first.length >= ALL.length);
  const keys = "plot,data,places,paper";
  assert.deepEqual(first[0], ["chart", keys, false, 5, 5, true]);
  await page.tab.evaluate(() => dispatchEvent(new Event("beforeprint")));
  const paper = await seen();
  assert.equal(paper.length, ALL.length);
  assert.deepEqual(paper[0], ["chart", keys, true, 5, 5, true]);
  await page.tab
    .locator(".figure")
    .first()
    .evaluate((figure) => {
      figure.dataset.load = "loading";
    });
  assert.deepEqual(await seen(), [
    ["chart", keys, false, undefined, undefined, true],
  ]);
  await page.close();
});

test("a range is said once, with the series that has it", async () => {
  const page = await open({ width: 1360 });
  const { tab } = page;
  await tab
    .locator(".chart table")
    .nth(RANGE)
    .evaluate((table) => {
      const [, median] = table.tHead.rows[0].cells;
      const target = median.cloneNode();
      median.dataset.label = "median";
      target.dataset.label = "target";
      target.textContent = "Target";
      median.after(target);
      for (const tr of table.tBodies[0].rows) {
        const cell = tr.cells[1].cloneNode();
        cell.textContent = "6";
        tr.cells[1].after(cell);
      }
    });
  await page.plot(RANGE).focus();
  await tab.keyboard.press("Home");
  assert.equal(
    (await page.answer()).words,
    "12 Dec · Median 9 · range 4 to 14 · Target 6",
  );
  await page.close();
});

test("a plot with no data has no role and no label, until it has data", async () => {
  const page = await open(
    {},
    PART.replaceAll('data-part="a"', 'data-part="a" data-load="loading"'),
  );
  const state = () =>
    page
      .plot(LINE)
      .evaluate((plot) =>
        ["role", "aria-label", "tabindex"].map((name) =>
          plot.hasAttribute(name),
        ),
      );
  assert.deepEqual(await state(), [false, false, false]);
  await page.tab
    .locator(".figure")
    .first()
    .evaluate((figure) => {
      delete figure.dataset.load;
    });
  assert.deepEqual(await state(), [true, true, true]);
  await page.close();
});

/** Runs in the page: what of the answer leaves the drawing or its box, the
    texts of the box, and the places of the hairs. */
function boxFaults() {
  const chart = document.querySelector(".chart[data-scrub]");
  const svg = chart.querySelector("svg").getBoundingClientRect();
  const box = chart.querySelector(".scrub-box")?.getBoundingClientRect();
  const out = (inner, outer) =>
    inner.left < outer.left - 0.5 ||
    inner.right > outer.right + 0.5 ||
    inner.top < outer.top - 0.5 ||
    inner.bottom > outer.bottom + 0.5;
  const faults = [];
  if (box && out(box, svg))
    faults.push(`the box goes from ${box.left} to ${box.right}`);
  for (const text of chart.querySelectorAll(
    ".scrub text, .scrub-number, .scrub-gap",
  ))
    if (out(text.getBoundingClientRect(), box))
      faults.push(`"${text.textContent}" is not in the box`);
  return {
    faults,
    wide: document.documentElement.scrollWidth,
    texts: [...chart.querySelectorAll(".scrub text")].map((e) => e.textContent),
    hairs: [...chart.querySelectorAll(".hair")].map((e) => {
      const [x, y] = e.getAttribute("d").slice(1).split("V")[0].split(" ");
      return { x: svg.left + +x, y: svg.top + +y + 1 };
    }),
  };
}

/** One word that is wider than each side of a hair in the middle. */
const WORD = chartPage(
  'data-chart="bars"',
  [">rebases/after/a/merge/to/the/branch"],
  [day(1, 5), day(2, 7), day(3, 6), day(4, 2), day(5, 4)],
);

test("the box of each hard chart stays in the drawing, with all its words", async () => {
  let wrapped = 0;
  for (const [name, html] of Object.entries({ ...HARD, WORD })) {
    const page = await open({}, html);
    const { tab } = page;
    for (const width of WIDTHS) {
      await tab.setViewportSize({ width, height: 900 });
      await tab.waitForFunction(() => {
        const svg = document.querySelector(".chart-svg");
        return +svg.getAttribute("width") === svg.closest(".chart").clientWidth;
      });
      const wide = await tab.evaluate(
        () => document.documentElement.scrollWidth,
      );
      const check = async (where) => {
        const seen = await tab.evaluate(boxFaults);
        assert.deepEqual(seen.faults, [], where);
        assert.equal(seen.wide, wide, where);
        return seen;
      };
      const down = await tab.locator('[data-type="hbars"]').count();
      const rows = await tab.locator("tbody tr").count();
      const places = [];
      await page.plot(0).focus();
      for (let i = 0; i < rows; i += 1) {
        await tab.keyboard.press(down ? "ArrowDown" : "ArrowRight");
        const where = `${name}, ${width} px, row ${i}`;
        const { texts, hairs } = await check(where);
        const { said } = await page.answer();
        // Each word is there, in the order of the status.
        const words = (text) => text.replace(/[\s·]+/g, " ").trim();
        if (hairs.length === 1)
          assert.equal(words(texts.join(" ")), words(said), where);
        // More lines than a line for the row, each series and its range.
        const lines = said.split(" · ").length;
        if (hairs.length === 1 && texts.length > lines) wrapped += 1;
        if (hairs.length > 1) places.push(...hairs);
      }
      await tab.keyboard.press("Escape");
      // The keys start in the first panel, and the mouse goes to each one.
      for (const { x, y } of places) {
        await tab.mouse.move(x, y);
        await check(`${name}, ${width} px, a panel at ${x} ${y}`);
      }
    }
    await page.close();
  }
  assert.ok(wrapped > 1, "a box has a name in two lines");
});

test("a second finger and a cancel give back the answer before a drag", async () => {
  const page = await open();
  const words = async () => (await page.answer())?.words;
  const rows = await page.rows(LINE);
  const at = ({ x, y }) => [x, y];
  const loseCapture = () =>
    page.plot(LINE).evaluate((e) => {
      for (let id = 0; id < 100; id += 1)
        if (e.hasPointerCapture(id)) e.releasePointerCapture(id);
    });
  const ends = {
    "a second finger": async (finger) => {
      await page.touch("touchStart", finger, [finger[0], finger[1] + 60]);
      const now = await words();
      // The first finger changes nothing more, and neither lift is a tap.
      await page.touch("touchMove", at(rows[3]), [finger[0], finger[1] + 60]);
      assert.equal(await words(), now);
      await page.touch("touchEnd");
    },
    "a cancel": () => page.touch("touchCancel"),
    "a lost capture": async () => {
      await loseCapture();
      await page.touch("touchMove", at(rows[3]));
      await page.touch("touchEnd");
    },
  };
  for (const [name, stop] of Object.entries(ends)) {
    // A drag with no answer before it.
    await page.touch("touchStart", at(rows[0]));
    await page.touch("touchMove", at(rows[2]));
    assert.equal(await words(), rows[2].words, name);
    await stop(at(rows[2]));
    assert.equal(await page.answer(), null, name);

    // A held answer is there before the drag, and it is held again.
    await page.tap(rows[1]);
    await page.touch("touchStart", at(rows[0]));
    await page.touch("touchMove", at(rows[2]));
    assert.equal(await words(), rows[2].words, name);
    await stop(at(rows[2]));
    const back = await page.answer();
    assert.equal(back?.words, rows[1].words, name);
    assert.equal(back.said, rows[1].words, name);

    // A press with no drag changes nothing. Here the mouse loses its capture.
    if (name === "a lost capture") {
      await page.tab.mouse.move(...at(rows[3]));
      await page.tab.mouse.down();
      await page.tab.mouse.move(rows[3].x + 2, rows[3].y);
      await loseCapture();
      await page.tab.mouse.move(rows[3].x + 3, rows[3].y);
      await page.tab.mouse.up();
    } else {
      await page.touch("touchStart", at(rows[3]));
      await stop(at(rows[3]));
    }
    assert.equal(await words(), rows[1].words, name);
    await page.tap(rows[1]);
    assert.equal(await page.answer(), null, `${name}: the next tap is a tap`);
  }
  await page.close();
});

test("a pinch on a chart zooms the page and gives no answer", async () => {
  const page = await open();
  const { tab } = page;
  const cdp = await tab.context().newCDPSession(tab);
  // Only the page of a phone zooms.
  await cdp.send("Emulation.setDeviceMetricsOverride", {
    ...{ width: 390, height: 844, deviceScaleFactor: 1, mobile: true },
  });
  const [, , { x, y }] = await page.rows(LINE);
  const fingers = (off) => [
    [x - off, y],
    [x + off, y],
  ];
  await page.touch("touchStart", ...fingers(20));
  for (let off = 30; off < 100; off += 10)
    await page.touch("touchMove", ...fingers(off));
  await page.touch("touchEnd");
  assert.ok((await tab.evaluate(() => visualViewport.scale)) > 1.5);
  assert.equal(await page.answer(), null);
  await page.close();
});

test("another pointer does not change a press", async () => {
  const page = await open({ width: 1360 });
  const { tab } = page;
  const { mouse } = tab;
  const words = async () => (await page.answer())?.words;
  const rows = await page.rows(LINE);
  await page.touch("touchStart", [rows[0].x, rows[0].y]);
  await page.touch("touchMove", [rows[2].x, rows[2].y]);
  await mouse.move(rows[4].x, rows[4].y);
  assert.equal(await words(), rows[2].words, "a mouse over the same plot");
  await page.touch("touchMove", [rows[1].x, rows[1].y]);
  assert.equal(await words(), rows[1].words, "the finger still drags");
  await page.touch("touchEnd");
  assert.equal(await words(), rows[1].words);
  await page.close();
});

test("a mouse that is up again ends a press with no lift", async () => {
  const page = await open({ width: 1360 });
  const { tab } = page;
  const { mouse } = tab;
  const rows = await page.rows(LINE);
  const cdp = await tab.context().newCDPSession(tab);
  await mouse.move(rows[0].x, rows[0].y);
  await mouse.down();
  for (const { x, y, words: own } of [rows[2], rows[3]]) {
    await cdp.send("Input.dispatchMouseEvent", {
      ...{ type: "mouseMoved", x, y, button: "none", buttons: 0 },
    });
    const got = await page.answer();
    assert.equal(got?.words, own);
    assert.equal(got.said, "", "a peek");
  }
  await mouse.up();
  await mouse.move(OUTSIDE.x, OUTSIDE.y);
  assert.equal(await page.answer(), null);
  await page.close();
});

test("a pen scrolls as a finger does, and peeks as a mouse does", async () => {
  const page = await open();
  const { tab } = page;
  const cdp = await tab.context().newCDPSession(tab);
  const pen = (type, { x, y }, buttons) =>
    cdp.send("Input.dispatchMouseEvent", {
      ...{ type, x, y, buttons, clickCount: 1, pointerType: "pen" },
      button: buttons || type === "mouseReleased" ? "left" : "none",
    });
  const rows = await page.rows(RANKED);
  await pen("mouseMoved", rows[1], 0);
  assert.equal((await page.answer())?.words, rows[1].words);
  await pen("mouseMoved", OUTSIDE, 0);
  assert.equal(await page.answer(), null);
  await pen("mousePressed", rows[0], 1);
  for (const row of rows.slice(1, 4)) {
    await pen("mouseMoved", row, 1);
    assert.equal(await page.answer(), null);
  }
  await pen("mouseReleased", rows[3], 0);
  assert.equal(await page.answer(), null);
  await pen("mousePressed", rows[2], 1);
  await pen("mouseReleased", rows[2], 0);
  assert.equal((await page.answer())?.words, rows[2].words);
  await page.close();
});

const small = (rows, heads = ["Build", "Test"]) =>
  chartPage(
    'data-chart="multiples"',
    heads.map((name) => `data-label="${name}">${name}`),
    rows,
  );

test("an answer goes to the last panel when its own is gone", async () => {
  const page = await open({}, small([day(1, 3, 4), day(2, 5, 6)]));
  const { tab } = page;
  const edges = () =>
    tab.evaluate(() => {
      const { left, width, top } = document
        .querySelector(".chart-svg")
        .getBoundingClientRect();
      return { x: left + width - 4, y: top + 60 };
    });
  const drop = () =>
    tab.evaluate(() => {
      for (const row of document.querySelectorAll("tr")) row.cells[2].remove();
    });
  const place = await edges();
  await page.tap(place);
  assert.equal((await page.answer()).said, "2 Dec · Build 5 · Test 6");
  // A drag in that panel goes on too, and so does the lift of a press.
  await page.touch("touchStart", [place.x, place.y]);
  await drop();
  const got = await page.answer();
  assert.deepEqual([got.said, got.hairs], ["2 Dec · Build 5", 1]);
  await page.touch("touchMove", [place.x - 300, place.y]);
  assert.equal((await page.answer()).said, "1 Dec · Build 3");
  await page.touch("touchEnd");
  await tab.keyboard.press("Escape");
  assert.equal(await page.answer(), null);
  await page.close();
});

test("a fault in an answer leaves nothing of it", async () => {
  const page = await open(
    {},
    PART.replace(
      '<link rel="stylesheet"',
      `<script>document.addEventListener("kit:draw", ({ detail }) => {
         const { role } = detail.places;
         detail.places.role = (i, k) => {
           if (i === 2) throw new Error("planted");
           return role?.(i, k);
         };
       }, true);</script><link rel="stylesheet"`,
    ),
  );
  const { tab } = page;
  const errors = [];
  tab.on("pageerror", ({ message }) => errors.push(message));
  const rows = await page.rows(LINE);
  await page.tap(rows[1]);
  assert.equal((await page.answer()).said, rows[1].words);
  await page.tap(rows[2]);
  assert.deepEqual(errors, ["planted"]);
  assert.equal(await page.answer(), null);
  assert.equal(await tab.locator(".chart-status").textContent(), "");
  await page.tap(rows[3]);
  assert.equal((await page.answer()).said, rows[3].words);
  await page.close();
});

test("the lift of a press reads its row again", async () => {
  const page = await open({}, PART);
  const errors = [];
  page.tab.on("pageerror", ({ message }) => errors.push(message));
  const rows = await page.rows(COLUMNS);
  const { x, y } = rows.at(-1);
  await page.touch("touchStart", [x, y]);
  await page.tab
    .locator(".chart table")
    .nth(COLUMNS)
    .evaluate((table) => table.tBodies[0].rows[6].remove());
  await page.touch("touchEnd");
  assert.deepEqual(errors, []);
  assert.equal((await page.answer())?.words, rows.at(-2).words);
  await page.close();
});

test("an answer leaves with the drawing of its chart", async () => {
  const page = await open(
    {},
    PART.replace(
      '<figure class="figure" data-part="a">',
      '<div id="fold"><figure class="figure" data-part="a">',
    ).replace("</figure>", "</figure></div>"),
  );
  const { tab } = page;
  // The status is empty, and another chart peeks.
  const gone = async (name) => {
    await tab.waitForFunction(
      () => !document.querySelector(".chart-status").textContent,
      null,
      { timeout: 2000 },
    );
    assert.equal(await page.answer(), null, name);
    const [row] = await page.rows((await tab.locator(".chart").count()) - 1);
    await tab.mouse.move(row.x, row.y);
    assert.ok(await page.answer(), `${name}: another chart peeks`);
    await tab.mouse.move(OUTSIDE.x, OUTSIDE.y);
    assert.equal(await page.answer(), null, name);
  };
  const hold = async () => {
    const [, row] = await page.rows(LINE);
    await page.tap(row);
    assert.equal((await page.answer()).said, row.words);
  };
  const drawings = () => tab.locator("#fold .chart-svg").count();
  const frames = () =>
    tab.evaluate(async () => {
      for (const _ of [1, 2, 3]) await new Promise(requestAnimationFrame);
    });

  await hold();
  const cells = await tab.locator("#fold td").allTextContents();
  const write = (texts) =>
    tab.locator("#fold td").evaluateAll((all, to) => {
      all.forEach((td, i) => (td.textContent = to[i]));
    }, texts);
  await write(cells.map(() => "none"));
  assert.ok(await tab.locator("#fold table").isVisible());
  await gone("no number");
  await write(cells);
  await frames();
  assert.equal(await drawings(), 1);
  assert.equal(await page.answer(), null, "it does not come back");

  await hold();
  const fold = (closed) =>
    tab.locator("#fold").evaluate((e, to) => (e.hidden = to), closed);
  await fold(true);
  await gone("a closed part");
  await fold(false);
  await frames();
  assert.equal(await drawings(), 1);
  assert.equal(await page.answer(), null, "it does not come back");

  await hold();
  await tab.locator("#fold").evaluate((e) => e.remove());
  await gone("a chart that a host takes away");
  await page.close();
});

test("a cell that is not there is a gap with the words no data", async () => {
  const two = ['data-label="build">Build', 'data-label="test">Test'];
  const cases = {
    line: ['data-focal="Build"', two, [day(1, 3, 4), day(2, 5), day(3, 6, 7)]],
    bars: ["", [">Build"], [day(1, 3), day(2), day(3, 6)]],
    paired: [
      'data-focal="Build"',
      two,
      [day(1, 3, 4), day(2, 5), day(3, 6, 7)],
    ],
    hbars: ["", [">Build"], [day(1, 3), day(2), day(3, 6)]],
    multiples: ["", two, [day(1, 3, 4), day(2, 5), day(3, 6, 7)]],
  };
  const range = [
    'data-focal="Build" data-range="Low High"',
    [">Build", ">Low", ">High"],
    [day(1, 3, 2, 4), day(2, 5, 3), day(3, 6, 5, 7)],
  ];
  const single = "2 Dec · no data";
  const said = { bars: single, hbars: single };
  const seen = async (type, [attributes, heads, rows]) => {
    const html = chartPage(`data-chart="${type}" ${attributes}`, heads, rows);
    const page = await open({}, html);
    await page.plot(0).focus();
    await page.tab.keyboard.press("Home");
    const key = type === "hbars" ? "ArrowDown" : "ArrowRight";
    await page.tab.keyboard.press(key);
    const answer = await page.answer();
    const texts = await page.tab.locator("svg text").allTextContents();
    await page.close();
    for (const text of [...texts, answer.said])
      assert.doesNotMatch(text, /undefined|NaN/, type);
    return answer.said;
  };
  for (const [type, parts] of Object.entries(cases))
    assert.equal(
      await seen(type, parts),
      said[type] ?? "2 Dec · Build 5 · Test no data",
      type,
    );
  assert.equal(
    await seen("line", range),
    "2 Dec · Build 5 · range 3 to no data",
  );
});

test("a held answer stays at its own row, also with a twin of its name", async () => {
  const rows = [
    ["Mon", null, 1],
    ["Tue", null, 2],
    ["Mon", null, 3],
    ["Wed", null, 4],
  ];
  const page = await open({}, chartPage('data-chart="bars"', [">PRs"], rows));
  const { tab } = page;
  await page.plot(0).focus();
  await tab.keyboard.press("End");
  await tab.keyboard.press("ArrowLeft");
  assert.equal((await page.answer()).said, "Mon · PRs 3");
  const change = (work) => tab.locator("tbody").evaluate(work);
  await change((body) => {
    const row = body.rows[1].cloneNode(true);
    row.cells[0].textContent = "Sun";
    row.cells[1].textContent = "7";
    body.prepend(row);
  });
  assert.equal((await page.answer()).said, "Mon · PRs 3");
  // With one Monday, the second one is gone.
  await change((body) => body.rows[3].remove());
  assert.equal(await page.answer(), null);
  await page.close();

  // Two rows of a line have one name, and each has its date.
  const dated = [
    ["Mon", "2026-12-07", 1],
    ["Mon", "2026-12-14", 2],
    ["Mon", "2026-12-21", 3],
  ];
  const line = await open({}, chartPage('data-chart="line"', [">PRs"], dated));
  await line.plot(0).focus();
  await line.tab.keyboard.press("End");
  await line.tab.keyboard.press("ArrowLeft");
  assert.equal((await line.answer()).said, "Mon · PRs 2");
  await line.tab
    .locator("tbody")
    .evaluate((body) => void body.rows[0].remove());
  assert.equal((await line.answer()).said, "Mon · PRs 2");
  await line.close();
});

test("a drawing of many rows measures 24 texts of a panel or less", async () => {
  const heads = Array.from({ length: 12 }, (_, k) => `Series ${k + 1}`);
  const rows = Array.from({ length: 365 }, (_, i) => [
    `Day ${i + 1}`,
    null,
    ...heads.map((_, k) => (((i + 1) * (k + 7919)) % 9000) + 1),
  ]);
  const page = await open(
    {},
    small(rows, heads).replace(
      '<link rel="stylesheet"',
      `<script>globalThis.sums = { drawings: 0, measures: 0 };
       const { getBBox } = SVGGraphicsElement.prototype;
       SVGGraphicsElement.prototype.getBBox = function () {
         // A text that is only measured is at the point (0, 0).
         if (this.matches(".value") && this.getAttribute("x") === "0" &&
             this.getAttribute("y") === "0") sums.measures += 1;
         return getBBox.call(this);
       };
       document.addEventListener("kit:draw", () => (sums.drawings += 1));
       </script><link rel="stylesheet"`,
    ),
  );
  const { drawings, measures } = await page.tab.evaluate(() => globalThis.sums);
  assert.ok(drawings > 0 && measures > 0);
  assert.ok(measures <= drawings * 12 * 24, `${measures} in ${drawings}`);
  await page.close();
});

/** Puts in `globalThis.kept` whether the page kept the default of each key. */
const watchKeys = (tab) =>
  tab.evaluate(() => {
    globalThis.kept = [];
    addEventListener("keydown", (event) =>
      globalThis.kept.push(`${event.key} ${!event.defaultPrevented}`),
    );
  });
const keptOf = (tab) => tab.evaluate(() => globalThis.kept.splice(0).join());

test("Escape releases a held answer, and leaves each other Escape alone", async () => {
  const page = await open({ width: 1360 });
  const { tab } = page;
  const { mouse, keyboard } = tab;
  const words = async () => (await page.answer())?.words;
  const rows = await page.rows(LINE);
  await watchKeys(tab);
  await keyboard.press("Escape");
  assert.equal(await keptOf(tab), "Escape true", "no answer");
  await mouse.move(rows[1].x, rows[1].y);
  await keyboard.press("Escape");
  assert.equal(await keptOf(tab), "Escape true", "a peek");
  assert.equal(await words(), rows[1].words);

  await mouse.down();
  await mouse.up();
  await tab.evaluate(() =>
    document.body.addEventListener("keydown", (e) => e.preventDefault(), {
      once: true,
    }),
  );
  await keyboard.press("Escape");
  assert.equal(await words(), rows[1].words, "a dialog used this Escape");
  await keptOf(tab);
  await keyboard.press("Escape");
  assert.equal(await keptOf(tab), "Escape false");
  assert.equal(await page.answer(), null);

  // In a drag, the answer leaves until the lift.
  await mouse.click(rows[4].x, rows[4].y);
  await mouse.move(rows[0].x, rows[0].y);
  await mouse.down();
  await mouse.move(rows[2].x, rows[2].y);
  assert.equal(await words(), rows[2].words);
  await keyboard.press("Escape");
  assert.equal(await page.answer(), null);
  await mouse.move(rows[3].x, rows[3].y);
  assert.equal(await page.answer(), null, "the press shows no answer again");
  await mouse.up();
  assert.equal(await page.answer(), null, "the lift is no tap");
  await mouse.move(rows[1].x, rows[1].y);
  assert.equal(await words(), rows[1].words, "a move is a peek again");
  await page.close();
});

test("an arrow key at an end keeps its default, so the page scrolls", async () => {
  const page = await open();
  const { tab } = page;
  await watchKeys(tab);
  for (const [at, on, back] of [
    [RANKED, "ArrowDown", "ArrowUp"],
    [LINE, "ArrowRight", "ArrowLeft"],
  ]) {
    const rows = await page.rows(at);
    await page.plot(at).focus();
    for (const [key, want, i] of [
      ["Home", false, 0],
      [back, true, 0],
      ["Home", false, 0],
      [on, false, 1],
      ["End", false, rows.length - 1],
      ["End", false, rows.length - 1],
      [on, true, rows.length - 1],
      [back, false, rows.length - 2],
    ]) {
      await tab.keyboard.press(key);
      assert.equal(await keptOf(tab), `${key} ${want}`, `chart ${at}`);
      assert.equal((await page.answer()).words, rows[i].words);
    }
    await tab.keyboard.press("Escape");
    await keptOf(tab);
  }
  await page.close();
});
