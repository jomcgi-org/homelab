// The draws of a Plotted page: when each one starts, what it moves, and its end,
// which is the Still page.
import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { test } from "node:test";
import { openPage as open } from "./browser.mjs";
import { chartPage, day, HARD, KIT_JS } from "./hard-charts.mjs";
import { KIT_CSS } from "./rules.mjs";

/** Opens a page with `frame()`, which waits for the next frame also when the
    clock of the page stands still. */
async function openPage(...options) {
  const tab = await open(...options);
  await tab.evaluate(() => {
    globalThis.frame = () =>
      new Promise((done) => {
        const eye = new ResizeObserver(() => {
          eye.disconnect();
          done();
        });
        eye.observe(document.documentElement);
      });
  });
  return tab;
}

const read = (file) =>
  readFileSync(new URL(`../pages/${file}`, import.meta.url), "utf8");
const PAGES = readdirSync(new URL("../pages", import.meta.url)).filter(
  (file) => file.endsWith(".html") && read(file).includes('"plotted"'),
);
/** The page at a level, or with none. */
const at = (html, level) =>
  html
    .replace(/ data-motion="\w+"/, "")
    .replace("<html ", level ? `<html data-motion="${level}" ` : "<html ");
const plotted = (html) => at(html, "plotted");
/** A page whose chart stands under the first screen. */
const below = (html, room = 60) =>
  html.replace('<main class="page">', `$&${"<p>Before</p>".repeat(room)}`);

const rows = (count, ...cells) =>
  Array.from({ length: count }, (_, i) => [
    `Row ${i + 1}`,
    new Date(Date.UTC(2026, 0, 1 + i)).toISOString().slice(0, 10),
    ...cells.map((cell) => cell(i)),
  ]);
const wave = (i) => 20 + ((i * 7) % 23);
const gaps = (i) => (i % 2 ? "none" : wave(i));
const tablePage = (count) =>
  `<!doctype html><html lang="en"><meta charset="utf-8"><title>Table</title>
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <link rel="stylesheet" href="${KIT_CSS}"><script defer src="${KIT_JS}"></script>
  <body><main class="page"><div class="table-wrap" tabindex="0" role="region" aria-label="Bars">
  <table class="table" data-bars data-sort><thead><tr><th scope="col">Name</th>
  <th scope="col" class="num" data-bar>One</th><th scope="col" class="num" data-bar>Two</th></tr></thead>
  <tbody>${rows(count, wave, wave)
    .map(
      ([name, , ...cells]) =>
        `<tr><th scope="row">${name}</th>${cells.map((cell) => `<td class="num">${cell}</td>`).join("")}</tr>`,
    )
    .join("")}</tbody></table></div></main>`;
const label = (name) => `data-label="${name}">${name}`;
/** Drawings with many rows. */
const MANY = {
  "a line of 60 rows": chartPage('data-chart="line"', [">A"], rows(60, wave)),
  "a line of 500 rows": chartPage('data-chart="line"', [">A"], rows(500, wave)),
  "a line of 500 rows with 250 gaps": chartPage(
    'data-chart="line" data-range="Low High"',
    [">A", ">Low", ">High"],
    rows(500, gaps, gaps, gaps),
  ),
  "60 columns": chartPage('data-chart="bars"', [">A"], rows(60, wave)),
  "500 columns": chartPage('data-chart="bars"', [">A"], rows(500, wave)),
  "60 pairs": chartPage(
    'data-chart="paired"',
    [label("Now"), label("Then")],
    rows(60, wave, (i) => wave(i + 3)),
  ),
  "60 ranked bars": chartPage('data-chart="hbars"', [">A"], rows(60, wave)),
  "120 ranked bars": chartPage('data-chart="hbars"', [">A"], rows(120, wave)),
  "12 panels of 60 rows with gaps": chartPage(
    'data-chart="multiples"',
    Array.from({ length: 12 }, (_, k) => label(`Part ${k}`)),
    rows(60, ...Array(12).fill(gaps)),
  ),
  "a table of 60 rows": tablePage(60),
};

const PART = ".chart, table[data-bars], .meter, .stat, .steps, .timeline";
/** The page as it is when its script runs before the first paint. */
const early = (html) =>
  html.replace(
    /<meta charset="utf-8"[^>]*>/,
    "$&<script>performance.getEntriesByName = () => [];</script>",
  );
/** The page as it is when its script comes after the first paint. */
const painted = (html) =>
  early(html).replace("=> [];", '=> [{ name: "first-contentful-paint" }];');
const count = (tab) =>
  tab.evaluate(() => document.getAnimations({ subtree: true }).length);
/** Keeps the target of each animation from the start of the page. */
const counted = (html) =>
  html.replace(
    /<meta charset="utf-8"[^>]*>/,
    `$&<script>globalThis.moved = []; const { animate } = Element.prototype;
    Element.prototype.animate = function (...all) { moved.push(this); return animate.apply(this, all); };</script>`,
  );
const calls = (tab) => tab.evaluate(() => globalThis.moved.length);
/** Scrolls to each part of a counted page that draws, waits until its draw
    runs, and ends it. Returns the number of the parts that drew. */
const drawAll = (tab) =>
  tab.evaluate(async (selector) => {
    const parts = [...document.querySelectorAll(selector)];
    // Arrive is of the page, and not of a part.
    for (const each of document.getAnimations())
      if (each.animationName) each.finish();
    for (const part of parts) {
      const own = document
        .getAnimations()
        .filter(({ effect }) => part.contains(effect.target));
      if (!own.length) continue;
      const { top, height } = part.getBoundingClientRect();
      scrollBy(0, top + Math.min(0, (height - innerHeight) / 2));
      while (own.some((each) => each.playState === "paused")) await frame();
      for (const each of own) each.finish();
      while (own.some((each) => each.playState !== "idle")) await frame();
    }
    scrollTo(0, 0);
    return parts.filter((part) => moved.some((each) => part.contains(each)))
      .length;
  }, PART);
/** Brings the first part into the window, stops its draw at a time in ms, and
    returns the number of its animations. */
const stopAt = (tab, time, part = PART) =>
  tab.evaluate(
    async ([selector, held]) => {
      const element = document.querySelector(selector);
      const own = document
        .getAnimations()
        .filter(({ effect }) => element.contains(effect.target));
      element.scrollIntoView({ block: "center", inline: "nearest" });
      // The test can stop it a second time.
      while (own.some((each) => each.playState === "paused" && !each.held))
        await frame();
      for (const each of own) {
        each.held = true;
        each.pause();
        each.currentTime = held;
      }
      await frame();
      globalThis.own = own;
      return document.getAnimations().length;
    },
    [part, time],
  );

