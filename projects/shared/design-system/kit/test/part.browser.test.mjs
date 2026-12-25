// The data states of a part and the age of a page, in a browser at a set time.
import assert from "node:assert/strict";
import { test } from "node:test";
import { faultsOf, NOW, openPage } from "./browser.mjs";
import { board, figure, floor, hostPage, KIT_JS, writeData } from "./host.mjs";

const PAGE = "report-states.html";
const WIDTHS = [390, 1360];
/** The time that is `ms` before the set time. */
const ago = (ms) => new Date(Date.parse(NOW) - ms).toISOString();
const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;

/** Opens a page and keeps each error of its console and its script. */
async function open(page, options) {
  const tab = await openPage("<!doctype html><title>Empty</title>", options);
  const errors = [];
  tab.on("console", (message) => errors.push(message.text()));
  tab.on("pageerror", (error) => errors.push(String(error)));
  await tab.setContent(page);
  if (page.includes("kit.js"))
    await tab.waitForFunction(() => globalThis.Kit, null, { polling: 20 });
  await tab.evaluate(async () => {
    await document.fonts.ready;
    globalThis.sent = [];
    for (const type of ["kit:state", "kit:retry"])
      document.addEventListener(type, ({ target, detail }) =>
        sent.push([type, target.dataset.part, detail]),
      );
  });
  return { tab, errors };
}

/** Sets attributes of a part in one task. `null` takes one away. */
const set = (tab, name, attributes) =>
  tab.evaluate(
    ([part, all]) => {
      const box = document.querySelector(`[data-part="${part}"]`);
      for (const [key, value] of Object.entries(all))
        if (value === null) box.removeAttribute(key);
        else box.setAttribute(key, value);
    },
    [name, attributes],
  );

/** What the reader and assistive technology get from one part. */
const stateOf = (tab, name) =>
  tab.evaluate((part) => {
    const box = document.querySelector(`[data-part="${part}"]`);
    const places = document.querySelectorAll(
      `[data-part="${part}"] .state.load`,
    );
    const place = places[0];
    const shown = (selector) =>
      [...box.querySelectorAll(selector)]
        .filter((e) => e.checkVisibility({ visibilityProperty: true }))
        .map((e) => e.textContent.replace(/\s+/g, " ").trim());
    const mark = getComputedStyle(place, "::before");
    const probe = document.createElement("i");
    const colour = (role) => {
      probe.style.color = `var(--${role})`;
      return getComputedStyle(probe).color;
    };
    document.body.append(probe);
    const tone = ["ink", "warn", "bad"].find(
      (role) => colour(role) === mark.backgroundColor,
    );
    probe.remove();
    const marks = ["queued", "blocked", "failed"].filter(
      (name) =>
        mark.maskImage ===
        getComputedStyle(place).getPropertyValue(`--mark-${name}`).trim(),
    );
    return {
      places: places.length,
      state: place.dataset.state,
      words: place.firstChild?.textContent ?? "",
      spoken: place.textContent,
      role: place.getAttribute("role"),
      live: place.getAttribute("aria-live"),
      mark: mark.content === "none" ? null : `${marks.join()} ${tone}`,
      busy: box.getAttribute("aria-busy"),
      texts: shown(".claim, .row-title, .why, .fail > p, .fail > .btn"),
      lines: shown(".series-line").length,
      baseline: shown(".baseline").length,
      frame: box.querySelector(".chart-plot")?.offsetHeight,
      rows: [...box.querySelectorAll(".row")]
        .filter((e) => e.checkVisibility())
        .map((e) => e.offsetHeight),
    };
  }, name);

const CLAIM =
  "Slots in use rose from 14 at five in the morning to 22 at nine, and 8 of the 30 slots are still free";
const TITLES = [
  "Healer: retry a dead session",
  "Cache: drop old entries",
  "Queue: show why a PR left",
];

