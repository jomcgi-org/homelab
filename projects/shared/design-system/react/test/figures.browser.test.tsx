// Figures in ready HTML beside the same figures as parts of React. Both pages get
// the same mouse, finger and keys.
import { renderToStaticMarkup, renderToString } from "react-dom/server";
import { expect, test } from "vitest";
import {
  APP,
  buildLive,
  drawingsOf,
  finger,
  keep,
  KIT,
  LIVE,
  openPage,
  pageOf,
  type Point,
  type Theme,
} from "./browser.ts";
import type { Live } from "./live.tsx";
import { type Drawing, storyMarkup, TABLES } from "./parts.tsx";
import {
  type Chart,
  Figures,
  NAMES,
  ReadyPage,
  type ReadyProps,
} from "./ready-page.tsx";

declare const live: Live;
type Page = Awaited<ReturnType<typeof openPage>>;

const htmlOf = (...charts: Chart[]) =>
  renderToStaticMarkup(<Figures charts={charts} />);
const HTML = htmlOf(...NAMES);
/** The charts of the kit, as its script draws them. */
const kitCharts = () =>
  drawingsOf(pageOf(KIT.css, storyMarkup(TABLES), KIT.js));

const open = (options: object = {}, parts = LIVE) =>
  openPage(pageOf(parts.css + APP, "", parts.js), options);
const show = (page: Page, props: ReadyProps) =>
  page.evaluate((given) => live.ready(given), props);
/** A page of ready HTML, and the same page of parts. */
async function openBoth(options: object = {}, level?: ReadyProps["level"]) {
  const [ready, parts] = [await open(options), await open(options)];
  await show(ready, { level, html: HTML });
  await show(parts, { level, parts: NAMES });
  return { ready, parts };
}
const close = (...pages: Page[]) =>
  Promise.all(pages.map((page) => page.context().close()));

/** Runs in a page: all that it shows and says. */
const stateOf = () => ({
  html: document.querySelector("main")!.innerHTML,
  said: document.querySelector("body > .chart-status")?.textContent,
  focus: [...document.querySelectorAll(".chart-plot")].indexOf(
    document.activeElement!,
  ),
});
/** Runs in a page: the chart with an answer, and what a held one says. */
const answerOf = () => ({
  at: [...document.querySelectorAll(".chart")].flatMap((chart, i) =>
    chart.querySelector(".scrub") || chart.matches("[data-scrub]") ? [i] : [],
  ),
  said: document.querySelector("body > .chart-status")?.textContent ?? "",
});
const NONE = { at: [], said: "" };

/** Brings a chart into view, and gives the place of a row of it, or a place on its
 * claim. */
async function placesOf(page: Page, at: number) {
  const box = await page.evaluate((nth) => {
    const chart = document.querySelectorAll(".chart")[nth]!;
    chart.scrollIntoView({ block: "center", behavior: "instant" });
    const { left, top } = chart.querySelector("svg")!.getBoundingClientRect();
    const claim = chart.closest("figure")!.querySelector(".claim")!;
    return { left, top, claim: claim.getBoundingClientRect().top };
  }, at);
  return (row: number | "claim"): Point =>
    row === "claim"
      ? { x: box.left + 9, y: box.claim + 9 }
      : NAMES[at] === "ranked"
        ? { x: box.left + 20, y: box.top + 50 * row + 25 }
        : { x: box.left + 80 * row + 40, y: box.top + 100 };
}
const OUTSIDE: Point = { x: 1, y: 4 };

for (const width of [390, 1360])
  for (const theme of ["light", "dark"] as Theme[])
    test(`ready HTML has the pictures of the parts, ${width} px, ${theme}`, async () => {
      const { ready, parts } = await openBoth({ width, theme });
      for (const at of NAMES.keys()) {
        const pictures: Record<string, Buffer[]> = { rest: [], peek: [] };
        pictures.hold = [];
        for (const page of [ready, parts]) {
          const { x, y } = (await placesOf(page, at))(1);
          expect(await page.evaluate(answerOf)).toEqual(NONE);
          pictures.rest!.push(await page.screenshot());
          await page.mouse.move(x, y);
          expect(await page.evaluate(answerOf)).toEqual({ at: [at], said: "" });
          pictures.peek!.push(await page.screenshot());
          await page.mouse.click(x, y);
          expect((await page.evaluate(answerOf)).said).not.toBe("");
          pictures.hold!.push(await page.screenshot());
          await page.keyboard.press("Escape");
          await page.mouse.move(OUTSIDE.x, OUTSIDE.y);
        }
        for (const [state, [first, second]] of Object.entries(pictures)) {
          const name = `ready-${NAMES[at]}-${state}-${width}-${theme}`;
          keep(name, first!);
          keep(`${name}-parts`, second!);
          expect(first!.equals(second!), `${name} differs`).toBe(true);
        }
      }
      await close(ready, parts);
    });

