// A story page: its picture beside the one of the kit, and the draw of a figure.
import { renderToString } from "react-dom/server";
import { expect, test } from "vitest";
import { HARD } from "../../kit/test/hard-charts.mjs";
import {
  APP,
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
import {
  countMarkup,
  type Drawing,
  type Marked,
  meterMarkup,
  pairMarkup,
  Scene,
  type SceneProps,
  storyMarkup,
  TABLES,
} from "./parts.tsx";

declare const live: Live;
type Page = Awaited<ReturnType<typeof openPage>>;

const chartMarkup = ({ type, html }: Drawing) =>
  `<div class="chart" data-type="${type}">${html}</div>`;

/** The picture of a page of the app that shows the story. */
async function storyOf(charts: Drawing[], options: object, css = "") {
  const page = await openPage(
    pageOf(LIVE.css + APP + css, "", LIVE.js),
    options,
  );
  await page.evaluate((drawings) => live.story(drawings), charts);
  const picture = await page.screenshot({ fullPage: true });
  await page.context().close();
  return picture;
}

for (const width of [390, 1360])
  for (const theme of ["light", "dark"] as Theme[])
    test(`a story has the picture of the kit, ${width} px, ${theme}`, async () => {
      const options = { width, theme };
      const charts = await drawingsOf(
        pageOf(KIT.css, storyMarkup(TABLES), KIT.js),
        options,
      );
      expect(charts).toHaveLength(3);
      const plain = await openPage(
        pageOf(KIT.css, storyMarkup(charts.map(chartMarkup))),
        options,
      );
      const picture = await plain.screenshot({ fullPage: true });
      await plain.context().close();
      const parts = await storyOf(charts, options);
      keep(`story-kit-${width}-${theme}`, picture);
      keep(`story-react-${width}-${theme}`, parts);
      expect(parts.equals(picture), "the two pictures differ").toBe(true);

      // The comparison sees one changed value.
      const other = await storyOf(charts, options, ".stats { opacity: 0.99; }");
      expect(other.equals(picture)).toBe(false);
    });

test("a script sets the letter of the sheet, and only when it is not A", async () => {
  const page = await openPage(pageOf(LIVE.css + APP, "", LIVE.js));
  const letterOf = (sheet?: string) =>
    page.evaluate((letter) => {
      live.story([], letter);
      const root = document.querySelector(".page") as HTMLElement;
      return [
        getComputedStyle(root).getPropertyValue("--sheet"),
        root.style.getPropertyValue("--sheet"),
      ];
    }, sheet);
  expect(await letterOf()).toEqual(['"A"', ""]);
  expect(await letterOf("C")).toEqual(['"C"', '"C"']);
  expect(await letterOf("A")).toEqual(['"A"', ""]);
  await page.context().close();
});

/** Each animation of a chart in the page: its mark, its frames and its times. */
const strokesIn = (page: Page, part = ".chart") =>
  page.evaluate((selector) => {
    const chart = document.querySelector(selector) as HTMLElement;
    const marks = [...chart.querySelectorAll("*")];
    return document
      .getAnimations()
      .map((animation) => {
        const effect = animation.effect as KeyframeEffect;
        const { delay, duration, easing } = effect.getTiming();
        return {
          mark: marks.indexOf(effect.target as Element),
          state: animation.playState,
          delay: Number(delay),
          duration: Number(duration),
          easing: String(easing),
          frames: JSON.stringify(effect.getKeyframes()),
        };
      })
      .filter(({ mark }) => mark >= 0);
  }, part);
type Strokes = Awaited<ReturnType<typeof strokesIn>>;

const NUMBER = /-?\d+(?:\.\d+)?(?:e-?\d+)?/g;
/** The largest difference between the numbers of two texts, or Infinity when
 * their words differ. */
function farOf(one: string, two: string) {
  if (one.replace(NUMBER, "0") !== two.replace(NUMBER, "0")) return Infinity;
  const others = [...two.matchAll(NUMBER)];
  return Math.max(
    0,
    ...[...one.matchAll(NUMBER)].map(([number], i) =>
      Math.abs(Number(number) - Number(others[i]?.[0])),
    ),
  );
}

/** A table with many rows, in the form of a page of `HARD`. */
const many = (type: string, count: number) =>
  (HARD["a long name over columns"] as string)
    .replace('data-chart="bars"', `data-chart="${type}"`)
    .replace(
      /<tbody>.*<\/tbody>/s,
      `<tbody>${Array.from(
        { length: count },
        (_, i) =>
          `<tr data-at="${new Date(Date.UTC(2026, 0, 1 + i)).toISOString().slice(0, 10)}"><th>Row ${i + 1}</th><td>${20 + ((i * 7) % 23)}</td></tr>`,
      ).join("")}</tbody>`,
    );

test.each([
  ...Object.entries(HARD as Record<string, string>),
  ["a line of 60 rows", many("line", 60)],
  ["a line of 300 rows", many("line", 300)],
  ["60 columns", many("bars", 60)],
  ["120 ranked bars", many("hbars", 120)],
] as [string, string][])(
  "a figure has the strokes of the kit: %s",
  async (_, html) => {
    const kitPage = await openPage(
      html
        .replace("<html ", '<html data-motion="plotted" ')
        .replace('<main class="page">', '$&<p style="height: 1500px"></p>'),
      { motion: true },
    );
    await kitPage.waitForFunction(() => document.getAnimations().length > 0);
    const wanted: Strokes = await strokesIn(kitPage);
    const [chart] = await kitPage.evaluate(() =>
      [...document.querySelectorAll<HTMLElement>(".chart")].map((each) => ({
        type: each.dataset.type ?? "",
        html: each.innerHTML,
      })),
    );
    await kitPage.context().close();

    const page = await scene({ level: "plotted", below: true, chart });
    const own = await strokesIn(page);
    await page.context().close();
    expect(own.length).toBeGreaterThan(0);
    expect(own.length).toBeLessThanOrEqual(100);
    const inOrder = (strokes: Strokes) =>
      strokes.toSorted((a, b) => a.mark - b.mark);
    const [one, two] = [inOrder(own), inOrder(wanted)];
    expect(one.map(({ mark }) => mark)).toEqual(two.map(({ mark }) => mark));
    one.forEach((stroke, i) => {
      const { delay, duration, frames, easing, state } = two[i]!;
      expect(stroke).toMatchObject({ duration, easing, state });
      expect(stroke.delay + stroke.duration).toBeLessThanOrEqual(1000.5);
      expect(Math.abs(stroke.delay - delay), "the delay").toBeLessThan(1);
      expect(farOf(stroke.frames, frames), stroke.frames).toBeLessThan(1);
    });
  },
);

/** Opens the app with nothing in it. */
const openApp = (options = {}) =>
  openPage(pageOf(LIVE.css + APP, "", LIVE.js), { motion: true, ...options });
/** Shows one figure in the app, and returns the states of the animations that
 * stand before the next paint. */
const show = (page: Page, props: SceneProps) =>
  page.evaluate(async (given) => {
    live.scene(given);
    // The observers answer in this task.
    await Promise.resolve();
    return [
      ...new Set(document.getAnimations().map(({ playState }) => playState)),
    ];
  }, props);
/** Opens the app with one figure. */
async function scene(props: SceneProps, options = {}) {
  const page = await openApp(options);
  await show(page, props);
  return page;
}
/** The states of the animations, once each. */
const states = (page: Page) =>
  page.evaluate(() => [
    ...new Set(document.getAnimations().map(({ playState }) => playState)),
  ]);
/** Scrolls until this share of the chart is in the window, waits until the
 * browser told it, and returns the states of the animations. */
const showShare = (page: Page, share: number) =>
  page.evaluate(async (part) => {
    const chart = (document.querySelector(".chart") ??
      document.querySelector(".figure")) as HTMLElement;
    const { top, height } = chart.getBoundingClientRect();
    scrollBy(0, top + height * part - innerHeight);
    for (let i = 0; i < 4; i += 1)
      await new Promise((done) => requestAnimationFrame(done));
    return [
      ...new Set(document.getAnimations().map(({ playState }) => playState)),
    ];
  }, share);
const settled = (page: Page) =>
  page.waitForFunction(() => document.getAnimations().length === 0);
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

const LINE: Drawing[] = [];
/** The line of the story, as the kit draws it. */
async function line(): Promise<Drawing> {
  if (!LINE.length)
    LINE.push(
      ...(await drawingsOf(pageOf(KIT.css, storyMarkup(TABLES), KIT.js))),
    );
  return LINE[0]!;
}

test("a figure draws once, when 35% of its chart is in the window", async () => {
  const chart = await line();
  const page = await scene({ level: "plotted", below: true, chart });
  expect(await states(page)).toEqual(["paused"]);
  // The claim and the source line do not count, as in the kit.
  expect(await showShare(page, 0.34)).toEqual(["paused"]);
  expect(await showShare(page, 0.36)).toContain("running");
  await settled(page);

  await count(page);
  await showShare(page, -2);
  await showShare(page, 1);
  // New data does not draw it again.
  await show(page, {
    level: "plotted",
    below: true,
    chart: { ...chart, html: chart.html.replace("2.6", "2.7") },
  });
  await showShare(page, 1);
  expect(await started(page)).toBe(0);
  expect(await states(page)).toEqual([]);
  await page.context().close();
});

test("a figure that is in view at the start draws once", async () => {
  const page = await openApp();
  expect(await show(page, { level: "plotted", chart: await line() })).toEqual([
    "paused",
  ]);
  expect(await showShare(page, 1)).toContain("running");
  await settled(page);
  await page.context().close();
});

test("a chart that comes later draws once, and never shows whole before it", async () => {
  const page = await scene({ level: "plotted" });
  expect(await showShare(page, 1)).toEqual([]);
  expect(await show(page, { level: "plotted", chart: await line() })).toEqual([
    "paused",
  ]);
  expect(await showShare(page, 1)).toContain("running");
  await settled(page);
  await page.context().close();
});

test("a new drawing during the draw goes on from the same time", async () => {
  const chart = await line();
  const page = await openApp();
  const time = await page.evaluate(
    async ([before, after]) => {
      const now = () =>
        Math.max(
          0,
          ...document.getAnimations().map((each) => Number(each.currentTime)),
        );
      live.scene({ level: "plotted", chart: before });
      while (now() < 200)
        await new Promise((done) => requestAnimationFrame(done));
      const old = document.getAnimations();
      live.scene({ level: "plotted", chart: after });
      await Promise.resolve();
      return {
        kept: document.getAnimations().filter((each) => old.includes(each))
          .length,
        time: now(),
      };
    },
    [chart, { ...chart, html: chart.html.replace("2.6", "2.7") }] as const,
  );
  expect(time.kept).toBe(0);
  expect(time.time).toBeGreaterThanOrEqual(200);
  await settled(page);
  await page.context().close();
});

test.each([0.2, 1])(
  "a press ends the draw before the chart answers, with %s in view",
  async (share) => {
    const page = await scene({
      level: "plotted",
      below: true,
      chart: await line(),
    });
    expect(await showShare(page, share)).not.toEqual([]);
    await page.dispatchEvent(".chart", "pointerdown", { pointerType: "mouse" });
    expect(await page.evaluate(() => live.presses)).toEqual([0]);
    expect(await states(page)).toEqual([]);
    await count(page);
    await showShare(page, 1);
    expect(await started(page)).toBe(0);
    await page.context().close();
  },
);

/** A place on the chart, near its top. */
const onChart = async (page: Page): Promise<Point> => {
  const { x = 0, y = 0 } = (await page.locator(".chart").boundingBox()) ?? {};
  return { x: x + 100, y: y + 20 };
};
/** Puts the draw of a scene at 100 ms, where it stays. */
const hold = (page: Page) =>
  page.evaluate(() => {
    for (const animation of document.getAnimations()) {
      animation.currentTime = 100;
      animation.playbackRate = 0;
    }
  });

test.each([
  ["waits", 0.2],
  ["runs", 1],
])(
  "a finger that scrolls keeps a draw that %s, and a press ends it",
  async (stage, share) => {
    const props = { level: "plotted", below: true, chart: await line() };
    const open = async () => {
      const page = await scene(props as SceneProps);
      await showShare(page, share);
      if (stage === "runs") await hold(page);
      const own = await page.evaluate(() => document.getAnimations().length);
      expect(own).toBeGreaterThan(0);
      return { page, own, ...(await onChart(page)) };
    };
    const left = (page: Page) =>
      page.evaluate(() => document.getAnimations().length);

    const scrolls = await open();
    const { x, y } = scrolls;
    const from = await scrolls.page.evaluate(() => scrollY);
    const ways = [0, 10, 20, 30, 40].map((way) => ({ x, y: y + way }));
    await finger(scrolls.page, ...ways, null);
    expect(await scrolls.page.evaluate(() => scrollY)).toBeLessThan(from);
    expect(await left(scrolls.page)).toBe(scrolls.own);
    await scrolls.page.context().close();

    for (const places of [
      // The lift of a tap, and a sideways drag.
      [{ x, y }, null],
      [0, 10, 20].map((way) => ({ x: x + way, y })),
    ]) {
      const { page } = await open();
      await finger(page, ...places);
      expect(await left(page)).toBe(0);
      await page.context().close();
    }

    // A screen reader sends a click with no pointer.
    const { page } = await open();
    await page.dispatchEvent(".chart", "click");
    expect(await left(page)).toBe(0);
    await page.context().close();
  },
);

test("a mouse that only moves gets its answer after the draw", async () => {
  const page = await scene({
    level: "plotted",
    below: true,
    chart: await line(),
  });
  const moves = () =>
    page.evaluate(() => {
      let seen = 0;
      const chart = document.querySelector(".chart") as HTMLElement;
      const see = () => {
        seen += 1;
      };
      chart.addEventListener("pointermove", see);
      chart.dispatchEvent(
        new PointerEvent("pointermove", {
          bubbles: true,
          pointerType: "mouse",
        }),
      );
      chart.removeEventListener("pointermove", see);
      return seen;
    });
  expect(await moves()).toBe(0);
  expect(await states(page)).toEqual(["paused"]);
  await showShare(page, 1);
  await settled(page);
  expect(await moves()).toBe(1);
  await page.context().close();
});

test("paper ends the draw", async () => {
  const page = await scene({
    level: "plotted",
    below: true,
    chart: await line(),
  });
  await page.evaluate(() => dispatchEvent(new Event("beforeprint")));
  expect(await states(page)).toEqual([]);
  await page.context().close();
});

/** Two numbers in text, a meter and a chart with marks of an app. */
const REST: SceneProps = {
  title: ["1,018", "1,367"],
  meter: 22,
  marks: [
    { mark: "column", x: 20, y: 40 },
    { mark: "value", x: 20, y: 30 },
  ],
};

test.each([
  ["at Quiet", { level: "quiet" }, {}],
  ["with no level", {}, {}],
  ["with less motion", { level: "plotted" }, { motion: false }],
] as [string, SceneProps, object][])(
  "nothing draws %s, and the chart is whole",
  async (_, props, options) => {
    const chart = await line();
    const page = await openApp(options);
    await count(page);
    await show(page, { ...props, ...REST, chart });
    await showShare(page, 1);
    expect(await started(page)).toBe(0);
    expect(await page.evaluate(() => document.getAnimations().length)).toBe(0);
    await page.context().close();
  },
);

test.each([
  ["at Quiet", { level: "quiet" }, true, {}],
  ["with no level", {}, true, {}],
  ["with less motion", { level: "plotted" }, true, { motion: false }],
  ["with no style", { level: "plotted" }, false, {}],
  ["before its draw", { level: "plotted", below: true }, true, {}],
] as [string, SceneProps, boolean, object][])(
  "React removes the parts %s, and nothing fails",
  async (_, props, styled, options) => {
    const chart = await line();
    const page = await openPage(
      pageOf(styled ? LIVE.css + APP : "", "", LIVE.js),
      { motion: true, ...options },
    );
    const faults: string[] = [];
    page.on("pageerror", (error) => faults.push(error.message));
    await show(page, { ...props, ...REST, chart, values: ["12", "34"] });
    await page.evaluate(() => live.clear());
    await page.evaluate(() => live.units({ count: 60, level: "quiet" }));
    await page.evaluate(() => live.clear());
    expect(await page.locator("main > *").count()).toBe(0);
    expect(faults).toEqual([]);
    await page.context().close();
  },
);

test("a chart that waits is whole when the reader asks for less motion", async () => {
  const page = await scene({
    level: "plotted",
    below: true,
    chart: await line(),
  });
  expect(await states(page)).toEqual(["paused"]);
  await page.emulateMedia({ reducedMotion: "reduce" });
  await settled(page);
  await page.context().close();
});

/** A page that the server made. */
const built = async (props: SceneProps, options = {}) =>
  openPage(
    pageOf(LIVE.css + APP, renderToString(<Scene {...props} />), LIVE.js),
    { motion: true, ...options },
  );
const hydrate = (page: Page, props: SceneProps) =>
  page.evaluate(async (given) => {
    live.hydrate(given);
    for (let i = 0; i < 6; i += 1)
      await new Promise((done) => requestAnimationFrame(done));
  }, props);

test("without script the chart is whole", async () => {
  const props: SceneProps = {
    ...{ level: "plotted", chart: await line() },
    ...REST,
  };
  const plain = await built(props, { script: false });
  const still = await scene(props, { motion: false });
  expect(
    (await plain.screenshot()).equals(await still.screenshot()),
    "the two pictures differ",
  ).toBe(true);
  await plain.context().close();
  await still.context().close();
});

const painted = (page: Page) =>
  page.waitForFunction(
    () => performance.getEntriesByName("first-contentful-paint").length > 0,
  );

test("a chart that the markup of the server shows stays whole", async () => {
  const chart = await line();
  const props: SceneProps = { level: "plotted", chart };
  const seen = await built({ ...props, ...REST });
  await painted(seen);
  await count(seen);
  await hydrate(seen, { ...props, ...REST });
  expect(await started(seen)).toBe(0);
  await seen.context().close();

  // The reader did not see the one under the window.
  const below = await built({ ...props, below: true });
  await painted(below);
  await hydrate(below, { ...props, below: true });
  expect(await states(below)).toEqual(["paused"]);
  expect(await showShare(below, 1)).toContain("running");
  await settled(below);
  await below.context().close();
});

test.each([
  ["an app with no markup of a server", false, false],
  ["an app with no markup, in a figure that is there", false, undefined],
  ["a page of the server", true, false],
  ["a page of the server, in a figure that is there", true, undefined],
] as [string, boolean, SceneProps["chart"]][])(
  "a chart that mounts after the first paint draws once: %s",
  async (_, server, chart) => {
    // The data comes later. The words are the first paint.
    const before: SceneProps = { level: "plotted", chart, words: ["Words"] };
    const page = await (server ? built(before) : openApp());
    if (server) await hydrate(page, before);
    else await show(page, before);
    await painted(page);
    await settled(page);

    await count(page);
    const after = { ...before, chart: await line() };
    // Its marks wait before the next paint, so it never shows whole.
    expect(await show(page, after)).toEqual(["paused"]);
    const { top, bottom } = await page.evaluate(() => {
      const box = document.querySelector(".chart")!.getBoundingClientRect();
      return { top: box.top, bottom: box.bottom - innerHeight };
    });
    expect(top).toBeGreaterThan(0);
    expect(bottom).toBeLessThan(0);
    await page.waitForFunction(() =>
      document.getAnimations().some((each) => each.playState === "running"),
    );
    await settled(page);
    const once = await started(page);
    expect(once).toBeGreaterThan(0);
    await show(page, { ...after, words: ["Words", "More"] });
    await showShare(page, 1);
    expect(await started(page)).toBe(once);
    await page.context().close();
  },
);

test("after the first arrival no block arrives", async () => {
  const names = (page: Page) =>
    page.evaluate(() =>
      document
        .getAnimations()
        .map((each) => (each as CSSAnimation).animationName),
    );
  const props: SceneProps = { level: "plotted", words: ["One"] };
  for (const server of [false, true]) {
    const page = await (server ? built(props) : openApp());
    if (server) await hydrate(page, props);
    else await show(page, props);
    if (!server) expect(await names(page)).toEqual(["arrive", "arrive"]);
    await page.waitForFunction(
      () =>
        getComputedStyle(document.querySelector(".page")!).getPropertyValue(
          "--arrive",
        ) === "none",
    );
    expect(await names(page)).toEqual([]);
    await show(page, { ...props, words: ["One", "Two"] });
    expect(await page.locator(".section-body > p").count()).toBe(2);
    expect(await names(page)).toEqual([]);
    await page.context().close();
  }
  // Below Plotted there is no arrival, and the page gets no property.
  const quiet = await scene({ level: "quiet", words: ["One"] });
  await showShare(quiet, 1);
  expect(
    await quiet.evaluate(
      () => document.querySelector<HTMLElement>(".page")!.style.length,
    ),
  ).toBe(0);
  await quiet.context().close();
});

/** Each number: its text, the text that a screen reader gets for its row, and
 * whether it shows. */
const numbersIn = (page: Page) =>
  page.evaluate(() =>
    [...document.querySelectorAll<HTMLElement>(".stat")].map((stat) => {
      const [value, roll] = stat.querySelectorAll(".value");
      return {
        text: value!.textContent,
        shows: getComputedStyle(value!).opacity === "1",
        roll: roll
          ? `${roll.localName} ${roll.getAttribute("aria-hidden")} "${roll.textContent}"`
          : "",
      };
    }),
  );
const VALUES = ["148", "1.4", "19 min", "None"] as const;
const WHOLE = VALUES.map((text) => ({ text, shows: true, roll: "" }));

test("a number rolls once, and its text is its value at each moment", async () => {
  const props: SceneProps = { level: "plotted", below: true, values: VALUES };
  const page = await scene(props);
  const rolls = VALUES.map((text, i) =>
    i < 3 ? { text, shows: false, roll: 'dd true ""' } : WHOLE[i],
  );
  expect(await numbersIn(page)).toEqual(rolls);
  expect(await states(page)).toEqual(["paused"]);
  // The kit has the same strokes for the same numbers.
  const strokes = () =>
    document.getAnimations().map((animation) => {
      const effect = animation.effect as KeyframeEffect;
      const target = effect.target as HTMLElement;
      const { delay, duration, easing } = effect.getTiming();
      return {
        mark: `${target.localName}.${target.className}`,
        data: JSON.stringify({ ...target.dataset }),
        frames: JSON.stringify(effect.getKeyframes()),
        ...{ delay, duration, easing },
      };
    });
  const own = await page.evaluate(strokes);
  const kitPage = await openPage(
    pageOf(
      KIT.css,
      `<div class="page"><div class="room"></div><dl class="stats">${VALUES.map((value, i) => `<div class="stat"><dt>Number ${i + 1}</dt><dd class="value">${value}</dd></div>`).join("")}</dl></div>`,
      KIT.js,
    )
      .replace("<html ", '<html data-motion="plotted" ')
      .replace("</style>", ".room { height: 1500px; }</style>"),
    { motion: true },
  );
  await kitPage.waitForFunction(() => document.getAnimations().length > 0);
  expect(own).toEqual(await kitPage.evaluate(strokes));
  await kitPage.context().close();
  const ends = own.map(
    ({ delay, duration }) => Number(delay) + Number(duration),
  );
  expect(Math.max(...ends)).toBeLessThanOrEqual(1000);

  await page.evaluate(() =>
    document.querySelector(".stats")!.scrollIntoView({ block: "center" }),
  );
  await page.waitForFunction(() =>
    document.getAnimations().some((each) => each.playState === "running"),
  );
  await settled(page);
  expect(await numbersIn(page)).toEqual(WHOLE);
  await count(page);
  await show(page, { ...props, values: ["149", "1.3", "18 min", "None"] });
  expect(await started(page)).toBe(0);
  expect((await numbersIn(page))[0]).toEqual({ ...WHOLE[0], text: "149" });
  await page.context().close();
});

test("a new value ends the roll of its number", async () => {
  const props: SceneProps = { level: "plotted", values: VALUES };
  const page = await scene(props);
  await show(page, { ...props, values: ["149", ...VALUES.slice(1)] as never });
  const [first, second] = await numbersIn(page);
  expect(first).toEqual({ text: "149", shows: true, roll: "" });
  expect(second?.roll).not.toBe("");
  // A number that leaves the page takes its roll away.
  await show(page, { level: "plotted" });
  expect(await page.locator(".roll").count()).toBe(0);
  await page.context().close();
});

test.each([
  ["at Quiet", { level: "quiet" }, {}],
  ["with no level", {}, {}],
  ["with less motion", { level: "plotted" }, { motion: false }],
] as [string, SceneProps, object][])(
  "no number rolls %s",
  async (_, props, options) => {
    const page = await openApp(options);
    await count(page);
    await show(page, { ...props, values: VALUES });
    expect(await numbersIn(page)).toEqual(WHOLE);
    expect(await page.evaluate(() => document.getAnimations().length)).toBe(0);
    await page.context().close();
  },
);

test("a number that the reader saw before the script does not roll", async () => {
  const props: SceneProps = { level: "plotted", values: VALUES };
  const plain = await built(props, { script: false });
  expect(await plain.locator(".value").allTextContents()).toEqual([...VALUES]);
  await plain.context().close();
  const seen = await built(props);
  await painted(seen);
  await count(seen);
  await hydrate(seen, props);
  expect(await started(seen)).toBe(0);
  expect(await numbersIn(seen)).toEqual(WHOLE);
  await seen.context().close();
  const below = await built({ ...props, below: true });
  await painted(below);
  await hydrate(below, { ...props, below: true });
  expect((await numbersIn(below))[0]?.roll).not.toBe("");
  await below.context().close();
});

/** Where the frame and the source line of each figure stand. */
const linesOf = (page: Page) =>
  page.evaluate(() =>
    [...document.querySelectorAll(".figure")].map((figure) => {
      const box = (selector: string) =>
        figure.querySelector(selector)?.getBoundingClientRect();
      const frame = box(".chart-plot");
      return [frame?.top, frame?.bottom, box(".source")?.top];
    }),
  );
for (const width of [390, 1180])
  for (const theme of ["light", "dark"] as Theme[])
    test(`two charts of an app have the frames of the kit, ${width} px, ${theme}`, async () => {
      const options = { width, theme };
      const page = await openPage(pageOf(LIVE.css + APP, "", LIVE.js), options);
      await page.evaluate(() => live.pair());
      await page.evaluate(() => new Promise(requestAnimationFrame));
      const picture = await page.screenshot({ fullPage: true });
      const drawings = await page.evaluate(() =>
        [...document.querySelectorAll(".chart svg")].map(
          (svg) => svg.outerHTML,
        ),
      );
      expect(drawings).toHaveLength(2);
      const [one, two] = await linesOf(page);
      if (width > 760) expect(one).toEqual(two);
      else expect(two![0]).toBeGreaterThan(one![2]!);

      const plain = await openPage(
        pageOf(KIT.css, pairMarkup(drawings)),
        options,
      );
      const wanted = await plain.screenshot({ fullPage: true });
      keep(`pair-kit-${width}-${theme}`, wanted);
      keep(`pair-react-${width}-${theme}`, picture);
      expect(picture.equals(wanted), "the two pictures differ").toBe(true);
      await plain.context().close();

      // Without the frame the picture is another one.
      await page.evaluate(() => live.pair(false));
      expect((await page.screenshot({ fullPage: true })).equals(wanted)).toBe(
        false,
      );
      await page.context().close();
    });

test("a chart of an app that measures its place follows the window", async () => {
  const page = await openPage(pageOf(LIVE.css + APP, "", LIVE.js), {
    width: 1360,
  });
  await page.evaluate(() => live.pair());
  for (const width of [1360, 900, 390, 1180]) {
    await page.setViewportSize({ width, height: 900 });
    const [over, ...gaps] = await page.evaluate(async () => {
      for (let i = 0; i < 4; i += 1) await new Promise(requestAnimationFrame);
      const frames = [...document.querySelectorAll(".chart-plot")];
      return [
        document.documentElement.scrollWidth - innerWidth,
        // The room on the left and on the right of each drawing.
        ...frames.map((frame) => {
          const [out, own] = [frame, frame.querySelector("svg")!].map((each) =>
            each.getBoundingClientRect(),
          );
          return Math.abs(own!.left - out!.left - (out!.right - own!.right));
        }),
      ];
    });
    expect(over).toBeLessThanOrEqual(0);
    expect(Math.max(...gaps)).toBeLessThan(1.5);
  }
  await page.context().close();
});

test("an app gives its own chart the draw", async () => {
  const page = await scene({ level: "plotted", below: true, own: true });
  expect(await states(page)).toEqual(["paused"]);
  expect(await showShare(page, 1)).toContain("running");
  await settled(page);
  await page.context().close();
});

/** Each number in text, and whether it or its roll shows. */
const textsIn = (page: Page) =>
  page.evaluate(() =>
    [...document.querySelectorAll<HTMLElement>("[data-roll]")].map((count) => {
      const [value, roll] = count.children;
      return {
        text: value!.textContent,
        shows: getComputedStyle(value!).opacity === "1",
        roll: roll
          ? `${roll.localName} ${roll.getAttribute("aria-hidden")} "${roll.textContent}"`
          : "",
      };
    }),
  );
/** Each animation with the place of its mark in `h1` or `.meter`. */
const inPart = async (page: Page, part: string) =>
  (await strokesIn(page, part)).toSorted(
    (a, b) => a.mark - b.mark || a.duration - b.duration,
  );
/** What the kit does with the same markup under the window. */
async function kitStrokes(markup: string, part: string) {
  const page = await openPage(
    pageOf(
      KIT.css,
      `<div class="page"><div class="room"></div>${markup}<div class="room"></div></div>`,
      KIT.js,
    )
      .replace("<html ", '<html data-motion="plotted" ')
      .replace("</style>", ".room { height: 1500px; }</style>"),
    { motion: true },
  );
  await page.waitForFunction(() => document.getAnimations().length > 0);
  const strokes = await inPart(page, part);
  await page.context().close();
  return strokes;
}
/** Brings a part into the middle of the window and waits for its draw. */
async function drawPart(page: Page, part: string) {
  await page.evaluate(
    (selector) =>
      document.querySelector(selector)!.scrollIntoView({ block: "center" }),
    part,
  );
  await page.waitForFunction(() =>
    document.getAnimations().some((each) => each.playState === "running"),
  );
  await settled(page);
}

test("a number in a title rolls once, with the strokes of the kit", async () => {
  const title = ["1,018", "1,367"];
  const props: SceneProps = {
    ...{ level: "plotted", below: true, chart: false },
    title,
  };
  const page = await scene(props);
  expect(await textsIn(page)).toEqual(
    title.map((text) => ({ text, shows: false, roll: 'span true ""' })),
  );
  const own = await inPart(page, "h1");
  expect(own).toEqual(
    await kitStrokes(
      `<h1>${title.map((text) => `<em>${countMarkup(text)}</em>`).join("")}</h1>`,
      "h1",
    ),
  );
  expect(own.length).toBeGreaterThan(8);
  const ends = own.map(({ delay, duration }) => delay + duration);
  expect(Math.max(...ends)).toBeLessThanOrEqual(1000);
  // A screen reader gets the final numbers during the roll.
  expect(await page.locator("h1").ariaSnapshot()).toContain(
    'heading "1,018 1,367"',
  );

  await drawPart(page, "h1");
  const whole = (texts: string[]) =>
    texts.map((text) => ({ text, shows: true, roll: "" }));
  expect(await textsIn(page)).toEqual(whole(title));
  await count(page);
  await show(page, { ...props, title: ["1,018", "1,368"] });
  expect(await started(page)).toBe(0);
  expect(await textsIn(page)).toEqual(whole(["1,018", "1,368"]));
  await page.context().close();
});

test.each([
  ["cells", 22, 30],
  ["one bar", 120, 300],
])(
  "a meter of %s fills once, with the strokes of the kit",
  async (_, value, max) => {
    const props: SceneProps = {
      ...{ level: "plotted", below: true, chart: false },
      meter: value,
    };
    const page = await scene(props);
    expect(await states(page)).toEqual(["paused"]);
    const own = await inPart(page, ".meter");
    // The script of the kit makes the drawing itself.
    const markup = meterMarkup(value, max, `${value} slots`);
    expect(own).toEqual(
      await kitStrokes(markup.replace(/<svg.*<\/svg>/, ""), ".meter"),
    );
    expect(own.length).toBeGreaterThan(0);
    await drawPart(page, ".meter");

    await count(page);
    await show(page, { ...props, meter: value + 1 });
    await page.evaluate(() => new Promise(requestAnimationFrame));
    expect(await started(page)).toBe(0);
    await page.context().close();
  },
);

/** The draw of each mark of an app: its name, its times and what moves. */
async function marksOf(marks: Marked[]) {
  const page = await scene({
    ...{ level: "plotted", below: true, chart: false },
    marks,
  });
  expect(await states(page)).toEqual(["paused"]);
  const strokes = await page.evaluate(() =>
    document.getAnimations().map((animation) => {
      const effect = animation.effect as KeyframeEffect;
      const { delay, duration, easing } = effect.getTiming();
      const [first = {}] = effect.getKeyframes();
      return {
        mark:
          (effect.target as SVGElement).dataset.mark ??
          effect.target!.localName,
        delay: Math.round(Number(delay)),
        end: Math.round(Number(delay) + Number(duration)),
        moves: ["transform", "opacity", "strokeDashoffset", "clipPath"].find(
          (name) => name in first,
        ),
        easing: String(easing),
      };
    }),
  );
  return { page, strokes };
}
const timesOf = (strokes: Awaited<ReturnType<typeof marksOf>>["strokes"]) =>
  strokes.map(({ mark, delay, end, moves }) => [mark, moves, delay, end]);

test("the columns of an app grow from the left, each with its value", async () => {
  // The order of the marks in the page does not count.
  const { page, strokes } = await marksOf([
    { mark: "column", x: 100, y: 40 },
    { mark: "column", x: 20, y: 90 },
    { mark: "column", x: 60, y: 60 },
    { mark: "value", x: 60, y: 50 },
  ]);
  const own = timesOf(strokes);
  expect(own.slice(0, 3)).toEqual([
    ["column", "transform", 60, 480],
    ["column", "transform", 0, 420],
    ["column", "transform", 30, 450],
  ]);
  const [mark, moves, , end] = own[3]!;
  expect([mark, moves, end]).toEqual(["value", "opacity", 450]);
  // A column grows from its foot.
  expect(
    await page.evaluate(() => {
      const column = document.querySelector('[data-mark="column"]')!;
      const { transformBox, transformOrigin } = getComputedStyle(column);
      return [transformBox, transformOrigin];
    }),
  ).toEqual(["fill-box", "0px 140px"]);
  await drawPart(page, ".chart");
  await count(page);
  await show(page, {
    ...{ level: "plotted", below: true, chart: false },
    marks: [{ mark: "column", x: 20, y: 70 }],
  });
  expect(await started(page)).toBe(0);
  await page.context().close();
});

test("the rows of an app grow from the top, and end in one second", async () => {
  const { page, strokes } = await marksOf(
    Array.from({ length: 14 }, (_, i) => ({
      ...{ mark: "row", x: 200 - i * 9 },
      y: 10 + i * 13,
    })),
  );
  const own = timesOf(strokes);
  expect(own[0]).toEqual(["row", "transform", 0, 480]);
  expect(own[13]).toEqual(["row", "transform", 520, 1000]);
  await page.context().close();
});

test("one pen draws the line of an app, over a gap, and its points wait", async () => {
  const { page, strokes } = await marksOf([
    { mark: "line", x: 0, y: 0, d: "M0 100H100" },
    { mark: "line", x: 0, y: 0, d: "M200 100H300" },
    { mark: "point", x: 0, y: 100 },
    { mark: "point", x: 300, y: 100 },
    { mark: "value", x: 200, y: 90 },
  ]);
  const [first, second, start, last, value] = strokes;
  expect([first!.moves, first!.delay]).toEqual(["strokeDashoffset", 0]);
  expect(second!.end).toBe(700);
  // The pen is over the gap for about a third of its time.
  expect(second!.delay - first!.end).toBeGreaterThan(150);
  expect([start!.delay, last!.delay]).toEqual([0, 700]);
  expect(Math.abs(value!.delay - second!.delay)).toBeLessThan(4);
  expect(last!.end).toBeLessThanOrEqual(1000);
  await page.context().close();
});

test("many marks of an app come with one clip", async () => {
  const { page, strokes } = await marksOf(
    Array.from({ length: 120 }, (_, i) => ({
      ...{ mark: "column", x: 6 + i * 2.5 },
      y: 20 + ((i * 7) % 90),
    })),
  );
  expect(timesOf(strokes)).toEqual([["g", "clipPath", 0, 700]]);
  await page.context().close();
});

test.each([390, 1360])(
  "a jump to a chapter gives its name the focus, and no ring, at %s px",
  async (width) => {
    const page = await openPage(pageOf(LIVE.css + APP, "", LIVE.js), { width });
    await page.evaluate(() => live.story([]));
    const at = () =>
      page.evaluate(() => {
        const { activeElement: own } = document;
        const { outlineStyle, scrollMarginTop } = getComputedStyle(own!);
        return [own!.id, outlineStyle, parseFloat(scrollMarginTop) >= 24];
      });
    // A script moves the focus before the reader used the page.
    await page.evaluate(() => document.getElementById("numbers")!.focus());
    expect(await at()).toEqual(["numbers", "none", true]);
    await page.evaluate(() => (document.activeElement as HTMLElement).blur());

    await page.getByRole("link", { name: "Numbers" }).click();
    expect(await at()).toEqual(["numbers", "none", true]);
    // The next key goes on from the chapter.
    await page.keyboard.press("Tab");
    expect(
      await page.evaluate(() => {
        const name = document.getElementById("numbers")!;
        return Boolean(
          name.compareDocumentPosition(document.activeElement!) &
          Node.DOCUMENT_POSITION_FOLLOWING,
        );
      }),
    ).toBe(true);
    await page.context().close();
  },
);