test("the end of each draw is the Still page, to the pixel", async () => {
  assert.ok(PAGES.includes("report.html") && PAGES.length >= 4);
  const cases = [
    ...PAGES.flatMap((file) => [
      [file, read(file), 390, "light"],
      [file, read(file), 1360, "dark"],
    ]),
    ...Object.entries({ ...HARD, ...MANY }).map((each) => [
      ...each,
      390,
      "light",
    ]),
  ];
  for (const [name, html, width, theme] of cases) {
    const ends = [];
    for (const level of ["", "plotted"]) {
      const page = early(counted(at(html, level)));
      const tab = await openPage(page, { width, theme, motion: true });
      const parts = await tab.locator(PART).count();
      assert.equal(await drawAll(tab), level ? parts : 0, `${name}: draws`);
      assert.equal(await count(tab), 0, name);
      ends.push([
        await tab.evaluate(() => document.body.outerHTML),
        await tab.screenshot({ fullPage: true }),
      ]);
      await tab.context().close();
    }
    assert.equal(ends[1][0], ends[0][0], name);
    assert.ok(ends[1][1].equals(ends[0][1]), `${name}, ${width} px, ${theme}`);
  }
});

const stats = (...values) =>
  `<!doctype html><html lang="en" data-motion="plotted"><meta charset="utf-8"><title>Stats</title>
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <link rel="stylesheet" href="${KIT_CSS}"><script defer src="${KIT_JS}"></script>
  <body><main class="page"><div data-part="a"><dl class="stats">${values
    .map(
      (value) =>
        `<div class="stat"><dt>Name</dt><dd class="value">${value}</dd></div>`,
    )
    .join("")}</dl></div></main>`;
const list = (name, stops) =>
  below(
    stats("1").replace(
      /<div data-part[^]*<\/div>/,
      `<ol class="${name}">${'<li data-state="done"><h3>Stop</h3><p>Words</p></li>'.repeat(stops)}</ol>`,
    ),
  );
const meter = (value, max) =>
  below(
    stats("1").replace(
      /<div data-part[^]*<\/div>/,
      `<div class="meter" data-value="${value}" data-max="${max}"><p class="meter-label">${value} of ${max}</p></div>`,
    ),
  );

test("a draw writes nothing in the page", async () => {
  const cases = Object.entries({ ...HARD, ...MANY }).map(([name, html]) => [
    name,
    below(html),
  ]);
  cases.push(["steps", list("steps", 4)], ["a timeline", list("timeline", 4)]);
  cases.push(["cells", meter(5, 8)], ["one bar", meter(46, 100)]);
  for (const [name, html] of cases) {
    const tab = await openPage(plotted(html), { motion: true });
    const found = await tab.evaluate(async (selector) => {
      const written = [];
      const watch = new MutationObserver((records) =>
        written.push(...records.map((r) => r.attributeName ?? r.type)),
      );
      watch.observe(document.documentElement, {
        subtree: true,
        childList: true,
        characterData: true,
        attributes: true,
      });
      const own = document.getAnimations();
      document.querySelector(selector).scrollIntoView();
      while (own.some((each) => each.playState === "paused")) await frame();
      const styled = [];
      for (const share of [0, 0.25, 0.5, 0.75, 1]) {
        for (const each of own) {
          if (share === 1) each.finish();
          else {
            each.pause();
            each.currentTime = share * 900;
          }
        }
        await frame();
        styled.push(...document.querySelectorAll("[style]"));
      }
      while (own.some((each) => each.playState !== "idle")) await frame();
      return { written, styled: styled.length };
    }, PART);
    assert.deepEqual(found, { written: [], styled: 0 }, name);
    await tab.context().close();
  }
});

/** What a draw can animate. Each other key of a keyframe is not a property. */
const CHEAP = [
  "transform",
  "opacity",
  "clipPath",
  "strokeDasharray",
  "strokeDashoffset",
];
const NO_PROPERTY = ["offset", "computedOffset", "easing", "composite"];

test("a draw has at most 100 animations, ends in 1,000 ms and hides no name", async () => {
  for (const [name, html] of Object.entries({ ...HARD, ...MANY })) {
    const tab = await openPage(plotted(below(html)), { motion: true });
    const { ends, keys, names } = await tab.evaluate(() => {
      const own = document.getAnimations().map(({ effect }) => effect);
      const there = `.tick, .bar-label, .scale, .gridline, .baseline,
        [data-type="multiples"] .series-label`;
      return {
        ends: own.map((effect) => effect.getComputedTiming().endTime),
        keys: own.flatMap((effect) =>
          effect.getKeyframes().flatMap(Object.keys),
        ),
        names: own.filter(
          ({ target }) => target.matches(there) || target.querySelector(there),
        ).length,
      };
    });
    const last = Math.max(...ends);
    assert.ok(ends.length > 0 && ends.length <= 100, `${name}: ${ends.length}`);
    assert.ok(last >= 420 && last <= 1000.01, `${name}: ${last} ms`);
    const properties = new Set(keys).difference(new Set(NO_PROPERTY));
    assert.deepEqual([...properties.difference(new Set(CHEAP))], [], name);
    assert.equal(names, 0, name);
    await tab.context().close();
  }
});

/** The class, the row and the times of each animation of the first part. */
const timesOf = (tab) =>
  tab.evaluate(() =>
    document.getAnimations().map(({ effect }) => {
      const { delay, duration } = effect.getTiming();
      const { target } = effect;
      return {
        name: target.getAttribute("class"),
        text: target.textContent,
        role: target.dataset.role,
        from: Math.round(delay),
        time: duration,
      };
    }),
  );

