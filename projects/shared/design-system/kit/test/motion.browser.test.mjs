// The motion layer: each move, its end, and the page of a reader who wants none.
// plotted.browser.test.mjs has the draws of the data.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import { openPage as open } from "./browser.mjs";
import { hostPage } from "./host.mjs";

const read = (file) =>
  readFileSync(new URL(`../pages/${file}`, import.meta.url), "utf8");
/** Opens a page at Quiet. At Plotted the moves are the same, and the data draws
    too. */
const openPage = (page, options) =>
  open(
    page.endsWith(".html")
      ? read(page).replace('data-motion="plotted"', 'data-motion="quiet"')
      : page,
    options,
  );
/** A page of the kit with no level: Still. */
const still = (file) => {
  const html = read(file);
  const plain = html.replace(/ data-motion="\w+"/, "");
  assert.notEqual(plain, html, file);
  return plain;
};

const ROW = ".row > details > summary";
/** The inputs of the reader. `twice` presses the control before the test. */
const INPUTS = {
  "a tab": { page: "console.html", target: '[role="tab"] >> nth=2' },
  "a segment": { page: "console.html", target: ".seg > button >> nth=1" },
  "a row that opens": { page: "console.html", target: `${ROW} >> nth=1` },
  "a row that closes": {
    page: "console.html",
    target: `${ROW} >> nth=1`,
    twice: true,
  },
  "a sort": { page: "report-charts.html", target: ".sort >> nth=0" },
  "an answer": {
    page: "decision.html",
    target: ".actionbar [data-option] >> nth=0",
  },
};
const STATES = [390, 1360].flatMap((width) =>
  ["light", "dark"].map((theme) => ({ width, theme })),
);

/** What the layer can leave on an element. */
const MARKS = ["data-slide", "data-fold", "data-wash", "style"];
const marks = (tab) =>
  tab.evaluate(
    (names) =>
      names.filter((name) => document.querySelector(`[${name}]`) !== null),
    MARKS,
  );
const settled = (tab) =>
  tab.waitForFunction(() => !document.getAnimations().length, null, {
    polling: 20,
  });

/** Opens the page of an input, ready for it. */
async function ready({ page, target, twice }, options, html = page) {
  const tab = await openPage(html, { motion: true, ...options });
  const control = tab.locator(target);
  if (twice) {
    await control.click();
    await settled(tab);
  }
  // Sort and Wash move only what is near the window.
  await control.scrollIntoViewIfNeeded();
  return { tab, control };
}

/** Clicks in the page, and returns what is there in the task of the click, and
    the animations that run before the next paint. `hold` stops them at a time,
    in ms, so a slow machine does not end them before the test looks. */
const clicked = (control, hold) =>
  control.evaluate(async (element, held) => {
    element.click();
    const now = {
      picked:
        element.getAttribute("aria-selected") ??
        element.getAttribute("aria-pressed"),
      sort: element.closest("th")?.getAttribute("aria-sort"),
      first: element.closest("table")?.tBodies[0].rows[1].cells[0].textContent,
      open: element.closest("details")?.open,
      fold: element.closest("details")?.dataset.fold,
      panel: document
        .getElementById(element.getAttribute("aria-controls"))
        ?.checkVisibility(),
    };
    // The microtasks of this task run, and no frame.
    for (let i = 0; i < 5; i++) await null;
    const moves = document.getAnimations().map((animation) => ({
      of: animation.effect.target.className || animation.effect.target.tagName,
      time: animation.effect.getComputedTiming().endTime,
      properties: [
        ...new Set(animation.effect.getKeyframes().flatMap(Object.keys)),
      ].filter(
        (key) =>
          !["offset", "computedOffset", "easing", "composite"].includes(key),
      ),
    }));
    if (held !== undefined)
      for (const animation of document.getAnimations()) {
        animation.pause();
        animation.currentTime = held;
      }
    return { now, moves };
  }, hold);

for (const [name, input] of Object.entries(INPUTS))
  test(`${name}: the end is the Still page, to the pixel`, async () => {
    for (const state of STATES) {
      const shots = [];
      for (const html of [still(input.page), input.page]) {
        const { tab, control } = await ready(input, state, html);
        await control.click();
        await settled(tab);
        assert.deepEqual(await marks(tab), []);
        shots.push(await tab.screenshot({ fullPage: true, caret: "initial" }));
        await tab.context().close();
      }
      assert.ok(shots[0].equals(shots[1]), `${state.width} px, ${state.theme}`);
    }
  });