test("a line chart and a list show each state: words, mark and body", async () => {
  for (const width of WIDTHS) {
    const { tab, errors } = await open(floor(), { width, stopped: true });
    const both = async () => [
      await stateOf(tab, "trend"),
      await stateOf(tab, "work"),
    ];
    const check = (seen, want) => {
      for (const [key, value] of Object.entries(want))
        assert.deepEqual(seen[key], value, `${width} px, ${key}`);
    };
    const place = { places: 1, role: "status" };
    await tab.clock.runFor(400);
    let [chart, list] = await both();
    const loading = {
      ...place,
      state: "loading",
      words: "Loading",
      mark: "queued ink",
      busy: "true",
      texts: [],
    };
    check(chart, { ...loading, lines: 0, baseline: 1 });
    check(list, loading);
    const { frame } = chart;
    const { rows } = list;
    assert.equal(frame, (width === 390 ? 230 : 290) + 36);
    assert.equal(rows.length, 3);

    await tab.evaluate(writeData, { at: ago(42 * MINUTE) });
    [chart, list] = await both();
    const late = {
      ...place,
      state: "late",
      words: "42 min old",
      spoken: "42 min old, last update 11:18",
      mark: "blocked warn",
      busy: null,
    };
    check(chart, { ...late, lines: 1, frame, texts: [CLAIM] });
    check(list, { ...late, texts: TITLES, rows });

    for (const name of ["trend", "work"])
      await set(tab, name, { "data-load": "empty" });
    [chart, list] = await both();
    const empty = { ...place, state: undefined, spoken: "", mark: null };
    check(chart, {
      ...empty,
      busy: null,
      texts: ["No slot was in use between 05:00 and 09:00."],
      lines: 0,
      baseline: 0,
      frame,
    });
    check(list, { ...empty, texts: ["No item is in work."], rows: [] });

    for (const name of ["trend", "work"])
      await set(tab, name, {
        "data-load": "failed",
        "data-cause": "timeout",
        "data-retry": "",
      });
    [chart, list] = await both();
    const failed = {
      ...place,
      state: "failed",
      words: "Did not load",
      mark: "failed bad",
      busy: null,
      texts: ["The source did not answer in time.", "Try again"],
    };
    check(chart, { ...failed, lines: 0, baseline: 0, frame });
    check(list, { ...failed, rows: [] });
    // The sentence and the button of a chart stand in its frame.
    assert.ok(
      await tab.evaluate(() => {
        const frame = document
          .querySelector(".chart-plot")
          .getBoundingClientRect();
        return [...document.querySelectorAll(".chart .fail > *")].every((e) => {
          const box = e.getBoundingClientRect();
          return box.top > frame.top + 8 && box.bottom < frame.bottom - 8;
        });
      }),
    );
    assert.deepEqual(errors, []);
    await tab.context().close();
  }
});

test("the word Loading comes after 400 ms, and a shorter load has none", async () => {
  const { tab } = await open(floor(), { stopped: true });
  const words = async () => (await stateOf(tab, "trend")).spoken;
  await tab.clock.runFor(399);
  assert.equal(await words(), "");
  await tab.clock.runFor(1);
  assert.equal(await words(), "Loading");
  // A change that is no new load starts no new wait.
  await set(tab, "trend", { "data-at": NOW });
  assert.equal(await words(), "Loading");

  await tab.evaluate(writeData, { at: NOW });
  await set(tab, "trend", { "data-load": "loading" });
  await tab.clock.runFor(300);
  await set(tab, "trend", { "data-load": null });
  await tab.clock.runFor(2000);
  assert.equal(await words(), "");
});

/** Runs in the page: the box of each element that has a place of its own. */
function boxesOf() {
  const boxes = {};
  const seen = document.querySelectorAll(
    ".section-head, h2, .head-fact, .stat, dt, .claim, .source, .rows, .row, .foot, .foot p",
  );
  seen.forEach((e, i) => {
    const { left, top, width, height } = e.getBoundingClientRect();
    boxes[`${i} ${e.className || e.tagName}`] = [left, top, width, height].map(
      (n) => Math.round(n * 10) / 10,
    );
  });
  return boxes;
}