test("each form draws in its order and in its times", async () => {
  const week = [day(1, 9, 4), day(2, 7, 8), day(3, 5, 5)];
  const heads = [label("Now"), label("Then")];
  const timed = async (html) => {
    const tab = await openPage(plotted(below(html)), { motion: true });
    const times = await timesOf(tab);
    await tab.context().close();
    return (name) => times.filter((each) => each.name === name);
  };
  const starts = (all) => all.map(({ from }) => from);

  const columns = await timed(
    chartPage(
      'data-chart="bars"',
      [">A"],
      week.map((row) => row.slice(0, 3)),
    ),
  );
  assert.deepEqual(starts(columns("bar")), [0, 30, 60]);
  assert.deepEqual(starts(columns("value")), [280, 310, 340]);

  const pairs = await timed(chartPage('data-chart="paired"', heads, week));
  const bars = pairs("bar");
  const of = (role) => starts(bars.filter((bar) => bar.role === role));
  assert.deepEqual(of("comparison"), [0, 30, 60]);
  assert.deepEqual(of("focal"), [50, 80, 110]);
  assert.deepEqual(of("both"), [50, 80, 110]);
  assert.deepEqual(starts(pairs("series-label")), [530, 530]);

  const ranked = await timed(
    chartPage(
      'data-chart="hbars"',
      [">A"],
      week.map((row) => row.slice(0, 3)),
    ),
  );
  assert.deepEqual(starts(ranked("bar")), [0, 55, 110]);
  assert.deepEqual(starts(ranked("value")), [340, 395, 450]);

  // More than 100 bars and values, or points: they move as one.
  for (const [name, mark, time] of [
    ["60 pairs", "bar", 420],
    ["60 ranked bars", "bar", 480],
    ["a line of 500 rows with 250 gaps", "point", 700],
  ]) {
    const many = await timed(MANY[name]);
    assert.deepEqual(
      many("chart-marks").map((each) => each.time),
      [time],
      name,
    );
    assert.equal(many(mark).length, 0, name);
  }

  const cells = await timed(tablePage(3));
  assert.deepEqual(starts(cells("bar")), [0, 0, 45, 45, 90, 90]);

  const line = await timed(
    chartPage(
      'data-chart="line" data-target="6" data-note-at="2 Dec" data-note="fixed"',
      heads,
      [day(1, 9, 24), day(2, 7, 28), day(3, 5, 25)],
    ),
  );
  const [value] = line("value").filter(({ text }) => text === "7");
  const points = line("point").filter(({ role }) => role === "focal");
  assert.deepEqual([points[0].from, points[2].from], [0, 700]);
  // The value of a row comes with its point.
  assert.equal(value.from, points[1].from);
  assert.ok(value.from > 300 && value.from < 400);
  assert.deepEqual(starts(line("series-line")), [0, 0]);
  assert.equal(line("target")[0].time, 250);
  assert.deepEqual(starts(line("endpoint-label")), [700]);
  assert.deepEqual(starts([...line("note"), ...line("leader")]), [760, 760]);
});

/** The largest difference of a colour channel between two pictures. */
const apart = (tab, shots) =>
  tab.evaluate(
    async (all) => {
      const [a, b] = await Promise.all(
        all.map(async (data) => {
          const image = new Image();
          image.src = `data:image/png;base64,${data}`;
          await image.decode();
          const { width, height } = image;
          const canvas = new OffscreenCanvas(width, height).getContext("2d");
          canvas.drawImage(image, 0, 0);
          return canvas.getImageData(0, 0, width, height).data;
        }),
      );
      return a.reduce((most, v, i) => Math.max(most, Math.abs(v - b[i])), 0);
    },
    shots.map((shot) => shot.toString("base64")),
  );

test("the first frame of a draw has no mark", async () => {
  for (const [name, html] of Object.entries({ ...HARD, ...MANY })) {
    // A picture of a part that is higher than the window changes the window.
    if (/table|0 ranked/.test(name)) continue;
    const tab = await openPage(plotted(below(html, 30)), {
      motion: true,
      stopped: true,
    });
    await stopAt(tab, 0);
    const chart = tab.locator(".chart");
    const hide = (selector) =>
      chart.evaluate((element, parts) => {
        for (const part of element.querySelectorAll(parts))
          part.setAttribute("visibility", "hidden");
      }, selector);
    // The browser can smooth a text in two ways, so the pictures have none.
    await hide(".chart-text");
    const first = await chart.screenshot();
    await hide(".chart-marks, .range, .target, .leader");
    const most = await apart(tab, [first, await chart.screenshot()]);
    assert.ok(most < 10, `${name}: ${most}`);
    await tab.context().close();
  }
});

test("the pen shows the points in order", async () => {
  const html = plotted(
    below(chartPage('data-chart="line"', [">A"], rows(6, wave))),
  );
  const tab = await openPage(html, { motion: true, stopped: true });
  /** The points that have a size now. */
  const seen = () =>
    tab.evaluate(
      () =>
        [...document.querySelectorAll(".point")].filter(
          (point) => point.getBoundingClientRect().width > 1,
        ).length,
    );
  let before = 0;
  for (const time of [100, 350, 600]) {
    await stopAt(tab, time);
    const now = await seen();
    assert.ok(now > before && now < 6, `${time} ms: ${now} points`);
    before = now;
  }
});

test("a draw starts when 35% of its part is in the window", async () => {
  const short = below(chartPage('data-chart="bars"', [">A"], rows(6, wave)));
  const tall = below(MANY["60 ranked bars"]);
  for (const [name, html] of [
    ["short", short],
    ["tall", tall],
  ]) {
    const tab = await openPage(plotted(html), { motion: true, stopped: true });
    /** Shows this share of the part, and returns the states of the draw. */
    const show = (share) =>
      tab.evaluate(async (part) => {
        const { top, height } = document
          .querySelector(".chart")
          .getBoundingClientRect();
        const shown = part * Math.min(height, innerHeight);
        scrollBy(0, top - innerHeight + shown);
        for (let i = 0; i < 4; i++) await frame();
        return [
          ...new Set(document.getAnimations().map((each) => each.playState)),
        ];
      }, share);
    assert.deepEqual(await show(0), ["paused"], name);
    assert.deepEqual(await show(0.3), ["paused"], name);
    assert.deepEqual(await show(0.45), ["running"], name);
    await tab.context().close();
  }
});

test("a page in a hidden tab draws when it shows", async () => {
  const html = plotted(
    below(chartPage('data-chart="bars"', [">A"], rows(6, wave))),
  );
  const tab = await openPage(html, { motion: true, stopped: true });
  const states = await tab.evaluate(async () => {
    const found = [];
    const look = async () => {
      for (let i = 0; i < 4; i++) await frame();
      found.push(document.getAnimations()[0].playState);
    };
    let hidden = true;
    Object.defineProperty(document, "hidden", { get: () => hidden });
    document.querySelector(".chart").scrollIntoView();
    await look();
    hidden = false;
    document.dispatchEvent(new Event("visibilitychange"));
    await look();
    return found;
  });
  assert.deepEqual(states, ["paused", "running"]);
});

/** Runs in the page: waits for the new drawing after a change. */
const redrawn = (tab, act) =>
  tab.evaluate(
    (text) =>
      new Promise((done) => {
        document.addEventListener("kit:draw", () => done(), { once: true });
        if (text) document.querySelector("tbody td").textContent = text;
      }),
    act,
  );

test("a draw runs once, for a new width and for new data too", async () => {
  for (const html of [
    MANY["a line of 60 rows"],
    HARD["long numbers over columns"],
  ]) {
    const tab = await openPage(counted(plotted(html)), { motion: true });
    assert.equal(await drawAll(tab), 1);
    const drawn = redrawn(tab);
    await tab.setViewportSize({ width: 700, height: 844 });
    await drawn;
    assert.equal(await count(tab), 0, "a new width");
    await redrawn(tab, "31");
    assert.equal(await count(tab), 0, "new data");
    await tab.context().close();
  }
});