test("a control has its new value in the task of the input", async () => {
  const want = {
    "a tab": { picked: "true", panel: true },
    "a segment": { picked: "true" },
    "a row that opens": { open: true, fold: "open" },
    "a row that closes": { open: true, fold: "close" },
    "a sort": { sort: "ascending", first: "Docs" },
    "an answer": { picked: "true" },
  };
  for (const [name, input] of Object.entries(INPUTS)) {
    const { tab, control } = await ready(input);
    const { now, moves } = await clicked(control);
    assert.ok(moves.length, `${name} moves`);
    for (const [key, value] of Object.entries(want[name]))
      assert.equal(now[key]?.trim?.() ?? now[key], value, `${name}: ${key}`);
    await tab.context().close();
  }
});

test("a move changes cheap properties only, in its time", async () => {
  const times = {
    "a tab": [200, 140],
    "a segment": [200],
    "a row that opens": [200, 200, 200],
    "a row that closes": [160, 160, 160],
    "a sort": [200, 200],
    "an answer": [200],
  };
  for (const [name, input] of Object.entries(INPUTS)) {
    const { tab, control } = await ready(input);
    const { moves } = await clicked(control);
    const cheap = ["transform", "opacity", "clipPath"];
    if (name.includes("row")) cheap.push("height");
    assert.deepEqual(
      moves
        .flatMap((move) => move.properties)
        .filter((p) => !cheap.includes(p)),
      [],
      name,
    );
    assert.deepEqual(
      moves.map((move) => move.time),
      times[name],
      name,
    );
    await tab.context().close();
  }
});

/** Keeps each mark of the layer and each new element from now on. */
const watch = (tab) =>
  tab.evaluate((names) => {
    globalThis.seen = [];
    new MutationObserver((records) => {
      for (const { attributeName, target, addedNodes } of records) {
        if (attributeName) seen.push(attributeName);
        // The table puts its own rows in a new order.
        for (const node of addedNodes)
          if (node.nodeType === 1 && node.tagName !== "TR")
            seen.push(`${node.tagName} in ${target.className}`);
      }
    }).observe(document.documentElement, {
      subtree: true,
      childList: true,
      attributeFilter: names,
    });
  }, MARKS);

test("the script sets no style and adds no element", async () => {
  for (const [name, input] of Object.entries(INPUTS)) {
    const { tab, control } = await ready(input);
    await watch(tab);
    await control.click();
    await settled(tab);
    const seen = await tab.evaluate(() => globalThis.seen);
    assert.deepEqual(
      seen.filter((mark) => !mark.startsWith("data-")),
      [],
      name,
    );
    assert.deepEqual(await marks(tab), [], name);
    await tab.context().close();
  }
});

/** The transform of a control under a real press. A transition that starts
    gives a matrix from its first moment, so no time of the test counts. */
async function pressOf(tab, control) {
  await control.scrollIntoViewIfNeeded();
  await control.hover();
  await tab.mouse.down();
  const transform = await control.evaluate(
    (element) => getComputedStyle(element).transform,
  );
  await tab.mouse.up();
  return transform;
}

test("without a level, and with reduced motion, nothing moves", async () => {
  for (const [name, input] of Object.entries(INPUTS))
    for (const [why, options, html] of [
      ["no level", {}, still(input.page)],
      ["reduced motion", { motion: false }],
    ]) {
      const { tab, control } = await ready(input, options, html);
      await watch(tab);
      assert.equal(await pressOf(tab, control), "none", `${name}, ${why}`);
      const { moves } = await clicked(control);
      assert.deepEqual(moves, [], `${name}, ${why}`);
      assert.deepEqual(await tab.evaluate(() => globalThis.seen), [], name);
      await tab.context().close();
    }
});

test("the setting of the reader counts while the page is open", async () => {
  const { tab, control } = await ready(INPUTS["a row that opens"], {
    stopped: true,
  });
  /** Changes the setting, and waits until the browser tells the page. */
  const set = async (reducedMotion) => {
    const told = tab.evaluate(
      () =>
        new Promise((done) =>
          matchMedia("(prefers-reduced-motion: reduce)").addEventListener(
            "change",
            () => done(),
            { once: true },
          ),
        ),
    );
    await tab.emulateMedia({ reducedMotion });
    await told;
  };
  await clicked(control, 50);
  assert.deepEqual(await marks(tab), ["data-fold"]);
  await set("reduce");
  assert.equal(await tab.evaluate(() => document.getAnimations().length), 0);
  assert.deepEqual(await marks(tab), []);
  assert.deepEqual((await clicked(control)).moves, []);
  assert.equal(await tab.locator("details[open]").count(), 0);
  // The words that changed in the meantime are not a change now.
  await watch(tab);
  await tab.evaluate(() => {
    for (const state of document.querySelectorAll(".state"))
      state.textContent = "Merged";
  });
  await set("no-preference");
  await tab
    .locator(".row .state")
    .first()
    .evaluate((element) => {
      element.append("");
    });
  assert.deepEqual(await tab.evaluate(() => globalThis.seen), []);
  assert.equal((await clicked(control)).moves.length, 3);
});