test("from the first paint to the data, nothing moves", async () => {
  const watchShifts = () => {
    globalThis.shifts = [];
    new PerformanceObserver((list) =>
      shifts.push(
        ...list
          .getEntries()
          .flatMap(({ sources }) =>
            sources.map(({ node }) => node?.className ?? node?.data ?? "gone"),
          ),
      ),
    ).observe({ type: "layout-shift" });
  };
  // Some frames, so the browser reports what the last change moved.
  const settle = (tab) =>
    tab.evaluate(async () => {
      for (const _ of [1, 2, 3]) await new Promise(requestAnimationFrame);
      return globalThis.shifts;
    });
  const parts = `${figure()}<section class="section" data-part="work" data-fresh="PT15M" data-load="loading">
    <div class="section-head"><h2>Work</h2><span class="head-fact">now</span></div>
    <div class="section-body"><ul class="rows">${'<li class="row"></li>'.repeat(3)}</ul></div>
    </section><p class="after">What stands under the list</p>`;
  for (const width of WIDTHS) {
    // The first paint comes before the script.
    const tab = await openPage(hostPage(parts, ""), { width });
    // A font that comes after the first paint moves the letters of a line, and
    // not the line. Each page of the kit has that, so the watch starts here.
    await settle(tab);
    await tab.evaluate(watchShifts);
    const under = () =>
      tab.evaluate(() =>
        [...document.querySelectorAll(".source, .section-head, .row, .after")]
          .map((e) => e.getBoundingClientRect())
          .map(({ left, top, width: w, height }) => [left, top, w, height]),
      );
    const first = await under();
    const same = async (moment) => {
      assert.deepEqual(await settle(tab), [], `${width} px: ${moment}`);
      const now = await under();
      first.forEach((box, i) =>
        box.forEach((n, k) =>
          assert.ok(
            Math.abs(n - now[i][k]) < 0.1,
            `${width} px, ${moment}: box ${i} was ${box} and is ${now[i]}`,
          ),
        ),
      );
    };
    await tab.addScriptTag({ url: KIT_JS });
    await tab.locator(".chart .baseline").waitFor({ state: "attached" });
    await same("the script");
    await tab.locator('.source .load[data-state="loading"]').waitFor();
    await same("the word Loading");
    await tab.evaluate(writeData, { at: NOW });
    assert.equal(await tab.locator(".series-line").count(), 1);
    const lines = await tab
      .locator(".claim")
      .evaluate(
        (e) => e.offsetHeight / parseFloat(getComputedStyle(e).lineHeight),
      );
    assert.equal(Math.round(lines), 2);
    await same("the data");
    for (const name of ["trend", "work"])
      await set(tab, name, { "data-at": ago(42 * MINUTE) });
    await tab.locator('.source .load[data-state="late"]').waitFor();
    await same("the age");
    // A planted move, so an empty list means that nothing moved.
    await tab.evaluate(() =>
      document.querySelector(".source").append(" more".repeat(90)),
    );
    assert.ok((await settle(tab)).length, "the browser reports a shift");
    await tab.context().close();
  }
});

test("the script and each state leave a section with stats where it is", async () => {
  for (const width of WIDTHS) {
    const { tab } = await open(floor(undefined, ""), { width });
    const first = await tab.evaluate(boxesOf);
    await tab.addScriptTag({ url: KIT_JS });
    await tab
      .locator('.section-head > .load[data-state="loading"]')
      .first()
      .waitFor();
    assert.deepEqual(await tab.evaluate(boxesOf), first);
    await set(tab, "numbers", { "data-load": "failed", "data-retry": "" });
    assert.deepEqual(await tab.evaluate(boxesOf), first);
    await tab.context().close();
  }
});