test("a new drawing during the draw goes on from the same time", async () => {
  const tab = await openPage(
    plotted(below(HARD["long numbers over columns"])),
    { motion: true, stopped: true },
  );
  const before = await stopAt(tab, 300);
  const drawn = redrawn(tab);
  await tab.setViewportSize({ width: 700, height: 844 });
  await drawn;
  const { times, own } = await tab.evaluate(() => {
    const all = document.getAnimations();
    return {
      times: all.map((each) => each.currentTime),
      own: all.every((each) => each.effect.target.isConnected),
    };
  });
  assert.ok(before && times.length && own);
  assert.ok(Math.max(...times) >= 300, `${times}`);
  // A chart that waits still waits in a new drawing.
  const other = await openPage(
    counted(plotted(below(HARD["long numbers over columns"]))),
    { motion: true },
  );
  const next = redrawn(other);
  await other.setViewportSize({ width: 700, height: 844 });
  await next;
  assert.ok((await count(other)) > 0);
  assert.equal(await drawAll(other), 1);
});

test("a chart draws when it gets its first data", async () => {
  const html = counted(
    plotted(chartPage('data-chart="bars"', [">A"], rows(6, wave))),
  ).replace("<figure ", '<figure data-part="a" data-load="loading" ');
  const tab = await openPage(html, { motion: true });
  assert.equal(await count(tab), 0);
  const load = (value) =>
    tab.evaluate(async (state) => {
      const part = document.querySelector("[data-part]");
      if (state) part.dataset.load = state;
      else delete part.dataset.load;
      for (let i = 0; i < 9; i++) await null;
    }, value);
  await load("empty");
  assert.equal(await count(tab), 0);
  await load("");
  assert.equal(await drawAll(tab), 1);
  assert.equal(await count(tab), 0);
});

const svgOf = (tab) =>
  tab.evaluate(() => document.querySelector(".chart").outerHTML);

/** A finger on the page: it goes from place to place, and `null` lifts it. */
async function fingerOf(tab) {
  const cdp = await tab.context().newCDPSession(tab);
  await cdp.send("Emulation.setTouchEmulationEnabled", { enabled: true });
  return async (...places) => {
    for (const [i, place] of places.entries()) {
      const down = i ? "touchMove" : "touchStart";
      await cdp.send("Input.dispatchTouchEvent", {
        type: place ? down : "touchEnd",
        touchPoints: place ? [place] : [],
      });
      // The browser gives the moves of a finger to the page once a frame.
      for (const _ of [1, 2]) await tab.evaluate(() => frame());
    }
  };
}

test("a press ends the draw and gets the answer of the Still chart", async () => {
  const charts = {
    line: HARD["two lines that end together"],
    pairs: HARD["long numbers in pairs"],
    ranked: HARD["ranked bars with long names"],
    panels: HARD["seven panels with long names"],
  };
  const inputs = {
    click: async (tab) => {
      const { x, y, width } = await tab.locator(".chart-svg").boundingBox();
      await tab.mouse.click(x + width * 0.7, y + 60);
    },
    "tap of a finger": async (tab) => {
      const { x, y, width } = await tab.locator(".chart-svg").boundingBox();
      const move = await fingerOf(tab);
      await move({ x: x + width * 0.7, y: y + 60 }, null);
    },
    "sideways drag of a finger": async (tab) => {
      const { x, y, width } = await tab.locator(".chart-svg").boundingBox();
      const move = await fingerOf(tab);
      const places = [0.3, 0.4, 0.5].map((share) => ({
        x: x + width * share,
        y: y + 60,
      }));
      await move(...places, null);
    },
    key: async (tab) => {
      await tab.locator(".chart-plot").focus();
      await tab.keyboard.press("End");
    },
  };
  for (const [name, html] of Object.entries(charts))
    for (const [input, act] of Object.entries(inputs)) {
      const answers = [];
      for (const level of ["", "plotted"]) {
        const tab = await openPage(at(below(html), level), {
          motion: true,
          stopped: true,
        });
        const own = await stopAt(tab, 300);
        assert.equal(own > 0, level !== "", name);
        await act(tab);
        assert.equal(await count(tab), 0, `${name}, ${input}`);
        answers.push(await svgOf(tab));
        await tab.context().close();
      }
      assert.match(answers[0], /data-scrub/, `${name}, ${input}`);
      assert.equal(answers[1], answers[0], `${name}, ${input}`);
    }
});

test("a finger that scrolls the page takes no draw away", async () => {
  const html = plotted(below(HARD["two lines that end together"]));
  const states = (tab) =>
    tab.evaluate(() => document.getAnimations().map((each) => each.playState));
  const from = async (tab, shown) =>
    tab.evaluate((height) => {
      const { top } = document.querySelector(".chart").getBoundingClientRect();
      scrollBy(0, top - innerHeight + height);
    }, shown);
  const upBy = (y, ...ways) => ways.map((way) => ({ x: 195, y: y - way }));

  // A draw that waits: 60 px of the chart are in the window.
  const waits = await openPage(html, { motion: true });
  await from(waits, 60);
  await waits.evaluate(() => frame());
  const before = await states(waits);
  assert.ok(before.length && before.every((state) => state === "paused"));
  const at = await waits.evaluate(() => scrollY);
  const finger = await fingerOf(waits);
  await finger(...upBy(820, 0, 10, 20, 30, 40), null);
  assert.ok((await waits.evaluate(() => scrollY)) > at);
  assert.deepEqual(await states(waits), before);
  // The next finger brings the chart into the window, and it draws to its end.
  await waits.evaluate(() => {
    const ends = document.getAnimations().map(({ finished }) => finished);
    globalThis.ends = Promise.allSettled(ends);
  });
  await finger(...upBy(800, 0, 20, 90, 160, 230, 300), null);
  // The promise of a draw that a press ends is not fulfilled.
  const ends = await waits.evaluate(() => globalThis.ends);
  assert.ok(ends.every(({ status }) => status === "fulfilled"));
  assert.equal(await waits.locator("[data-scrub]").count(), 0);
  await waits.context().close();

  // A draw that runs. The page is at its end, so the finger goes down.
  const runs = await openPage(html, { motion: true, stopped: true });
  const own = await stopAt(runs, 300);
  const { y, height } = await runs.locator(".chart-svg").boundingBox();
  const start = await runs.evaluate(() => scrollY);
  const other = await fingerOf(runs);
  await other(...upBy(y + height / 2, 0, -10, -20, -30, -40), null);
  assert.ok((await runs.evaluate(() => scrollY)) < start);
  assert.equal(await count(runs), own);
  assert.equal(await runs.locator("[data-scrub]").count(), 0);
  await runs.context().close();

  // A tap ends a draw that waits too, at its lift.
  const taps = await openPage(html, { motion: true });
  await from(taps, 60);
  const tap = await fingerOf(taps);
  await tap(...upBy(820, 0));
  assert.equal(await count(taps), before.length);
  await taps.context().close();
  const lifts = await openPage(html, { motion: true });
  await from(lifts, 60);
  await (
    await fingerOf(lifts)
  )(...upBy(820, 0), null);
  assert.equal(await count(lifts), 0);
  assert.equal(await lifts.locator("[data-scrub]").count(), 1);
});