test("a level that does not exist is Still, and the console says so", async () => {
  for (const level of ["loud", ""]) {
    const tab = await openPage("<!doctype html><title>Empty</title>", {
      motion: true,
    });
    const errors = [];
    tab.on("console", (message) => errors.push(message.text()));
    await tab.setContent(
      read("console.html").replace(
        'data-motion="quiet"',
        `data-motion="${level}"`,
      ),
    );
    const item = tab.locator('[role="tab"]').nth(1);
    await item.waitFor();
    assert.equal(await pressOf(tab, item), "none", level);
    assert.equal(
      await pressOf(tab, tab.locator(`${ROW}:visible`).first()),
      "none",
      level,
    );
    const { moves } = await clicked(tab.locator('[role="tab"]').first());
    assert.deepEqual(moves, []);
    assert.deepEqual(errors, [
      `data-motion="${level}" is not one of: quiet, plotted`,
    ]);
  }
});

test("a page whose stylesheet has no tokens of motion is Still", async () => {
  const html = read("console.html").replace(/<link rel="stylesheet".*?>/, "");
  assert.doesNotMatch(html, /stylesheet/);
  const tab = await openPage(html, { motion: true });
  await watch(tab);
  const row = tab.locator("details").first();
  for (const open of [true, false, true, false]) {
    await row.locator("summary").click();
    assert.equal(await row.evaluate((element) => element.open), open);
  }
  assert.deepEqual(await tab.evaluate(() => globalThis.seen), []);
});

test("print ends each move", async () => {
  for (const name of ["a row that closes", "a tab"]) {
    const { tab, control } = await ready(INPUTS[name], { stopped: true });
    await clicked(control, 50);
    assert.equal((await marks(tab)).length, 1, name);
    const left = await tab.evaluate(() => {
      dispatchEvent(new Event("beforeprint"));
      return document.getAnimations().length;
    });
    assert.equal(left, 0, name);
    assert.deepEqual(await marks(tab), [], name);
    assert.equal(await tab.locator("details[open]").count(), 0);
  }
});

test("the watchdog ends a move that does not end", async () => {
  for (const [name, input] of Object.entries(INPUTS)) {
    // Only the test moves the timers of this page.
    const { tab, control } = await ready(input, { stopped: true });
    const { moves } = await clicked(control, 50);
    const count = () => tab.evaluate(() => document.getAnimations().length);
    await tab.clock.runFor(700);
    assert.equal(await count(), moves.length, `${name}: it still waits`);
    await tab.clock.runFor(100);
    assert.equal(await count(), 0, name);
    assert.deepEqual(await marks(tab), [], name);
    await tab.context().close();
  }
});

test("the watchdog ends a wash, and a word that goes leaves no mark", async () => {
  for (const [how, act, wait] of [
    ["paused", () => {}, true],
    ["hidden", (element) => (element.hidden = true)],
    ["out of the page", (element) => element.remove()],
  ]) {
    const tab = await openPage("console.html", { motion: true, stopped: true });
    // The first state of the page is the place of its age, which has no word.
    const row = tab.locator(".row .state").first();
    const state = await row.elementHandle();
    const washed = () => state.evaluate((e) => "wash" in e.dataset);
    await state.evaluate(async (element) => {
      element.textContent = "Merged";
      for (let i = 0; i < 9; i++) await null;
      for (const animation of element.getAnimations()) animation.pause();
    });
    assert.equal(await washed(), true, how);
    await state.evaluate(act);
    if (wait) {
      await tab.clock.runFor(1150);
      assert.equal(await washed(), true, `${how}: it still waits`);
    }
    await tab.clock.runFor(wait ? 100 : 1250);
    assert.equal(await washed(), false, how);
    assert.deepEqual(await marks(tab), [], how);
  }
});

test("a control that goes during its move leaves no mark", async () => {
  for (const name of ["a tab", "a row that opens", "a row that closes"])
    for (const act of [(e) => (e.hidden = true), (e) => e.remove()]) {
      const { tab, control } = await ready(INPUTS[name], { stopped: true });
      const own = await control.evaluateHandle(
        (element) => element.closest("details") ?? element,
      );
      const left = () =>
        own.evaluate((e) =>
          ["fold", "slide"].filter((key) => key in e.dataset),
        );
      await clicked(control, 50);
      assert.equal((await left()).length, 1, name);
      await own.evaluate(act);
      await tab.clock.runFor(900);
      assert.deepEqual(await left(), [], name);
      assert.deepEqual(await marks(tab), [], name);
      await tab.context().close();
    }
});