test("the state place has room for its longest words in each container", async () => {
  const bare = figure().replace(/<p class="source">.*<\/p>/, "");
  const plain = board()
    .replace(/<p class="readout".*<\/p>/, "")
    .replace('data-part="stages"', 'data-part="plain"');
  const body = `<section class="section"><div class="section-head"><h2>A heading of many words</h2><span class="head-fact">a fact</span></div>
    <div class="section-body" data-part="body" data-load="loading"><p>Words</p></div></section>`;
  for (const width of WIDTHS)
    for (const parts of [
      floor(),
      hostPage(
        `<section class="section"><div class="section-body">${board()}</div></section>${body}`,
      ),
      hostPage(`<div class="section-body">${bare}</div>`),
      hostPage(`<div class="section-body">${plain}</div>`),
      hostPage(
        `<div class="section-body"><div class="grid two">${figure()}${figure()}</div></div>`,
      ),
    ]) {
      const { tab, errors } = await open(parts, { width });
      // Each part fails 12 times.
      await tab.evaluate(async () => {
        for (let i = 0; i < 12; i++)
          for (const load of ["loading", "failed"]) {
            for (const e of document.querySelectorAll("[data-part]"))
              e.dataset.load = load;
            await null;
          }
      });
      const faults = await tab.evaluate(() => {
        const lines = [];
        const places = [...document.querySelectorAll(".state.load")];
        if (places.length !== document.querySelectorAll("[data-part]").length)
          lines.push(`${places.length} places`);
        for (const place of places) {
          if (place.textContent !== "Did not load, 12 tries")
            lines.push(place.textContent);
          const a = place.getBoundingClientRect();
          if (a.left < 0 || a.right > innerWidth) lines.push("out of the page");
          const walk = document.createTreeWalker(document.body, 4);
          while (walk.nextNode()) {
            const { data, parentElement } = walk.currentNode;
            if (!data.trim() || place.contains(parentElement)) continue;
            if (!parentElement.checkVisibility({ visibilityProperty: true }))
              continue;
            if (parentElement.closest("caption, thead")) continue;
            const range = new Range();
            range.selectNodeContents(walk.currentNode);
            for (const b of range.getClientRects())
              if (
                a.left < b.right &&
                b.left < a.right &&
                a.top + 2 < b.bottom &&
                b.top + 2 < a.bottom
              )
                lines.push(`over "${data.trim()}"`);
          }
        }
        return lines;
      });
      assert.deepEqual(faults, [], `${width} px`);
      assert.deepEqual(errors, []);
      await tab.context().close();
    }
});

test("a part gets late when the clock says so, and its age is told once", async () => {
  const { tab } = await open(floor(), { stopped: true });
  await tab.evaluate(writeData, { at: NOW });
  const seen = () => stateOf(tab, "trend");
  await tab.clock.runFor(15 * MINUTE);
  assert.equal((await seen()).spoken, "", "15 min is not over PT15M");
  await tab.evaluate(() => (sent.length = 0));
  await tab.clock.runFor(MINUTE);
  const late = await seen();
  assert.deepEqual(
    [late.state, late.words, late.live],
    ["late", "16 min old", "polite"],
  );
  const sent = await tab.evaluate(() => globalThis.sent);
  assert.deepEqual(
    sent.find(([, part]) => part === "trend"),
    ["kit:state", "trend", { from: "fresh", to: "late" }],
  );
  await tab.clock.runFor(MINUTE);
  const older = await seen();
  assert.deepEqual([older.words, older.live], ["17 min old", "off"]);
  assert.equal((await tab.evaluate(() => globalThis.sent)).length, sent.length);
});