test("a mouse that moves gets no answer before the end of the draw", async () => {
  const tab = await openPage(
    plotted(below(HARD["two lines that end together"])),
    { motion: true, stopped: true },
  );
  const own = await stopAt(tab, 300);
  const { x, y } = await tab.locator(".chart-svg").boundingBox();
  await tab.mouse.move(x + 100, y + 60);
  await tab.mouse.move(x + 120, y + 60);
  await tab.keyboard.press("Escape");
  assert.equal(await tab.locator("[data-scrub]").count(), 0);
  assert.equal(await count(tab), own);
  await tab.evaluate(() => globalThis.own.forEach((each) => each.finish()));
  await tab.waitForFunction(() => !document.getAnimations().length);
  await tab.mouse.move(x + 100, y + 60);
  assert.equal(await tab.locator("[data-scrub]").count(), 1);
});

test("a sort ends the draw of its table", async () => {
  const tab = await openPage(plotted(below(tablePage(4))), {
    motion: true,
    stopped: true,
  });
  assert.equal(await stopAt(tab, 100), 8);
  const moving = await tab.evaluate(async () => {
    document.querySelectorAll(".sort")[1].click();
    for (let i = 0; i < 9; i++) await null;
    return document.getAnimations().map((each) => each.effect.target.tagName);
  });
  assert.ok(
    moving.length && moving.every((name) => name === "TR"),
    `${moving}`,
  );
});

test("without the level, with less motion and for paper nothing draws", async () => {
  const html = read("report-charts.html");
  const still = async (page, options, why) => {
    const tab = await openPage(counted(page), options);
    const rules = await tab.evaluate(
      () =>
        [...document.querySelectorAll("*")].filter(
          (each) => getComputedStyle(each).animationName !== "none",
        ).length,
    );
    assert.equal(rules, 0, why);
    assert.equal(await drawAll(tab), 0, why);
    assert.deepEqual([await calls(tab), await count(tab)], [0, 0], why);
    return tab;
  };
  await still(at(html, ""), { motion: true }, "no level");
  await still(at(html, "quiet"), { motion: true }, "quiet");
  const less = await still(html, {}, "less motion");
  // What the reader saw does not draw when the setting changes.
  await less.emulateMedia({ reducedMotion: "no-preference" });
  await less.evaluate(() => frame());
  assert.deepEqual([await calls(less), await count(less)], [0, 0]);
  await still(at(read("explainer.html"), "quiet"), { motion: true }, "steps");

  const paper = await openPage(counted(html), { motion: true, stopped: true });
  assert.ok((await stopAt(paper, 300)) > 0 && (await calls(paper)) > 0);
  // Arrive is a rule, so the event does not end it.
  await paper.evaluate(() =>
    document.getAnimations().forEach((a) => a.animationName && a.finish()),
  );
  const left = await paper.evaluate(async () => {
    const found = [];
    for (const type of ["beforeprint", "afterprint"]) {
      dispatchEvent(new Event(type));
      found.push(document.getAnimations().length);
      for (let i = 0; i < 9; i++) await null;
      found.push(document.getAnimations().length);
    }
    return found;
  });
  assert.deepEqual(left, [0, 0, 0, 0]);
});

test("the watchdog ends a draw that does not end", async () => {
  const tab = await openPage(
    plotted(below(HARD["long numbers over columns"])),
    { motion: true, stopped: true },
  );
  // 14 columns: 13 steps of 30 ms, and 420 ms for the last one.
  const own = await stopAt(tab, 100);
  await tab.clock.runFor(1300);
  assert.equal(await count(tab), own, "it still waits");
  await tab.clock.runFor(200);
  assert.equal(await count(tab), 0);
});

test("the first screen arrives with no script, in 350 ms, the h1 first", async () => {
  for (const file of PAGES) {
    const html = read(file).replace(/<script[^]*?<\/script>/g, "");
    const tab = await openPage(html, { motion: true });
    const { all, late } = await tab.evaluate(() => {
      const own = document.getAnimations();
      const targets = own.map(({ effect }) => effect.target);
      const words = document.createTreeWalker(document.body, 4);
      const alone = [];
      while (words.nextNode()) {
        const { data, parentElement } = words.currentNode;
        const { top, height } = parentElement.getBoundingClientRect();
        if (!data.trim() || !height || top > innerHeight || top < 0) continue;
        // The action bar is a control, and it is there.
        if (parentElement.closest(".actionbar")) continue;
        if (!targets.some((each) => each.contains(parentElement)))
          alone.push(data.trim());
      }
      return {
        late: alone,
        all: own.map(({ animationName, effect }) => ({
          name: animationName,
          tag: effect.target.tagName,
          from: effect.getTiming().delay,
          to: effect.getComputedTiming().endTime,
        })),
      };
    });
    assert.ok(all.length > 3, `${file}: ${all.length} blocks`);
    assert.deepEqual([...new Set(all.map((each) => each.name))], ["arrive"]);
    assert.ok(Math.max(...all.map((each) => each.to)) <= 350, file);
    const first = all.filter(({ from }) => !from).map(({ tag }) => tag);
    assert.deepEqual(first, ["H1"], file);
    assert.deepEqual(late, [], `${file}: words that do not arrive`);

    // Paper has none of it, and the page does not arrive again after it.
    await tab.emulateMedia({ media: "print" });
    assert.equal(await count(tab), 0, `${file}, paper`);
    await tab.emulateMedia({ media: "screen" });
    await tab.evaluate(() =>
      Promise.all(document.getAnimations().map((each) => each.finished)),
    );
    await tab.emulateMedia({ media: "print" });
    assert.equal(await count(tab), 0);
    await tab.emulateMedia({ media: "screen" });
    assert.equal(await count(tab), 0, `${file}, after paper`);
    await tab.context().close();
  }
  const less = await openPage(read("report.html"));
  assert.equal(await count(less), 0);
});