/** Runs in the page: the left end and the width of the rule of the pick. */
function ruleOf(list) {
  const item = document.querySelector(
    `${list} > :is([aria-selected="true"], [aria-pressed="true"])`,
  );
  const { a, e } = new DOMMatrix(getComputedStyle(item, "::after").transform);
  const left = item.getBoundingClientRect().left + item.clientLeft;
  return {
    name: item.firstChild.textContent.trim(),
    left: left + e,
    width: item.clientWidth * a,
  };
}
const near = (a, b, within, where) =>
  assert.ok(Math.abs(a - b) <= within, `${where}: ${a} and ${b}`);

test("the rule starts over the old item, and a second pick turns it", async () => {
  // In a wide window the row of the tabs does not scroll.
  for (const list of [".tabs", ".seg"]) {
    const tab = await openPage("console.html", {
      width: 1360,
      motion: true,
      stopped: true,
    });
    const item = (n) => tab.locator(`${list} > *`).nth(n);
    const rest = await tab.evaluate(ruleOf, list);
    await clicked(item(1), 0);
    const start = await tab.evaluate(ruleOf, list);
    // The old item has less weight now, so it is a little smaller.
    near(start.left, rest.left, 1.5, list);
    near(start.width, rest.width, 4, list);
    await tab.evaluate(() => {
      for (const animation of document.getAnimations())
        animation.currentTime = 40;
    });
    const half = await tab.evaluate(ruleOf, list);
    assert.ok(half.left > start.left + 10, "the rule is on its way");
    // The item under the rule still takes the press on its bottom edge.
    const under = await tab.evaluate(
      ([left, items]) => {
        const all = [...document.querySelectorAll(items)];
        const { bottom } = all[0].getBoundingClientRect();
        const hit = document.elementFromPoint(left, bottom - 2.5);
        const below = all.find((each) => {
          const box = each.getBoundingClientRect();
          return box.left <= left && left < box.right;
        });
        return hit === below && !hit.hasAttribute("data-slide");
      },
      [half.left + 1, `${list} > *`],
    );
    assert.ok(under, `${list}: the rule takes the press`);
    await clicked(item(3), 0);
    const turned = await tab.evaluate(ruleOf, list);
    near(turned.left, half.left, 3, `${list}, second pick`);
    near(turned.width, half.width, 4, `${list}, second pick`);
    assert.equal(await tab.locator("[data-slide]").count(), 1);
    await tab.evaluate(() =>
      document.getAnimations().forEach((animation) => animation.play()),
    );
    await settled(tab);
    const end = await tab.evaluate(ruleOf, list);
    const box = await item(3).boundingBox();
    near(end.left, box.x, 1, `${list}, end`);
    near(end.width, box.width, 2, `${list}, end`);
  }
});

test("a press on a row that moves turns it round from its height", async () => {
  const { tab, control } = await ready(INPUTS["a row that opens"], {
    stopped: true,
  });
  const row = tab.locator("details").nth(1);
  const height = () => row.evaluate((e) => e.getBoundingClientRect().height);
  const closed = await height();
  await clicked(control, 30);
  const half = await height();
  assert.ok(half > closed + 20);
  const { now } = await clicked(control, 0);
  assert.deepEqual([now.open, now.fold], [true, "close"]);
  near(await height(), half, 0.1, "the row goes on from its height");
  await tab.evaluate(() =>
    document.getAnimations().forEach((animation) => animation.play()),
  );
  await settled(tab);
  assert.equal(await row.getAttribute("open"), null);
  assert.equal(await height(), closed);
});

test("a press on a row that closes opens it again", async () => {
  const { tab, control } = await ready(INPUTS["a row that closes"], {
    stopped: true,
  });
  const row = tab.locator("details").nth(1);
  const height = () => row.evaluate((e) => e.getBoundingClientRect().height);
  const full = await height();
  await clicked(control, 30);
  const half = await height();
  assert.ok(half < full - 20);
  const { now } = await clicked(control, 0);
  assert.deepEqual([now.open, now.fold], [true, "open"]);
  near(await height(), half, 0.1, "the row goes on from its height");
  await tab.evaluate(() =>
    document.getAnimations().forEach((animation) => animation.play()),
  );
  await settled(tab);
  assert.equal(await row.evaluate((element) => element.open), true);
  assert.equal(await height(), full);
  assert.deepEqual(await marks(tab), []);
});