test("each age word shows at the state place", async () => {
  const { tab } = await open(floor(""), {});
  for (const [ms, words] of [
    [20 * MINUTE, "20 min old"],
    [3 * HOUR, "3 h old"],
    [12 * DAY, "12 days old"],
    [160 * DAY, "5 months old"],
    [1100 * DAY, "3 years old"],
  ]) {
    await set(tab, "trend", { "data-at": ago(ms) });
    assert.equal((await stateOf(tab, "trend")).words, words);
  }
  await set(tab, "trend", { "data-at": ago(30_000), "data-fresh": "PT0M" });
  assert.equal((await stateOf(tab, "trend")).words, "<1 min old");
});

test("each cause has its sentence, and a code of the host never shows", async () => {
  const { tab, errors } = await open(floor());
  const sentence = async (cause) => {
    await set(tab, "work", { "data-load": "failed", "data-cause": cause });
    return (await stateOf(tab, "work")).texts.join();
  };
  for (const [cause, words] of [
    ["offline", "This device is offline."],
    ["timeout", "The source did not answer in time."],
    ["access", "You do not have access to this data."],
    ["missing", "The source does not have this data."],
    ["source", "The source has a fault."],
    [null, "The cause is not known."],
  ])
    assert.equal(await sentence(cause), words);
  assert.deepEqual(errors, []);
  assert.equal(await sentence("502"), "The cause is not known.");
  assert.equal(errors.length, 1, errors.join("\n"));
  assert.match(
    errors[0],
    /data-cause="502".*offline, timeout, access, missing, source/,
  );
  assert.doesNotMatch(await tab.locator("body").innerText(), /502/);
});

test("Try again has the name of its part, sends one event and moves the focus", async () => {
  const { tab, errors } = await open(floor('data-load="failed" data-retry'), {
    stopped: true,
  });
  const names = await tab
    .getByRole("button")
    .evaluateAll((all) => all.map((e) => e.ariaLabel));
  assert.deepEqual(names, [
    "Try again: By the numbers",
    "Try again: Slots in use, by hour",
    "Try again: Work",
  ]);
  // The host loads, and the data does not come. Then it fails at once.
  await tab.evaluate(() =>
    document.addEventListener("kit:retry", ({ target }) => {
      target.dataset.load = "loading";
      if (sent.length > 3) target.dataset.load = "failed";
    }),
  );
  await tab.getByRole("button", { name: "Try again: Slots" }).click();
  const focus = () => tab.evaluate(() => document.activeElement.dataset.part);
  assert.equal(await focus(), "trend");
  assert.deepEqual(await tab.evaluate(() => sent), [
    ["kit:retry", "trend", null],
    ["kit:state", "trend", { from: "failed", to: "loading" }],
  ]);
  assert.equal(await tab.getByRole("button").count(), 2);
  await set(tab, "trend", { "data-load": "failed" });
  assert.equal((await stateOf(tab, "trend")).words, "Did not load, 2 tries");
  await tab.getByRole("button", { name: "Try again: Slots" }).click();
  assert.equal((await stateOf(tab, "trend")).words, "Did not load, 3 tries");
  assert.equal(await focus(), "trend");

  // Data between two failures starts the count again.
  await set(tab, "trend", { "data-load": null });
  await set(tab, "trend", { "data-load": "failed", "data-retry": null });
  const seen = await stateOf(tab, "trend");
  assert.equal(seen.words, "Did not load");
  assert.deepEqual(seen.texts, ["The cause is not known."]);
  await tab.emulateMedia({ media: "print" });
  assert.equal(await tab.getByRole("button").count(), 0, "no button on paper");
  // The figure has no row of this page, so its table has a fault for a moment.
  assert.ok(errors.length <= 1, errors.join("\n"));
});