test("a number rolls, and its text is its value at each moment", async () => {
  const values = ["148", "1.4", "92%", "0", "12,480", "6 h 5 min", "none"];
  const tab = await openPage(early(stats(...values)), {
    motion: true,
    stopped: true,
  });
  const { text, helpers, ends, first, styled } = await tab.evaluate(
    async () => {
      const own = document.getAnimations();
      const end = (each) => each.effect.getComputedTiming().endTime;
      const found = { text: [], helpers: [], styled: 0 };
      const rolls = [...document.querySelectorAll(".roll")];
      found.first = rolls.map((roll) =>
        Math.min(
          ...own
            .filter(({ effect }) => roll.contains(effect.target))
            .map(({ effect }) => effect.getTiming().delay),
        ),
      );
      found.ends = Math.max(...own.map(end));
      for (const share of [0, 0.25, 0.5, 0.75, 1]) {
        for (const each of own) {
          each.pause();
          if (share === 1) each.finish();
          else each.currentTime = share * found.ends;
        }
        if (share === 1)
          while (own.some((each) => each.playState !== "idle")) await frame();
        // What a reader hears and copies.
        const said = [...document.querySelectorAll("dd:not([aria-hidden])")];
        found.text.push(said.map((each) => each.textContent));
        getSelection().selectAllChildren(document.querySelector("dl"));
        found.text.push(
          getSelection()
            .toString()
            .split(/\s*\n\s*/)
            .filter((line) => line && line !== "Name"),
        );
        found.helpers.push(document.querySelectorAll(".roll").length);
        found.styled += document.querySelectorAll("[style]").length;
      }
      return found;
    },
  );
  for (const each of text) assert.deepEqual(each, values);
  // "none" has no digit.
  assert.deepEqual(helpers, [6, 6, 6, 6, 0]);
  assert.deepEqual(first, [0, 60, 120, 180, 240, 300]);
  assert.equal(ends, 1000);
  assert.equal(styled, 0);
});

test("a number that a host writes during its roll is there at once", async () => {
  // In a part, Wash ends the roll.
  const page = early(stats("148", "19")).replace(' data-part="a"', "");
  const tab = await openPage(page, { motion: true, stopped: true });
  const left = await tab.evaluate(async () => {
    document.querySelector(".value").textContent = "150";
    for (let i = 0; i < 9; i++) await null;
    return [...document.querySelectorAll(".value")].map(
      (each) => each.textContent + getComputedStyle(each).opacity,
    );
  });
  // The other number still rolls: its text does not show, and its helper does.
  assert.deepEqual(left, ["1501", "190", "0"]);
});

test("a number or a route that the reader has seen does not draw", async () => {
  const seen = read("explainer.html").match(/<ol class="steps">[^]*?<\/ol>/)[0];
  const page = stats("148", "19").replace("</dl></div>", `$&${seen}`);
  const targets = async (html) => {
    const tab = await openPage(counted(html), { motion: true });
    const names = await tab.evaluate(() => [
      ...new Set(moved.map((each) => each.closest(".stats, .steps").className)),
    ]);
    await tab.context().close();
    return names;
  };
  assert.deepEqual(await targets(painted(page)), []);
  assert.deepEqual(await targets(early(page)), ["stats", "steps"]);
  // Under the first screen nobody has seen them.
  assert.deepEqual(await targets(painted(below(page))), ["stats", "steps"]);
});

test("a route runs from stop to stop in 700 ms, and the words are there", async () => {
  for (const [name, stops, width, side] of [
    ["steps", 4, 390, "0px 0px 100%"],
    ["steps", 4, 1360, "0px 100% 0px 0px"],
    ["timeline", 4, 390, "0px 0px 100%"],
    ["timeline", 80, 390, "0px 0px 100%"],
  ]) {
    const why = `${stops} stops of ${name}, ${width} px`;
    const tab = await openPage(list(name, stops), { motion: true, width });
    const strokes = await tab.evaluate(() =>
      document.getAnimations().map(({ effect }) => ({
        part: effect.pseudoElement,
        stop: [...effect.target.parentElement.children].indexOf(effect.target),
        from: effect.getTiming().delay,
        to: effect.getComputedTiming().endTime,
        clip: effect.getKeyframes()[0].clipPath,
      })),
    );
    await tab.context().close();
    const of = (part) => strokes.filter((each) => each.part === part);
    const [marks, legs] = [of("::before"), of("::after")];
    assert.equal(marks.length + legs.length, strokes.length, why);
    assert.equal(marks.length, Math.min(50, stops), why);
    assert.ok(strokes.length <= 100, why);
    assert.ok(Math.max(...strokes.map((each) => each.to)) <= 700.01, why);
    // A mark comes when the line before it is there.
    for (const { stop, from } of marks.slice(1))
      assert.ok(Math.abs(from - legs[stop - 1].to) < 0.01, `${why}: ${stop}`);
    assert.ok(
      legs.every(({ clip }) => clip.includes(side)),
      legs[0].clip,
    );
  }
});

test("a meter fills in order, in 300 ms", async () => {
  for (const [value, max, step, end] of [
    [5, 8, 12, 168],
    [40, 40, 180 / 39, 300],
    [0, 8],
    [46, 100, 0, 300],
  ]) {
    const why = `${value} of ${max}`;
    const tab = await openPage(meter(value, max), { motion: true });
    const cells = await tab.evaluate(() =>
      document.getAnimations().map(({ effect }) => ({
        from: effect.getTiming().delay,
        to: effect.getComputedTiming().endTime,
        ground: getComputedStyle(effect.target).fill,
      })),
    );
    await tab.context().close();
    assert.equal(cells.length, max > 40 ? 1 : value, why);
    if (!value) continue;
    cells.forEach(({ from }, i) =>
      assert.ok(Math.abs(from - i * step) < 0.01, `${why}: ${from}`),
    );
    assert.ok(Math.abs(cells.at(-1).to - end) < 0.01, why);
  }
});