test("a row whose body grows ends its move at its full height", async () => {
  const { tab, control } = await ready(INPUTS["a row that opens"], {
    stopped: true,
  });
  const row = tab.locator("details").nth(1);
  // The move stands still, so only the new content can end it.
  await clicked(control, 50);
  await row.locator(".row-body").evaluate((body) => {
    const more = document.createElement("p");
    more.textContent = "A host fills the row late.";
    body.append(more);
  });
  await settled(tab);
  assert.deepEqual(await marks(tab), []);
  const parts = await row.evaluate((element) =>
    [element, ...element.children].map((e) => e.getBoundingClientRect().height),
  );
  near(parts[0], parts[1] + parts[2], 0.1, "the full height");
});

test("a row that goes down in a sort comes from above", async () => {
  const { tab, control } = await ready(INPUTS["a sort"]);
  const tops = () =>
    tab
      .locator("table[data-sort] tbody tr")
      .evaluateAll((rows) =>
        Object.fromEntries(
          rows.map((row) => [
            row.cells[0].textContent.trim(),
            row.getBoundingClientRect().top + scrollY,
          ]),
        ),
      );
  const start = await tops();
  await clicked(control, 50);
  const half = await tops();
  await tab.evaluate(() =>
    document.getAnimations().forEach((animation) => animation.finish()),
  );
  await settled(tab);
  const end = await tops();
  let moved = 0;
  for (const [name, top] of Object.entries(half)) {
    if (start[name] === end[name]) assert.equal(top, end[name], name);
    else {
      const [low, high] = [start[name], end[name]].sort((a, b) => a - b);
      assert.ok(top > low && top < high, `${name}: ${low}, ${top}, ${high}`);
      moved += 1;
    }
  }
  assert.equal(moved, 2);
});

/** A page with a list and a table of 2,000 rows each. A row has three states. */
const LONG = hostPage(
  `<h1>Long</h1><div class="table-wrap"><table class="table" data-sort>
    <thead><tr><th scope="col" class="num">Place</th></tr></thead><tbody>
    ${Array.from({ length: 2000 }, (_, i) => `<tr><td class="num">${i}</td></tr>`).join("")}
    </tbody></table></div><ul class="rows">
    ${`<li class="row"><details><summary>${'<span class="state" data-state="queued">Queued</span>'.repeat(3)}</summary></details></li>`.repeat(2000)}
  </ul>`,
).replace("<html ", '<html data-motion="quiet" ');

test("of 2,000 rows only the ones near the window move", async () => {
  const tab = await openPage(LONG, { motion: true });
  /** Changes the rows, and returns what moves before the next paint. */
  const near = (act) =>
    tab.evaluate(async (what) => {
      if (what === "sort") document.querySelector(".sort").click();
      else
        for (const state of document.querySelectorAll(".state"))
          state.textContent = "Running";
      for (let i = 0; i < 9; i++) await null;
      const moving = document.getAnimations();
      const targets = moving.map((animation) => animation.effect.target);
      const rows = [...document.querySelectorAll("tbody tr")];
      const { top } = rows[0].getBoundingClientRect();
      const far = rows[1200].getBoundingClientRect();
      for (const animation of moving) animation.finish();
      const seen = targets.map((e) => e.getBoundingClientRect().top);
      return {
        count: moving.length,
        far: targets.includes(rows[1200]),
        off: far.top - rows[1200].getBoundingClientRect().top,
        shift: top - rows[0].getBoundingClientRect().top,
        most: Math.max(...seen.map((y) => y / innerHeight)),
      };
    }, act);
  const sort = await near("sort");
  assert.ok(sort.count > 20 && sort.count <= 100, `${sort.count} rows`);
  assert.deepEqual([sort.far, sort.off], [false, 0]);
  assert.ok(sort.shift > 1000, "the first row comes from the far end");
  await settled(tab);

  assert.equal((await near("wash")).count, 0, "the list is far below");
  await settled(tab);
  await tab.evaluate(() => {
    for (const state of document.querySelectorAll(".state"))
      state.textContent = "Queued";
    document.querySelector(".rows").scrollIntoView();
  });
  await settled(tab);
  const wash = await near("wash");
  // Three states in each row: more than 100 of them are near the window.
  assert.equal(wash.count, 100);
  assert.ok(wash.most < 2, "within one window height below");
  assert.deepEqual(await marks(tab), []);
});