test("a chart follows its table and the state of its part", async () => {
  const { tab, errors } = await open(floor());
  const line = () =>
    tab.evaluate(
      () => document.querySelector(".series-line")?.getAttribute("d") ?? null,
    );
  assert.equal(await line(), null);
  assert.deepEqual(errors, []);
  await tab.evaluate(writeData, { at: NOW });
  const drawn = await line();
  assert.ok(drawn);
  assert.deepEqual(errors, []);

  await tab.evaluate(
    () => (document.querySelector("tbody td").firstChild.data = "21"),
  );
  assert.notEqual(await line(), drawn);
  // The section around the figure is a part too: its state counts.
  await tab.evaluate(() => {
    for (const cell of document.querySelectorAll("tbody td"))
      cell.textContent = "none";
  });
  assert.equal(errors.length, 1);
  assert.match(errors[0], /Slots in use, by hour.*no number/);
  assert.ok(await tab.locator("table").isVisible());
  assert.equal(await tab.locator(".chart").count(), 0);
  await set(tab, "trend", { "data-load": "empty" });
  assert.equal(await tab.locator(".chart .baseline").count(), 1);
  assert.equal(errors.length, 1);
});

test("a board keeps its filter, and counts no row of an empty part", async () => {
  const { tab, errors } = await open(
    hostPage(
      `<section class="section"><div class="section-body">${board()}</div></section>`,
    ),
  );
  const counts = () => tab.locator(".count").allTextContents();
  // A filter in a part that loads has no row to ask.
  await tab.getByRole("textbox").fill("cache");
  const loading = await stateOf(tab, "stages");
  assert.equal(loading.rows.length, 3);
  await tab.evaluate(writeData, { at: NOW });
  assert.deepEqual((await stateOf(tab, "stages")).texts, [TITLES[1]]);
  assert.deepEqual(await counts(), ["1 of 3", "1 of 3"]);
  await tab.getByRole("textbox").fill("nothing");
  assert.equal(await tab.locator(".empty:visible").count(), 1);
  await set(tab, "stages", { "data-load": "empty" });
  assert.equal(await tab.locator(".empty:visible").count(), 0);
  assert.ok(await tab.getByRole("textbox").isVisible());
  await tab.getByRole("textbox").fill("");
  assert.deepEqual(await counts(), ["0", "0"]);
  assert.deepEqual((await stateOf(tab, "stages")).texts, [
    "No item is in work.",
  ]);
  assert.deepEqual(errors, []);
});

test("a value that the kit cannot read gives one error with the forms", async () => {
  const page =
    hostPage(`<p><time datetime="22 Dec" data-fresh="a week">22 Dec</time></p>
    ${figure('data-load="loading" data-at="09:08"').replace("PT15M", "15 min")}`);
  const { tab, errors } = await open(page, { stopped: true });
  await tab.clock.runFor(3 * MINUTE);
  assert.equal(errors.length, 4, errors.join("\n"));
  await set(tab, "trend", { "data-load": "late" });
  assert.match(errors.pop(), /data-load="late".*loading, empty, failed/);
  for (const form of [
    /data-at="09:08".*2026-12-22T09:08Z/,
    /data-fresh="15 min".*PT15M, PT1H or P7D/,
    /datetime="22 Dec".*2026-12-22/,
    /data-fresh="a week".*P7D/,
  ])
    assert.equal(errors.filter((text) => form.test(text)).length, 1, form);
});

test("no state of a host page has a fault of the page check", async () => {
  for (const state of [
    'data-load="loading"',
    'data-load="empty"',
    'data-load="failed" data-retry data-cause="access"',
  ])
    assert.deepEqual(await faultsOf(floor(state)), [], state);
  const { tab } = await open(floor());
  await tab.evaluate(writeData, { at: ago(42 * MINUTE) });
  await tab.evaluate(() => document.querySelector("script[src]").remove());
  const late = await tab.evaluate(() => document.documentElement.outerHTML);
  assert.match(late, /42 min old/);
  assert.deepEqual(await faultsOf(`<!doctype html>${late}`), []);
});