test("a part that loaded fades in, and then its chart draws", async () => {
  const chart = chartPage('data-chart="bars"', [">A"], rows(6, wave));
  const html = counted(plotted(chart))
    .replace("<figure ", '<figure data-part="a" data-load="loading" ')
    .replace(/<table/, '<p class="claim">A claim</p>$&');
  const load = (tab, value) =>
    tab.evaluate(async (state) => {
      const part = document.querySelector("[data-part]");
      if (state) part.dataset.load = state;
      else delete part.dataset.load;
      for (let i = 0; i < 9; i++) await null;
      const { top, height } = part.getBoundingClientRect();
      scrollBy(0, top + Math.min(0, (height - innerHeight) / 2));
      return document.getAnimations().map(({ effect }) => ({
        name: effect.target.getAttribute("class"),
        from: effect.getTiming().delay,
        to: effect.getComputedTiming().endTime,
      }));
    }, value);
  const tab = await openPage(html, { motion: true });
  assert.equal(await count(tab), 0);
  // Each change from loading to data.
  for (const time of ["the first time", "the second time"]) {
    const all = await load(tab, "");
    const of = (name) => all.filter((each) => each.name === name);
    assert.deepEqual(of("claim"), [{ name: "claim", from: 0, to: 200 }], time);
    assert.deepEqual(
      of("bar").map(({ from }) => from),
      [200, 230, 260, 290, 320, 350],
      time,
    );
    const styled = await tab.evaluate(async () => {
      const own = document.getAnimations();
      const found = [];
      for (const moment of [0, 150, 300, 450, 600]) {
        for (const each of own) {
          each.pause();
          each.currentTime = moment;
        }
        await frame();
        found.push(document.querySelectorAll("[style]").length);
      }
      for (const each of own) each.play();
      return found;
    });
    assert.deepEqual(styled, [0, 0, 0, 0, 0], time);
    assert.equal(await drawAll(tab), 1, time);
    assert.equal(await count(tab), 0, time);
    assert.equal((await load(tab, "failed")).length, 0, time);
    assert.equal((await load(tab, "")).length, 0, `${time}, from failed`);
    assert.equal((await load(tab, "loading")).length, 0, time);
  }
  await tab.context().close();

  // The number of such a part comes with it, and does not roll.
  const number = await openPage(
    early(stats("148")).replace('data-part="a"', '$& data-load="loading"'),
    { motion: true },
  );
  assert.equal(await number.locator(".roll").count(), 0);
  const all = await load(number, "");
  assert.deepEqual(all, [{ name: "value", from: 0, to: 200 }]);
  assert.equal(await number.locator(".roll").count(), 0);
});

test("a real print shows the end of each draw", async () => {
  const chart = chartPage('data-chart="bars"', [">A"], rows(6, wave));
  const more = chart.match(/<figure[^]*<\/figure>/)[0];
  const html = chart.replace(
    "</figure>",
    `$&${"<p>After</p>".repeat(60)}${more}`,
  );
  const tab = await openPage(counted(plotted(below(html))), {
    motion: true,
    stopped: true,
  });
  // The first chart draws, and the second one waits.
  await stopAt(tab, 200, ".chart");
  await tab.evaluate(() => {
    globalThis.onPaper = [];
    // After each listener of the kit, as the last one of the page.
    addEventListener("beforeprint", () =>
      onPaper.push(document.getAnimations().length),
    );
  });
  assert.ok((await count(tab)) > 9);
  const before = await calls(tab);
  await tab.pdf();
  assert.deepEqual(await tab.evaluate(() => onPaper), [0]);
  await tab.evaluate(() => frame());
  assert.equal(await count(tab), 0);
  // After paper the waiting chart is there, and it stays.
  const after = await calls(tab);
  assert.ok(after >= before);
  await tab.evaluate(async () => {
    scrollTo(0, document.documentElement.scrollHeight);
    for (let i = 0; i < 4; i++) await frame();
  });
  assert.deepEqual([await count(tab), await calls(tab)], [0, after]);
});

/** Opens a host page with a frame that is as high as its content, as a chat or
    a viewer has it. The frame has another origin. The window of the reader is
    `height` px high, on a screen of `screen` px. */
async function framed(html, height, screen) {
  const text = html.replaceAll("&", "&amp;").replaceAll('"', "&quot;");
  const tab = await openPage(
    `<!doctype html><meta charset="utf-8"><title>Host</title>
    <style>body { margin: 1000px 0 0 } iframe { width: 100%; border: 0 }</style>
    <iframe sandbox="allow-scripts" srcdoc="${text}"></iframe>`,
    { motion: true },
  );
  const session = await tab.context().newCDPSession(tab);
  await session.send("Emulation.setDeviceMetricsOverride", {
    width: 390,
    height,
    deviceScaleFactor: 1,
    mobile: false,
    screenWidth: 390,
    screenHeight: screen,
  });
  const inner = tab.frames().at(-1);
  await inner.waitForFunction(() => document.querySelector(".chart svg"));
  await inner.evaluate(() => document.fonts.ready.then(() => {}));
  const size = await inner.evaluate(
    () => document.documentElement.scrollHeight,
  );
  await tab.evaluate((all) => {
    document.querySelector("iframe").style.height = `${all}px`;
  }, size);
  await inner.waitForFunction((all) => innerHeight === all, size);
  return { tab, inner };
}

test("in a frame as high as its content, a tall part draws when the reader gets to it", async () => {
  const more = chartPage('data-chart="bars"', [">A"], rows(6, wave))
    .match(/<figure[^]*<\/figure>/)[0]
    .replace("<figure ", '<figure id="last" ');
  const end = `${"<p>After</p>".repeat(60)}${more}</main>`;
  const ranked = chartPage('data-chart="hbars"', [">A"], rows(80, wave));
  const pages = {
    "80 ranked bars": [ranked.replace("</main>", end), ".chart"],
    "a table of 100 rows": [
      tablePage(100).replace("</main>", end),
      "table[data-bars]",
    ],
    "a timeline of 60 stops": [
      list("timeline", 60).replace("</main>", end),
      ".timeline",
    ],
  };
  for (const [name, [html, part]] of Object.entries(pages)) {
    const still = await framed(at(early(html), ""), 750, 844);
    const markup = await still.inner.evaluate(() => document.body.outerHTML);
    await still.tab.context().close();
    for (const [height, screen, shown] of [
      [750, 844, 215],
      [300, 844, 215],
      // 35% of a low screen is less than the 160 px.
      [300, 300, 158],
    ]) {
      const why = `${name}, ${height} px on ${screen} px`;
      const { tab, inner } = await framed(plotted(early(html)), height, screen);
      const tall = await inner.evaluate(
        ([selector]) =>
          document.querySelector(selector).getBoundingClientRect().height,
        [part],
      );
      // More than the 2.9 windows of a page that thinks it is all in view.
      assert.ok(tall > 2.9 * height, `${why}: ${tall}`);
      /** Scrolls the host until this many px of the part are in its window, and
          returns the states of the draws of the part. */
      const show = async (selector, px) => {
        const top = await inner.evaluate(
          (each) => document.querySelector(each).getBoundingClientRect().top,
          selector,
        );
        await tab.evaluate(
          ([y, px]) => scrollTo(0, 1000 + y - innerHeight + px),
          [top, px],
        );
        for (let i = 0; i < 5; i++)
          await tab.evaluate(
            () => new Promise((done) => requestAnimationFrame(done)),
          );
        return inner.evaluate((each) => {
          const element = document.querySelector(each);
          const own = document
            .getAnimations()
            .filter(({ effect }) => element.contains(effect.target));
          return [...new Set(own.map((each) => each.playState))];
        }, selector);
      };
      const last = "#last .chart";
      assert.deepEqual(await show(part, -200), ["paused"], why);
      assert.deepEqual(await show(part, 60), ["paused"], why);
      assert.deepEqual(await show(part, shown), ["running"], why);
      assert.deepEqual(await show(last, -100), ["paused"], `${why}: last`);
      assert.deepEqual(await show(last, 170), ["running"], `${why}: last`);
      await inner.evaluate(() =>
        document.getAnimations().forEach((each) => each.finish()),
      );
      await inner.waitForFunction(() => !document.getAnimations().length);
      assert.equal(
        await inner.evaluate(() => document.body.outerHTML),
        markup,
        why,
      );
      await tab.context().close();
    }
  }
});