test("of two inputs in 50 ms the second one stands", async () => {
  /** Two clicks, 30 ms apart, and then the end of the moves. */
  async function two(page, first, second) {
    const tab = await openPage(page, { width: 1360, motion: true });
    await tab.evaluate(
      async ([one, other]) => {
        const at = ([selector, n]) => document.querySelectorAll(selector)[n];
        const target = at(other);
        target.scrollIntoView({ block: "center" });
        at(one).click();
        await new Promise((done) => setTimeout(done, 30));
        target.click();
      },
      [first, second],
    );
    await settled(tab);
    assert.deepEqual(await marks(tab), []);
    return tab;
  }
  const tabs = await two(
    "console.html",
    ['[role="tab"]', 1],
    ['[role="tab"]', 3],
  );
  assert.equal((await tabs.evaluate(ruleOf, ".tabs")).name, "Merged today");
  assert.deepEqual(
    await tabs
      .locator('[role="tabpanel"]:visible')
      .evaluateAll((all) => all.map((e) => e.id)),
    ["stage-merged"],
  );
  const seg = await two("console.html", [".seg > *", 1], [".seg > *", 2]);
  assert.equal((await seg.evaluate(ruleOf, ".seg")).name, "INTSEC");
  const row = await two("console.html", [ROW, 0], [ROW, 0]);
  assert.equal(await row.locator("details[open]").count(), 0);
  const sort = await two("report-charts.html", [".sort", 0], [".sort", 1]);
  assert.deepEqual(
    await sort
      .locator("table[data-sort] tbody th")
      .evaluateAll((all) => all.map((e) => e.textContent.trim())),
    ["Deps", "Fix", "Feature", "Docs", "Infra", "Test"],
  );
  const answer = await two(
    "decision.html",
    [".actionbar [data-option]", 0],
    [".actionbar [data-option]", 1],
  );
  assert.match(
    await answer.locator(".actionbar .readout").textContent(),
    /: B, One-machine/,
  );
});

test("a control gives 3% under the finger, and its edge takes the press", async () => {
  for (const [page, target] of [
    ["console.html", ROW],
    ["console.html", ".tabs > [role=tab] >> nth=1"],
    ["console.html", ".seg > button >> nth=1"],
    ["report-charts.html", ".sort >> nth=0"],
    ["report-charts.html", ".sort >> nth=1"],
    ["decision.html", ".actionbar [data-option] >> nth=1"],
  ]) {
    const tab = await openPage(page, { width: 1360, motion: true });
    const control = tab.locator(target).first();
    await control.scrollIntoViewIfNeeded();
    const box = await control.boundingBox();
    await control.evaluate((element) => {
      globalThis.clicks = 0;
      element.addEventListener("click", () => (clicks += 1));
    });
    await tab.mouse.move(box.x + 1, box.y + box.height / 2);
    await tab.mouse.down();
    await settled(tab);
    const small = await control.boundingBox();
    near(small.width, box.width * 0.97, 0.1, target);
    await tab.mouse.up();
    assert.equal(await tab.evaluate(() => globalThis.clicks), 1, target);
    await settled(tab);
    near((await control.boundingBox()).height, box.height, 0.01, target);
  }
});

test("a press on the edge of a button is a click, and not outside it", async () => {
  const tab = await openPage("decision.html", { width: 1360, motion: true });
  const buttons = tab.locator(".actionbar [data-option]");
  // The first button is the chosen one, with a border of 2 px.
  await buttons.first().click();
  for (const [n, border] of ["2px", "1px"].entries()) {
    const button = buttons.nth(n);
    await button.scrollIntoViewIfNeeded();
    await tab.mouse.move(0, 0);
    await settled(tab);
    await button.evaluate((element) => {
      globalThis.clicks = 0;
      // The page does not take the answer, so the button keeps its border.
      element.addEventListener(
        "click",
        (event) => {
          event.stopImmediatePropagation();
          clicks += 1;
        },
        { capture: true },
      );
    });
    assert.equal(
      await button.evaluate((e) => getComputedStyle(e).borderTopWidth),
      border,
    );
    const { x, y, width, height } = await button.boundingBox();
    const middle = [x + width / 2, y + height / 2];
    let want = 0;
    for (const [px, py, ox, oy] of [
      [x + 0.5, middle[1], -2, 0],
      [x + width - 0.5, middle[1], 2, 0],
      [middle[0], y + 0.5, 0, -2],
      [middle[0], y + height - 0.5, 0, 2],
    ]) {
      await tab.mouse.move(px, py);
      await tab.mouse.down();
      await settled(tab);
      const outside = await button.evaluate(
        (element, [left, top]) =>
          element.contains(document.elementFromPoint(left, top)),
        [px + ox, py + oy],
      );
      assert.equal(outside, false, `${border}: 1.5 px outside`);
      await tab.mouse.up();
      want += 1;
      assert.equal(
        await tab.evaluate(() => globalThis.clicks),
        want,
        `${border}: ${[ox, oy]}`,
      );
      await settled(tab);
    }
  }
});