test("without script the report shows what is not there, and why", async () => {
  for (const width of WIDTHS) {
    const tab = await openPage(PAGE, { width, script: false });
    const text = (await tab.locator("main").innerText()).replace(/\s+/g, " ");
    for (const words of [
      "No data The log of merges per day was not kept for the week of 8 Dec, so the two weeks cannot be compared. Source:",
      "No rollback between 15 and 21 Dec.",
      "22 Dec 2026, 08:00 UTC",
    ])
      assert.ok(text.includes(words), words);
    assert.doesNotMatch(text, / old\b/);
    await tab.context().close();
  }
  // The script does nothing for a part of a static page.
  const tab = await openPage(PAGE);
  assert.equal(await tab.locator(".load, .fail, [aria-busy]").count(), 0);
});

/** The age beside each date of a page, and whether it has the triangle. */
const agesOf = (tab) =>
  tab
    .locator("time[data-fresh] + .state")
    .evaluateAll((all) =>
      all.map((e) => [
        e.checkVisibility() ? e.textContent : "",
        e.dataset.state ?? "",
        getComputedStyle(e, "::before").content !== "none",
        e.getClientRects().length,
      ]),
    );

test("the hero and the foot say the age of the page from one day on", async () => {
  const at = Date.parse("2026-12-22T08:00Z");
  for (const [ms, words, state] of [
    [3 * HOUR, "", ""],
    [DAY - 1, "", ""],
    [30 * HOUR, "30 h old", ""],
    [7 * DAY, "7 days old", ""],
    [12 * DAY, "12 days old", "late"],
  ])
    for (const width of WIDTHS) {
      const now = new Date(at + ms).toISOString();
      const tab = await openPage(PAGE, { width, now });
      const age = [words, state, state === "late", words ? 1 : 0];
      assert.deepEqual(await agesOf(tab), [age, age], `${words} ${width}`);
      if (state === "late") {
        await tab.emulateMedia({ media: "print" });
        const [[paper]] = await agesOf(tab);
        assert.equal(paper, "", "on paper the date stands alone");
      }
      await tab.context().close();
    }
});

test("in a pair, a figure with no data keeps the lines of its peer", async () => {
  const tab = await openPage(PAGE, { width: 1360 });
  const [none, peer] = await tab.evaluate(() =>
    [...document.querySelectorAll(".grid.two > .figure")].map((figure) => {
      const top = (selector) =>
        figure.querySelector(selector)?.getBoundingClientRect().top;
      const start = figure.getBoundingClientRect().top;
      return { start, first: top(".state, .claim"), source: top(".source") };
    }),
  );
  assert.equal(none.first, none.start);
  assert.ok(Math.abs(none.source - peer.source) < 0.75);
});

test("a page of each age has no fault", async () => {
  const at = Date.parse("2026-12-22T08:00Z");
  for (const page of [PAGE, "report-text.html", "report-charts.html"])
    for (const days of [2, 12, 1100]) {
      // The date of report-text is 25 December.
      const from = page === "report-text.html" ? Date.parse("2026-12-25") : at;
      const now = new Date(from + days * DAY).toISOString();
      assert.deepEqual(await faultsOf(page, { now }), [], `${page}, ${days}`);
    }
});

test("a page reads the set time, and the check of a page too", async () => {
  const at = (now) =>
    hostPage(
      `<p>Now</p><script>if (Date.now() !== ${Date.parse(now)}) console.error("another time")</script>`,
    );
  const wrong = async (...page) =>
    (await faultsOf(...page)).filter((line) => line.includes("another time"));
  const tab = await openPage(at(NOW));
  assert.equal(await tab.evaluate(() => Date.now()), Date.parse(NOW));
  assert.deepEqual(await wrong(at(NOW)), []);
  const later = "2027-03-01T00:00:00Z";
  assert.deepEqual(await wrong(at(later), { now: later }), []);
  assert.equal((await wrong(at(later))).length, 4);
});