for (const width of [390, 1360])
  test(`the same steps give the answers of the parts, ${width} px`, async () => {
    const { ready, parts } = await openBoth({ width });
    let shown = 0;
    /** Does a step on the two pages, and compares all that they show. */
    const both = async (what: string, step: (page: Page) => Promise<void>) => {
      await step(ready);
      await step(parts);
      const state = await ready.evaluate(stateOf);
      expect(state, what).toEqual(await parts.evaluate(stateOf));
      shown += Number(state.html.includes("data-scrub"));
    };
    await both("at rest", async () => {});
    for (const [at, name] of NAMES.entries()) {
      const [place] = await Promise.all([
        placesOf(ready, at),
        placesOf(parts, at),
      ]);
      const move = (row: number) => (page: Page) =>
        page.mouse.move(place(row).x, place(row).y);
      const click = (row: number) => (page: Page) =>
        page.mouse.click(place(row).x, place(row).y);
      const touch =
        (...places: (Point | "cancel" | null)[]) =>
        (page: Page) =>
          finger(page, ...places);
      await both(`${name}: a mouse peeks`, move(0));
      await both(`${name}: the next row`, move(1));
      await both(`${name}: a click holds`, click(2));
      await both(`${name}: no peek`, move(1));
      await both(`${name}: a click on the held row`, click(2));
      await both(`${name}: a click`, click(1));
      const { x, y } = place("claim");
      await both(`${name}: a click outside`, (page) => page.mouse.click(x, y));
      await both(`${name}: a tap`, touch(place(1), null));
      await both(`${name}: a drag`, touch(place(0), place(1), place(2), null));
      await both(`${name}: a lost drag`, touch(place(0), place(1), "cancel"));
      await both(`${name}: a tap outside`, touch({ x, y }, null));
      await both(`${name}: the focus`, (page) =>
        page.locator(".chart-plot").nth(at).focus(),
      );
      // An arrow that the chart does not take scrolls the page.
      const [on, back] =
        name === "ranked"
          ? (["ArrowDown", "ArrowUp"] as const)
          : (["ArrowRight", "ArrowLeft"] as const);
      for (const key of [
        ...["Home", on, on, "End", back, "Escape"],
        ...[back, back, "Home", on, "Tab"],
      ])
        await both(`${name}: ${key}`, (page) => page.keyboard.press(key));
    }
    expect(shown).toBeGreaterThan(45);
    await close(ready, parts);
  });

/** Runs in a page: each animation, with its mark, its strokes and its times. */
const drawOf = () => {
  const all = [...document.querySelectorAll("main *")];
  return document.getAnimations().map((animation) => {
    const effect = animation.effect as KeyframeEffect;
    return {
      mark: all.indexOf(effect.target!),
      frames: effect.getKeyframes(),
      timing: effect.getTiming(),
      state: animation.playState,
    };
  });
};
/** Counts each animation that starts after this. */
const count = (page: Page) =>
  page.evaluate(() => {
    const { animate } = Element.prototype;
    const all = globalThis as unknown as { started: number };
    all.started = 0;
    Element.prototype.animate = function (...given) {
      all.started += 1;
      return animate.apply(this, given);
    };
  });
const started = (page: Page) =>
  page.evaluate(() => (globalThis as unknown as { started: number }).started);
const moving = (page: Page) =>
  page.evaluate(() => document.getAnimations().length);
/** Scrolls until this share of a chart is in the window, and gives the states of
 * its animations when the browser told it. */