test("after the first arrival no block arrives", async () => {
  const section = (body, load = "") =>
    `<section class="section"><div class="section-head"><h2>Head</h2></div><div class="section-body"${load}>${body}</div></section>`;
  const page = stats("148").replace(
    /<div data-part[^]*<\/div>/,
    `<header class="hero"><h1>Title</h1></header>
    ${section('<p id="old">Old</p><p id="hid" hidden>Hidden</p>')}
    ${section('<p id="words">Words</p>', ' data-part="a" data-load="failed"')}`,
  );
  /** What each change shows in its first frame: the opacity of the element and
      the number of its animations. */
  const changes = (tab) =>
    tab.evaluate(async () => {
      const [old, hid, words] = ["old", "hid", "words"].map((id) =>
        document.getElementById(id),
      );
      const found = {};
      const look = async (name, element) => {
        // The mutation observers of the kit answer first.
        for (let i = 0; i < 9; i++) await null;
        const { opacity } = getComputedStyle(element);
        found[name] = [opacity, element.getAnimations().length];
      };
      const next = Object.assign(document.createElement("p"), {
        textContent: "New",
      });
      old.replaceWith(next);
      await look("a new block in the place of the old one", next);
      const added = next.cloneNode(true);
      next.after(added);
      await look("one more block", added);
      hid.hidden = false;
      await look("a block that was hidden", hid);
      delete words.parentElement.dataset.load;
      await look("a part that failed before", words);
      return found;
    });
  const there = {
    "a new block in the place of the old one": ["1", 0],
    "one more block": ["1", 0],
    "a block that was hidden": ["1", 0],
    "a part that failed before": ["1", 0],
  };
  const sheets = (tab) =>
    tab.evaluate(async () => {
      for (let i = 0; i < 9; i++) await null;
      return document.adoptedStyleSheets.length;
    });
  const hold = `<script>addEventListener("DOMContentLoaded", () => {
    globalThis.first = document.getAnimations();
    for (const each of first) each.pause();
  }, { capture: true });</script>`;
  const held = page.replace("<script defer", `${hold}$&`);

  // Each block of the load ends, or something ends it.
  for (const end of ["finish", "cancel"]) {
    const tab = await openPage(held, { motion: true });
    const names = () =>
      tab.evaluate(() => first.map((each) => each.animationName));
    assert.deepEqual(await names(), Array(4).fill("arrive"));
    assert.equal(await sheets(tab), 0, "it arrives");
    await tab.evaluate((act) => first.slice(1).forEach((a) => a[act]()), end);
    assert.equal(await sheets(tab), 0, "one block still arrives");
    await tab.evaluate((act) => first[0][act](), end);
    assert.equal(await sheets(tab), 1, end);
    assert.deepEqual(await changes(tab), there, end);
    assert.equal(await tab.locator("[style]").count(), 0);
    await tab.context().close();
  }

  // The script comes after the arrival.
  const [script] = page.match(/<script defer[^]*?<\/script>/);
  const late = await openPage(page.replace(script, ""), { motion: true });
  await late.waitForFunction(() => !document.getAnimations().length);
  await late.addScriptTag({ url: KIT_JS });
  assert.equal(await sheets(late), 1);
  assert.deepEqual(await changes(late), there, "a late script");

  // A reader who wants motion later gets no arrival either.
  const calm = await openPage(page);
  await calm.emulateMedia({ reducedMotion: "no-preference" });
  assert.equal(await count(calm), 0);
  assert.deepEqual(await changes(calm), there, "motion later");
});

test("a part that loads draws what the reader can see", async () => {
  const chart = chartPage('data-chart="bars"', [">A"], rows(6, wave)).replace(
    "<figure ",
    '<figure data-part="a" data-load="loading" ',
  );
  /** Loads the part, and gives the first start and the marks of each move. */
  const load = (tab) =>
    tab.evaluate(async () => {
      delete document.querySelector("[data-part]").dataset.load;
      for (let i = 0; i < 9; i++) await null;
      return document.getAnimations().map(({ effect }) => ({
        name: effect.target.getAttribute("class"),
        from: effect.getTiming().delay,
      }));
    });
  // Nobody saw it load, so its chart does not wait for a fade.
  const under = await openPage(plotted(below(chart)), { motion: true });
  const bars = (await load(under)).filter(({ name }) => name === "bar");
  assert.deepEqual(
    bars.map(({ from }) => from),
    [0, 30, 60, 90, 120, 150],
  );
  await under.context().close();

  // Only the words in the window fade in.
  const words = stats("148")
    .replace('data-part="a"', '$& data-load="loading"')
    .replace(
      "</dl>",
      `$&<p class="claim">Seen</p>${"<p>Between</p>".repeat(60)}<p class="claim">Not seen</p>`,
    );
  const part = await openPage(words, { motion: true });
  const names = (await load(part)).map(({ name }) => name);
  assert.deepEqual(names, ["value", "claim"]);
});

test("a chart draws at each load, also after paper ended its wait", async () => {
  const html = chartPage('data-chart="bars"', [">A"], rows(6, wave)).replace(
    "<figure ",
    '<figure data-part="a" ',
  );
  const tab = await openPage(plotted(below(html)), { motion: true });
  const states = await tab.evaluate(async () => {
    const part = document.querySelector("[data-part]");
    dispatchEvent(new Event("beforeprint"));
    dispatchEvent(new Event("afterprint"));
    part.scrollIntoView({ block: "center" });
    for (let i = 0; i < 4; i++) await frame();
    const found = [document.getAnimations().length];
    part.dataset.load = "loading";
    await frame();
    delete part.dataset.load;
    // The page does not move now, so only a new observation starts the draw.
    for (let i = 0; i < 6; i++) await frame();
    const bar = document.querySelector(".bar").getAnimations()[0];
    return [...found, bar?.playState];
  });
  assert.deepEqual(states, [0, "running"]);
});
