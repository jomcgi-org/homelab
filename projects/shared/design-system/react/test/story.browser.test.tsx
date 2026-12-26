// A story page: its picture beside the one of the kit, and the draw of a figure.
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { renderToString } from "react-dom/server";
import { expect, test } from "vitest";
import { HARD } from "../../kit/test/hard-charts.mjs";
import {
  APP,
  drawingsOf,
  KIT,
  LIVE,
  openPage,
  pageOf,
  type Theme,
} from "./browser.ts";
import type { Live } from "./live.tsx";
import {
  type Drawing,
  Scene,
  type SceneProps,
  storyMarkup,
  TABLES,
} from "./parts.tsx";

declare const live: Live;
type Page = Awaited<ReturnType<typeof openPage>>;

const chartMarkup = ({ type, html }: Drawing) =>
  `<div class="chart" data-type="${type}">${html}</div>`;

/** Keeps a picture with the outputs of the test. */
function keep(name: string, picture: Buffer) {
  const out = process.env.TEST_UNDECLARED_OUTPUTS_DIR;
  if (!out) return;
  mkdirSync(out, { recursive: true });
  writeFileSync(join(out, `${name}.png`), picture);
}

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

for (const width of [390, 1180])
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
        root.style.cssText,
      ];
    }, sheet);
  expect(await letterOf()).toEqual(['"A"', ""]);
  expect(await letterOf("C")).toEqual(['"C"', '--sheet: "C";']);
  expect(await letterOf("A")).toEqual(['"A"', ""]);
  await page.context().close();
});

/** Each animation of a chart in the page: its mark, its frames and its times. */
const strokesIn = (page: Page) =>
  page.evaluate(() => {
    const chart = document.querySelector(".chart") as HTMLElement;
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
  });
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
/** Scrolls until this share of the figure is in the window, waits until the
 * browser told it, and returns the states of the animations. */
const showShare = (page: Page, share: number) =>
  page.evaluate(async (part) => {
    const figure = document.querySelector(".figure") as HTMLElement;
    const { top, height } = figure.getBoundingClientRect();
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

test("a figure draws once, when 35% of it is in the window", async () => {
  const chart = await line();
  const page = await scene({ level: "plotted", below: true, chart });
  expect(await states(page)).toEqual(["paused"]);
  expect(await showShare(page, 0.3)).toEqual(["paused"]);
  expect(await showShare(page, 0.4)).toContain("running");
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
    await page.dispatchEvent(".chart", "pointerdown");
    expect(await page.evaluate(() => live.presses)).toEqual([0]);
    expect(await states(page)).toEqual([]);
    await count(page);
    await showShare(page, 1);
    expect(await started(page)).toBe(0);
    await page.context().close();
  },
);

test("a finger that scrolls takes no draw away, and a tap ends it", async () => {
  const page = await scene({
    level: "plotted",
    below: true,
    chart: await line(),
  });
  const touch = () =>
    page.dispatchEvent(".chart", "pointerdown", { pointerType: "touch" });
  await showShare(page, 0.2);
  await touch();
  expect(await states(page)).toEqual(["paused"]);
  await page.dispatchEvent(".chart", "click");
  expect(await states(page)).toEqual([]);
  await page.context().close();

  const running = await scene({ level: "plotted", chart: await line() });
  expect(await showShare(running, 1)).toContain("running");
  await running.dispatchEvent(".chart", "pointerdown", {
    pointerType: "touch",
  });
  expect(await states(running)).toEqual([]);
  await running.context().close();
});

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
      chart.dispatchEvent(new PointerEvent("pointermove", { bubbles: true }));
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
    await show(page, { ...props, chart });
    await showShare(page, 1);
    expect(await started(page)).toBe(0);
    expect(await page.evaluate(() => document.getAnimations().length)).toBe(0);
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
  const props: SceneProps = { level: "plotted", chart: await line() };
  const plain = await built(props, { script: false });
  const still = await scene(props, { motion: false });
  expect(
    (await plain.screenshot()).equals(await still.screenshot()),
    "the two pictures differ",
  ).toBe(true);
  await plain.context().close();
  await still.context().close();
});

test("what the reader saw before the script stays, and the rest draws", async () => {
  const chart = await line();
  const seen = await built({ level: "plotted", chart });
  await seen.waitForFunction(
    () => performance.getEntriesByName("first-contentful-paint").length > 0,
  );
  await count(seen);
  await hydrate(seen, { level: "plotted", chart });
  expect(await started(seen)).toBe(0);
  await seen.context().close();

  const props: SceneProps = { level: "plotted", below: true, chart };
  const below = await built(props);
  await hydrate(below, props);
  expect(await states(below)).toEqual(["paused"]);
  expect(await showShare(below, 1)).toContain("running");
  await settled(below);
  await below.context().close();

  // The server had the figure, and its data comes later.
  const late = await built({ level: "plotted" });
  await hydrate(late, { level: "plotted" });
  await show(late, { level: "plotted", chart });
  expect(await showShare(late, 1)).toContain("running");
  await late.context().close();
});

test("an app gives its own chart the draw", async () => {
  const page = await scene({ level: "plotted", below: true, own: true });
  expect(await states(page)).toEqual(["paused"]);
  expect(await showShare(page, 1)).toContain("running");
  await settled(page);
  await page.context().close();
});