const showShare = (page: Page, at: number, share: number) =>
  page.evaluate(
    async ([nth, part]) => {
      const chart = document.querySelectorAll(".chart")[nth!]!;
      const { top, height } = chart.getBoundingClientRect();
      scrollBy(0, top + height * part! - innerHeight);
      for (let i = 0; i < 4; i += 1)
        await new Promise((done) => requestAnimationFrame(done));
      return [
        ...new Set(
          document
            .getAnimations()
            .filter(({ effect }) =>
              chart.contains((effect as KeyframeEffect).target),
            )
            .map(({ playState }) => playState),
        ),
      ];
    },
    [at, share],
  );
const settled = (page: Page) =>
  page.waitForFunction(() => document.getAnimations().length === 0);

test("each figure draws once, with the strokes of the parts", async () => {
  const kit = await kitCharts();
  expect(kit).toHaveLength(3);
  for (const charts of [NAMES, kit] as Chart[][]) {
    const [ready, parts] = [
      await open({ motion: true }),
      await open({ motion: true }),
    ];
    const props = { level: "plotted", below: true } as const;
    await show(ready, { ...props, html: htmlOf(...charts) });
    await show(parts, { ...props, parts: charts });
    const waiting = await ready.evaluate(drawOf);
    expect(waiting.length).toBeGreaterThan(10);
    expect(new Set(waiting.map(({ state }) => state))).toEqual(
      new Set(["paused"]),
    );
    const byMark = (draw: typeof waiting) =>
      draw.toSorted((a, b) => a.mark - b.mark);
    expect(byMark(waiting)).toEqual(byMark(await parts.evaluate(drawOf)));

    await count(ready);
    for (const at of charts.keys()) {
      expect(await showShare(ready, at, 0.33)).toEqual(["paused"]);
      expect(await showShare(ready, at, 0.37)).toContain("running");
    }
    await settled(ready);
    for (const at of [...charts.keys()].reverse())
      await showShare(ready, at, 1);
    await ready.evaluate(() => scrollTo(0, 0));
    for (const at of charts.keys())
      expect(await showShare(ready, at, 1)).toEqual([]);
    expect(await started(ready)).toBe(0);
    await close(ready, parts);
  }
});

test("a press ends the draw of its figure, and then the figure answers", async () => {
  const page = await open({ motion: true });
  await show(page, { level: "plotted", html: HTML });
  const presses = [
    ({ x, y }: Point) => page.mouse.click(x, y),
    (place: Point) => finger(page, place, null),
    () => page.locator(".chart-plot").nth(2).press("Home"),
  ];
  for (const [at, press] of presses.entries()) {
    const place = await placesOf(page, at);
    await page.waitForFunction(() =>
      document.getAnimations().some((each) => each.playState === "running"),
    );
    // The draw would end by itself, so it stands still.
    await page.evaluate(() => {
      for (const each of document.getAnimations()) each.playbackRate = 0.001;
    });
    const before = await moving(page);
    await press(place(1));
    expect(await moving(page)).toBeLessThan(before);
    expect((await page.evaluate(answerOf)).at).toEqual([at]);
  }
  expect(await moving(page)).toBe(0);
  await close(page);
});

test.each([
  ["at Quiet", "quiet", true],
  ["with no level", undefined, true],
  ["with less motion", "plotted", false],
] as const)("nothing draws %s, and it answers", async (_, level, motion) => {
  const page = await open({ motion });
  await count(page);
  await show(page, { level, html: HTML });
  for (const at of NAMES.keys()) {
    const { x, y } = (await placesOf(page, at))(1);
    await page.mouse.click(x, y);
    expect((await page.evaluate(answerOf)).at).toEqual([at]);
  }
  expect([await started(page), await moving(page)]).toEqual([0, 0]);
  await close(page);
});