test("a disabled control does not get smaller and has no press area", async () => {
  const tab = await openPage("decision.html", { width: 1360, motion: true });
  const button = tab.locator(".actionbar [data-option]").nth(1);
  await button.evaluate((element) => (element.disabled = true));
  await button.scrollIntoViewIfNeeded();
  const { x, y, width, height } = await button.boundingBox();
  await tab.mouse.move(x + width / 2, y + height / 2);
  await tab.mouse.down();
  const look = await button.evaluate((element) => [
    element.matches(":active"),
    getComputedStyle(element).transform,
    getComputedStyle(element, "::after").content,
  ]);
  assert.deepEqual(look, [true, "none", "none"]);
  await tab.mouse.up();
});

test("a link in a summary gets its click, and the row does not turn", async () => {
  const tab = await openPage("console.html", { width: 1360, motion: true });
  const summary = tab.locator(ROW).nth(1);
  await summary.evaluate((element) => {
    const link = document.createElement("a");
    link.href = "#there";
    link.textContent = "GRIM-212";
    element.querySelector(".row-id").replaceChildren(link);
    globalThis.clicks = 0;
    link.addEventListener("click", () => (clicks += 1));
  });
  const { x, y, width, height } = await summary.locator("a").boundingBox();
  // The middle, and the end that a smaller row would take from the pointer.
  for (const [n, left] of [x + width / 2, x + 1.5].entries()) {
    await tab.mouse.move(left, y + height / 2);
    await tab.mouse.down();
    await settled(tab);
    await tab.mouse.up();
    assert.equal(await tab.evaluate(() => globalThis.clicks), n + 1);
  }
  assert.equal(await tab.locator("details[open]").count(), 0);

  // The press area of a row lies under its words.
  const title = summary.locator(".row-title");
  const box = await title.boundingBox();
  await tab.mouse.move(box.x + 30, box.y + box.height / 2);
  await tab.mouse.down();
  await settled(tab);
  const on = await tab.evaluate(
    ([left, top]) => document.elementFromPoint(left, top).className,
    [box.x + 30, box.y + box.height / 2],
  );
  assert.equal(on, "row-title");
  await tab.mouse.up();
  assert.equal(await tab.locator("details[open]").count(), 1);
});

const PART = (load) =>
  hostPage(
    `<h1>Floor</h1><section class="section" data-part="numbers" data-fresh="PT15M" ${load}>
      <div class="section-head"><h2>Numbers</h2></div>
      <div class="section-body"><dl class="stats">
        <div class="stat lead"><dt>Merged</dt><dd class="value">0</dd></div>
        <div class="stat"><dt>Wait</dt><dd class="value">4 min</dd></div>
      </dl></div></section>`,
  ).replace("<html ", '<html data-motion="quiet" ');
/** Runs in the page: writes a value and attributes in one task, as a host
    does. Returns the elements that wash before the next paint. */
async function write([value, attributes]) {
  const part = document.querySelector("[data-part]");
  if (value !== null) part.querySelector(".value").textContent = value;
  for (const [name, text] of Object.entries(attributes ?? {}))
    if (text === null) part.removeAttribute(name);
    else part.setAttribute(name, text);
  for (let i = 0; i < 9; i++) await null;
  const washes = document.getAnimations().map((animation) => {
    const { target } = animation.effect;
    const [first] = animation.effect.getKeyframes();
    animation.finish();
    return [target.className, "backgroundColor" in first];
  });
  await new Promise((done) => setTimeout(done));
  return washes;
}

test("a value that changes washes, and the first data does not", async () => {
  const tab = await openPage(PART('data-load="loading"'), { motion: true });
  const at = (minutes) => ({
    "data-at": new Date(
      Date.parse("2026-12-22T12:00Z") - minutes * 60_000,
    ).toISOString(),
  });
  const value = [["value", true]];
  const late = [["state load", true]];
  for (const [what, args, want] of [
    ["the first data", ["31", { "data-load": null, ...at(1) }], []],
    ["another number", ["32"], value],
    ["the same number with spaces", ["\n  32 "], []],
    ["no words", ["  "], []],
    ["the first words of an empty place", ["32"], []],
    ["the same number", ["32"], []],
    ["a part that loads", [null, { "data-load": "loading" }], []],
    ["a value that comes before its state", ["33"], []],
    ["other data after a load", [null, { "data-load": null }], value],
    ["a part that gets late", [null, at(16)], late],
    ["an age that grows", [null, at(17)], []],
    ["a part that did not load", [null, { "data-load": "failed" }], []],
    ["late data after a failure", [null, { "data-load": null }], []],
  ])
    assert.deepEqual(await tab.evaluate(write, args), want, what);
  assert.deepEqual(await marks(tab), []);

  // The ground of the state place covers the line of the section head.
  await tab.evaluate(write, [null, at(1)]);
  const place = tab.locator(".section-head > .load");
  const look = await tab.evaluate(async (time) => {
    const part = document.querySelector("[data-part]");
    part.setAttribute("data-at", time);
    for (let i = 0; i < 9; i++) await null;
    const load = document.querySelector(".section-head > .load");
    const { backgroundClip, paddingLeft } = getComputedStyle(load);
    const { left, width } = load.getBoundingClientRect();
    return {
      on: "wash" in load.dataset,
      backgroundClip,
      paddingLeft,
      left,
      width,
    };
  }, at(16)["data-at"]);
  await settled(tab);
  const rest = await place.evaluate((element) => {
    const { left, width } = element.getBoundingClientRect();
    return { left, width };
  });
  assert.deepEqual(look, {
    on: true,
    backgroundClip: "border-box",
    paddingLeft: "8px",
    ...rest,
  });

  // A page that starts with its data washes nothing at the start.
  const full = await openPage(PART(""), { motion: true });
  assert.deepEqual(await full.evaluate(write, [null]), []);
  assert.deepEqual(await full.evaluate(write, ["5"]), value);
});