test("the HTML of the server is whole, and what the reader saw stays", async () => {
  const drawn = async (props: ReadyProps) => {
    const html = pageOf(
      LIVE.css + APP,
      renderToString(<ReadyPage {...props} />),
      LIVE.js,
    );
    const page = await openPage(html, { motion: true });
    await page.waitForFunction(
      () => performance.getEntriesByName("first-contentful-paint").length > 0,
    );
    const before = await page.screenshot();
    await count(page);
    await page.evaluate(async (given) => {
      live.hydrateReady(given);
      for (let i = 0; i < 6; i += 1)
        await new Promise((done) => requestAnimationFrame(done));
    }, props);
    return { page, html, before };
  };
  const seen = await drawn({ level: "plotted", html: htmlOf("lines") });
  expect(await started(seen.page)).toBe(0);
  expect((await seen.page.screenshot()).equals(seen.before)).toBe(true);
  const still = await openPage(seen.html, { script: false });
  expect((await still.screenshot()).equals(seen.before)).toBe(true);
  expect(await still.locator("main").innerText()).toContain(
    "Rounds a year ago",
  );
  // The next post is new, also in a page that the server made.
  await show(seen.page, { level: "plotted", html: htmlOf("columns") });
  await seen.page.evaluate(() => Promise.resolve());
  expect(await moving(seen.page)).toBeGreaterThan(0);

  const below = await drawn({ level: "plotted", below: true, html: HTML });
  expect(await showShare(below.page, 0, 1)).toContain("running");
  await close(seen.page, still, below.page);
});

/** Runs in a page: which of its three parts peeks or holds. */
function turnsOf() {
  const units = document.querySelector('.chart[data-type="units"]')!;
  const spoken = document.querySelector("body > .chart-status")!.textContent;
  const turns = [...document.querySelectorAll(".chart")].map((chart) => {
    if (chart !== units)
      return chart.querySelector(".scrub") ? (spoken ? "hold" : "peek") : "";
    if (units.querySelector(".unit-clear")) return "hold";
    return units.querySelector(".chart-front")!.childElementCount ? "peek" : "";
  });
  return turns;
}

test("ready HTML, a figure and a unit plot share one answer", async () => {
  for (const width of [390, 1360]) {
    const page = await open({ width });
    await page.setViewportSize({ width, height: 3400 });
    await page.evaluate(
      (html) => live.ready({ html, parts: ["columns"] }, { count: 400 }),
      htmlOf("columns"),
    );
    const boxes = await page.locator(".chart-plot").evaluateAll((all) =>
      all.map((plot) => {
        const { left, top } = plot.getBoundingClientRect();
        return { left, top };
      }),
    );
    expect(boxes).toHaveLength(3);
    const places = boxes.map(({ left, top }, at) =>
      at < 2 ? { x: left + 40, y: top + 100 } : { x: left + 4, y: top + 4 },
    );
    const only = (at: number, turn: string) =>
      [0, 1, 2].map((each) => (each === at ? turn : ""));
    const turns = () => page.evaluate(turnsOf);
    const holds = [
      ({ x, y }: Point) => page.mouse.click(x, y),
      (place: Point) => finger(page, place, null),
      (_: Point, at: number) =>
        page.locator(".chart-plot").nth(at).press("Home"),
    ];
    for (const hold of holds)
      for (const from of [0, 1, 2])
        for (const to of [0, 1, 2]) {
          if (from === to) continue;
          const what = `${width} px, from ${from} to ${to}`;
          await hold(places[from]!, from);
          expect(await turns(), what).toEqual(only(from, "hold"));
          // No part peeks while one holds.
          await page.mouse.move(places[to]!.x + 1, places[to]!.y);
          expect(await turns(), what).toEqual(only(from, "hold"));
          await hold(places[to]!, to);
          expect(await turns(), what).toEqual(only(to, "hold"));
          await page.keyboard.press("Escape");
          await page.mouse.move(OUTSIDE.x, OUTSIDE.y);
          expect(await turns(), what).toEqual(["", "", ""]);
        }
    for (const [at, { x, y }] of places.entries()) {
      await page.mouse.move(x, y);
      expect(await turns()).toEqual(only(at, "peek"));
    }
    await close(page);
  }
});

/** The listeners that the browser has on what an expression gives. */
async function listenersOn(page: Page, ...expressions: string[]) {
  const cdp = await page.context().newCDPSession(page);
  const all = [];
  for (const expression of expressions) {
    const { result } = await cdp.send("Runtime.evaluate", { expression });
    const { listeners } = await cdp.send("DOMDebugger.getEventListeners", {
      objectId: result.objectId!,
    });
    all.push(listeners.map(({ type }) => type).toSorted());
  }
  await cdp.detach();
  return all;
}
const PAGE = ["document", "window"];

test("new HTML: the old figures let go, and the new ones draw and answer", async () => {
  const page = await open({ motion: true });
  await show(page, { level: "plotted" });
  const before = await listenersOn(page, ...PAGE);
  await show(page, { level: "plotted", html: HTML });
  const taken = await listenersOn(page, ...PAGE);
  await page.evaluate(() => {
    const all = globalThis as unknown as { old: Element[]; refs: unknown[] };
    all.old = [...document.querySelectorAll(".chart-plot")];
    all.refs = [...document.querySelectorAll("figure")].map(
      (figure) => new WeakRef(figure),
    );
  });
  const old = ["old[0]", "old[1]", "old[2]"];
  for (const types of await listenersOn(page, ...old))
    expect(types).toContain("pointerdown");
  await page.locator(".chart-plot").first().press("End");
  expect((await page.evaluate(answerOf)).said).toContain("Week 52");

  // The third figure of the first HTML still waits for its draw.
  await show(page, { level: "plotted", html: htmlOf("ranked", "columns") });
  expect(await listenersOn(page, ...old)).toEqual([[], [], []]);
  expect(await page.evaluate(answerOf)).toEqual(NONE);
  expect(await moving(page)).toBeGreaterThan(0);
  const now = await listenersOn(page, ...PAGE);
  expect(now[0]!.length).toBeLessThan(taken[0]!.length);
  // The browser can take the old figures away, so nothing holds them.
  await page.evaluate(() => {
    (globalThis as unknown as { old: Element[] }).old = [];
  });
  const cdp = await page.context().newCDPSession(page);
  await expect
    .poll(async () => {
      await cdp.send("HeapProfiler.collectGarbage");
      return page.evaluate(
        () =>
          (globalThis as unknown as { refs: WeakRef<Element>[] }).refs.filter(
            (ref) => ref.deref(),
          ).length,
      );
    })
    .toBe(0);

  for (const at of [0, 1]) {
    await page.locator(".chart-plot").nth(at).press("Home");
    expect((await page.evaluate(answerOf)).at).toEqual([at]);
  }
  await show(page, { level: "plotted" });
  expect(await listenersOn(page, ...PAGE)).toEqual(before);
  expect(await page.locator("body > .chart-status").count()).toBe(0);
  await close(page);
});

test("a render with the same HTML keeps the held answer", async () => {
  const page = await open();
  await show(page, { html: HTML });
  await page.locator(".chart-plot").first().press("End");
  const held = await page.evaluate(stateOf);
  await show(page, { html: HTML });
  expect(await page.evaluate(stateOf)).toEqual(held);
  await close(page);
});

/** Ready HTML with one figure that misses a thing of the contract, and what the
 * console of a developer says about it. */
const FAULTS: [string, string, string][] = [
  ["no frame", htmlOf("ranked").replace('class="chart"', ""), "no div.chart"],
  [
    "no table",
    htmlOf("ranked").replace(/<table.*<\/table>/, ""),
    "no table with a row in its tbody",
  ],
  [
    "no rows",
    htmlOf("ranked").replaceAll(" data-index=", " data-place="),
    "no svg element with data-mark and data-index",
  ],
  [
    "a line that is no path",
    htmlOf("lines").replace(/<path[^>]*>/, '<g data-mark="line">'),
    'data-mark="line" on a g',
  ],
  [
    "a mark in the table",
    htmlOf("ranked").replace("<tbody><tr>", '<tbody><tr data-mark="row">'),
    'data-mark="row" on a tr',
  ],
];

test("a figure that misses a thing stays whole and makes no error", async () => {
  const [app, developer] = [LIVE, await buildLive("development")];
  for (const parts of [app, developer])
    for (const [what, html, words] of FAULTS) {
      const page = await open({ motion: true }, parts);
      const said: string[] = [];
      page.on("pageerror", ({ message }) => said.push(message));
      page.on("console", (message) => said.push(message.text()));
      const props = { level: "plotted", html: html + HTML } as const;
      await show(page, props);
      const figure = page.locator("figure").first();
      const expected = await page.evaluate((given) => {
        const place = document.createElement("div");
        place.innerHTML = given;
        return place.firstElementChild!.outerHTML;
      }, html);
      const outer = () => figure.evaluate((each) => each.outerHTML);
      const draws = () =>
        figure.evaluate((each) => each.getAnimations({ subtree: true }).length);
      expect(await outer(), what).toBe(expected);
      expect(await draws(), what).toBe(0);
      const { x, y } = (await figure.locator("svg").boundingBox())!;
      await page.mouse.click(x + 20, y + 25);
      expect(await outer(), what).toBe(expected);
      // The figures after it answer, and more HTML does not say it again.
      await page.locator(".chart-plot").last().press("Home");
      expect((await page.evaluate(answerOf)).said).toMatch(/^Conflicts/);
      await figure.evaluate((each) => each.after("More"));
      const lines = said.filter((line) => line.includes(words));
      expect(lines, what).toEqual(
        parts === app
          ? []
          : [
              expect.stringMatching(
                /^useFigures: ".+" does not draw or answer/,
              ),
            ],
      );
      if (parts === app) expect(said, what).toEqual([]);
      await close(page);
    }
});