test("the age of the page does not wash when it grows", async () => {
  const tab = await openPage(
    hostPage(
      `<h1>Floor</h1><p>As of <time datetime="2026-12-20T08:00Z" data-fresh="P7D">20 Dec</time></p>`,
    ).replace("<html ", '<html data-motion="quiet" '),
    { motion: true, stopped: true },
  );
  const age = tab.locator("time + .state");
  assert.equal(await age.textContent(), "2 days old");
  await watch(tab);
  for (const [days, words] of [
    [1, "3 days old"],
    [6, "9 days old"],
  ]) {
    await tab.clock.fastForward(days * 24 * 60 * 60_000);
    assert.equal(await age.textContent(), words);
  }
  assert.deepEqual(await tab.evaluate(() => globalThis.seen), []);
});

test("a state and a readout wash, and a hidden word does not", async () => {
  const tab = await openPage("console.html", { motion: true });
  /** Writes words, or clicks when there are none, in one task. */
  const washes = (selector, text) =>
    tab.locator(selector).evaluate(async (element, words) => {
      if (words) element.textContent = words;
      else element.click();
      for (let i = 0; i < 5; i++) await null;
      return document
        .getAnimations()
        .filter((a) => "backgroundColor" in a.effect.getKeyframes()[0])
        .map((a) => a.effect.target.className);
    }, text);
  const state = (stage) => `${stage} .state >> nth=0`;
  assert.deepEqual(await washes(state("#stage-running"), "Merged"), []);
  assert.deepEqual(await washes(state("#stage-queue"), "Running"), ["state"]);
  await settled(tab);
  // The facts of a row hold an age, so a host writes them each minute.
  assert.deepEqual(await washes(".row-facts >> nth=0", "waits 4 h"), []);
  // The first words of the readout, and then the same words for two rows.
  assert.deepEqual(await washes('.seg > [value="HOME"]'), []);
  assert.deepEqual(await washes('.seg > [value="GRIM"]'), []);
  assert.deepEqual(await washes(".toggle > input"), ["readout"]);
});

test("the words have 4.5:1 or more on the tint of Wash", async () => {
  const css = readFileSync(process.env.BUILT_CSS, "utf8");
  const names = [...css.matchAll(/\[data-colourway="(\w+)"\] \{/g)];
  assert.ok(names.length);
  for (const [theme, name] of ["light", "dark"].flatMap((each) =>
    ["", ...names.map((match) => match[1])].map((name) => [each, name]),
  )) {
    const tab = await openPage(PART(""), { theme });
    const ratios = await tab.evaluate((colourway) => {
      document.documentElement.dataset.colourway = colourway;
      const context = document.createElement("canvas").getContext("2d");
      const probe = document.createElement("i");
      document.body.append(probe);
      const light = (role) => {
        probe.setAttribute("style", `color: var(--${role})`);
        context.fillStyle = getComputedStyle(probe).color;
        context.fillRect(0, 0, 1, 1);
        const [r, g, b] = [...context.getImageData(0, 0, 1, 1).data].map((v) =>
          v / 255 <= 0.04045
            ? v / 255 / 12.92
            : ((v / 255 + 0.055) / 1.055) ** 2.4,
        );
        return 0.2126 * r + 0.7152 * g + 0.0722 * b + 0.05;
      };
      return ["ink", "ink2"].map((role) => {
        const [a, b] = [light(role), light("tint-focal")];
        return Math.max(a, b) / Math.min(a, b);
      });
    }, name);
    for (const ratio of ratios)
      assert.ok(ratio >= 4.5, `${theme} ${name}: ${ratios}`);
    await tab.context().close();
  }
});