test("a chart of the kit without named marks draws and does not answer", async () => {
  const [chart] = (await kitCharts()) as [Drawing];
  const page = await open({ motion: true }, await buildLive("development"));
  const said: string[] = [];
  page.on("console", (message) => said.push(message.text()));
  await show(page, { level: "plotted", html: htmlOf(chart) });
  expect(await showShare(page, 0, 1)).toContain("running");
  await settled(page);
  const plot = page.locator(".chart-plot");
  await plot.press("Home");
  await plot.click();
  expect(await page.evaluate(answerOf)).toEqual(NONE);
  expect(said.filter((line) => line.startsWith("useFigures"))).toEqual([
    'useFigures: "Chart 1 of the kit" does not answer. It has no svg element with data-mark and data-index.',
  ]);
  await close(page);
});

test("a figure that gets its marks later draws and answers then", async () => {
  const page = await open({ motion: true });
  const [, svg = ""] = /(<svg.*<\/svg>)/.exec(htmlOf("columns"))!;
  await show(page, {
    level: "plotted",
    html: htmlOf("columns").replace(svg, ""),
  });
  expect(await page.locator("[tabindex]").count()).toBe(0);
  await page.evaluate(async (markup) => {
    document.querySelector("table")!.insertAdjacentHTML("beforebegin", markup);
    await Promise.resolve();
  }, svg);
  expect(await moving(page)).toBeGreaterThan(0);
  await page.locator(".chart-plot").press("Home");
  expect((await page.evaluate(answerOf)).said).toContain("Week 49");
  await close(page);
});

test("in the strict mode of React each figure has its listeners once", async () => {
  const page = await open({ motion: true }, await buildLive("development"));
  const strict = (props: ReadyProps) =>
    page.evaluate((given) => live.strictReady(given), props);
  await strict({ level: "plotted" });
  const before = await listenersOn(page, ...PAGE);
  await strict({ level: "plotted", html: htmlOf("columns") });
  const [plot] = await listenersOn(
    page,
    'document.querySelector(".chart-plot")',
  );
  expect(plot!.length).toBeGreaterThan(0);
  expect(new Set(plot).size).toBe(plot!.length);
  // One draw, and not two.
  const marks = (await page.evaluate(drawOf)).map(({ mark }) => mark);
  expect(marks.length).toBeGreaterThan(0);
  expect(new Set(marks).size).toBe(marks.length);
  await page.locator(".chart-plot").press("Home");
  expect((await page.evaluate(answerOf)).said).toContain("Week 49");
  await strict({ level: "plotted" });
  expect(await listenersOn(page, ...PAGE)).toEqual(before);
  expect(await page.locator("body > .chart-status").count()).toBe(0);
  await close(page);
});

test("the hook writes no style into the markup", async () => {
  // The style of the page is there before the policy, and nothing after it.
  const page = await openPage(
    pageOf(LIVE.css + APP, "", LIVE.js).replace(
      "</head>",
      `<meta http-equiv="Content-Security-Policy" content="style-src 'none'"></head>`,
    ),
    { motion: true },
  );
  const refused: string[] = [];
  page.on("console", (message) => refused.push(message.text()));
  await show(page, { level: "plotted", html: HTML });
  const styles = () =>
    page.evaluate(
      () =>
        document.querySelectorAll(
          ".page > div [style], main style, body > [style]",
        ).length,
    );
  for (const at of NAMES.keys()) {
    expect(await showShare(page, at, 1)).toContain("running");
    expect(await styles()).toBe(0);
    await page.locator(".chart-plot").nth(at).press("End");
    expect(await styles()).toBe(0);
  }
  expect(refused).toEqual([]);
  await close(page);
});
