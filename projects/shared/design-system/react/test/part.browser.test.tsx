// The data states of a part: each state and each change of the diagram in "Data
// states" of kit/README.md. The clock stands still, and only a test moves it.
import { renderToStaticMarkup, renderToString } from "react-dom/server";
import { expect, test } from "vitest";
import type { PartTime } from "../src/index.ts";
import {
  APP,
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
  Callouts,
  Floor,
  type Given,
  PLAIN_CALLOUTS,
  PLAIN_DATA,
  plainFloor,
} from "./part-page.tsx";

declare const live: Live;
type Page = Awaited<ReturnType<typeof openPage>>;

const NOW = "2026-12-22T12:00:00Z";
const MINUTE = 60_000;
/** The time that is some minutes before the clock of the page. */
const ago = (minutes: number) =>
  new Date(Date.parse(NOW) - minutes * MINUTE).toISOString() as PartTime;

/** Opens a page of the kit or of an app, and keeps the errors of its console. */
async function open(html: string, options: object = {}) {
  const page = await openPage("", { now: NOW, ...options });
  const errors: string[] = [];
  page.on("console", (message) => {
    if (message.type() === "error") errors.push(message.text());
  });
  page.on("pageerror", (error) => errors.push(String(error)));
  await page.setContent(html);
  await page.evaluate(() => document.fonts.ready.then(() => {}));
  return { page, errors };
}
const openKit = (options?: object) =>
  open(pageOf(KIT.css, plainFloor(), KIT.js), options);
const openApp = (options?: object) =>
  open(pageOf(LIVE.css + APP, "", LIVE.js), options);

const give = (page: Page, given: Given) =>
  page.evaluate((all) => live.floor(all), given);

/** Gives the parts of the plain page a state, as a host does. */
const host = (page: Page, { load, cause, at, filled }: Given) =>
  page.evaluate(
    ([attributes, texts]) => {
      for (const [selector, all] of Object.entries(texts))
        document.querySelectorAll(selector).forEach((element, i) => {
          if (element.innerHTML !== all[i]) element.innerHTML = all[i]!;
        });
      for (const part of document.querySelectorAll("[data-part]"))
        for (const [name, value] of Object.entries(attributes))
          if (value === undefined) part.removeAttribute(name);
          else part.setAttribute(name, value);
    },
    [
      { "data-load": load, "data-cause": cause, "data-at": at },
      filled ? PLAIN_DATA : {},
    ] as const,
  );

/** The page as text: each element with its attributes in name order. The name
 * of a button is left out, because only the kit has the caption of a chart. */
const shapeOf = (page: Page) =>
  page.evaluate(() => {
    const lines: string[] = [];
    const walk = (node: Node, indent: string) => {
      if (node instanceof Text) {
        const text = node.data.replace(/\s+/g, " ").trim();
        if (text) lines.push(indent + text);
      }
      if (!(node instanceof Element)) return;
      // The table and the answers of a drawing are pieces of their own.
      if (node.matches(".chart-table, .chart-status")) return;
      // The script of the kit moves the sentence, and it shows in one state.
      if (node.matches(".why") && !node.checkVisibility()) return;
      const inPlot = node.matches(".chart, .chart-plot");
      const attributes = [...node.attributes]
        .filter(({ name }) =>
          inPlot ? name === "class" : name !== "aria-label",
        )
        .map(({ name, value }) => `${name}="${value.trim()}"`)
        .sort();
      lines.push(`${indent}${[node.localName, ...attributes].join(" ")}`);
      // A drawing of the app has no markup of the kit.
      const load = node.closest<HTMLElement>("[data-part]")?.dataset.load;
      if (node.matches(".chart-plot") && !load) return;
      for (const child of node.childNodes) walk(child, `${indent}  `);
    };
    walk(document.querySelector(".page")!, "");
    return lines.join("\n");
  });

/** Lets the timers of the page run, and React show what they changed. */
async function wait(page: Page, ms: number) {
  await page.clock.runFor(ms);
  await page.evaluate(
    () =>
      new Promise<void>((resolve) => {
        const { port1, port2 } = new MessageChannel();
        port1.onmessage = () => resolve();
        port2.postMessage(null);
      }),
  );
}

/** The picture of the page, and not of the hidden words of a chart of the kit. */
const pictureOf = (page: Page) => page.locator(".page").screenshot();

/** Each state after the one before it, and the time that passes in it. */
const STEPS: [name: string, given: Given, ms?: number][] = [
  ["loads", { load: "loading" }],
  ["loads for 400 ms", { load: "loading" }, 400],
  ["empty at once", { load: "empty" }],
  ["failed at once", { load: "failed" }],
  ["loads again", { load: "loading" }],
  ["fails again", { load: "failed", cause: "timeout" }],
  ["fresh", { at: ago(0), filled: true }],
  ["late", { at: ago(42), filled: true }],
  ["empty", { load: "empty", at: ago(42), filled: true }],
  ["loads after data", { load: "loading", at: ago(42), filled: true }, 400],
  ["failed", { load: "failed", cause: "source", at: ago(42), filled: true }],
  ["late again", { at: ago(3000), filled: true }],
];

for (const width of [390, 1360])
  for (const theme of ["light", "dark"] as Theme[])
    test(`each state is the one of the kit, ${width} px, ${theme}`, async () => {
      const [kit, app] = [
        await openKit({ width, theme }),
        await openApp({ width, theme }),
      ];
      let drawing: string | undefined;
      for (const [name, given, ms = 0] of STEPS) {
        await host(kit.page, given);
        await wait(kit.page, ms);
        // The app draws the same chart, so the pictures can be equal.
        if (given.filled)
          drawing ??= await kit.page.locator(".chart-plot").innerHTML();
        await give(app.page, { ...given, drawing });
        await wait(app.page, ms);
        expect(await shapeOf(app.page), name).toBe(await shapeOf(kit.page));
        const [plain, react] = [
          await pictureOf(kit.page),
          await pictureOf(app.page),
        ];
        const file = `${width}-${theme}-${name.replaceAll(" ", "-")}`;
        keep(`part-kit-${file}`, plain);
        keep(`part-react-${file}`, react);
        expect(react.equals(plain), `${name}: the pictures differ`).toBe(true);
      }
      expect([...kit.errors, ...app.errors]).toEqual([]);
      // The comparison sees one changed value.
      await app.page.addStyleTag({ content: ".load { opacity: 0.9; }" });
      expect(
        (await pictureOf(app.page)).equals(await pictureOf(kit.page)),
      ).toBe(false);
      await kit.page.context().close();
      await app.page.context().close();
    });

for (const width of [390, 1360])
  for (const theme of ["light", "dark"] as Theme[])
    test(`a callout has the picture of the kit, ${width} px, ${theme}`, async () => {
      const shot = async (css: string, body: string) => {
        const { page } = await open(pageOf(css, body), { width, theme });
        const picture = await pictureOf(page);
        await page.context().close();
        return picture;
      };
      const react = renderToStaticMarkup(<Callouts />);
      const plain = await shot(KIT.css, PLAIN_CALLOUTS);
      const own = await shot(LIVE.css + APP, react);
      keep(`callout-kit-${width}-${theme}`, plain);
      keep(`callout-react-${width}-${theme}`, own);
      expect(own.equals(plain), "the pictures differ").toBe(true);
      const other = react.replace('"warn"', '"note"');
      expect((await shot(LIVE.css + APP, other)).equals(plain)).toBe(false);
    });

/** What the state place of a part says. */
const placeOf = (page: Page, part = "trend") =>
  page
    .locator(`[data-part="${part}"] .state.load`)
    .evaluate((place) => [
      place.getAttribute("data-state"),
      place.firstChild?.textContent ?? "",
      place.getAttribute("aria-live"),
    ]);

test("the word Loading comes after 400 ms, and a shorter load has none", async () => {
  const { page } = await openApp();
  await give(page, { load: "loading" });
  await wait(page, 399);
  expect(await placeOf(page)).toEqual([null, "", null]);
  // A change that is no new load starts no new wait.
  await give(page, { load: "loading", at: ago(0) });
  await wait(page, 1);
  expect(await placeOf(page)).toEqual(["loading", "Loading", "polite"]);
  await give(page, { load: "loading", at: ago(1) });
  expect((await placeOf(page))[1]).toBe("Loading");

  await give(page, { at: ago(0) });
  await give(page, { load: "loading" });
  await wait(page, 300);
  await give(page, { at: ago(0) });
  await wait(page, 2000);
  expect((await placeOf(page))[1]).toBe("");
});

test("a part gets late by the clock, its age is told once, and new data ends it", async () => {
  const { page } = await openApp();
  await give(page, { at: ago(0), filled: true });
  await wait(page, 15 * MINUTE);
  expect(await placeOf(page)).toEqual([null, "", null]);
  await wait(page, MINUTE);
  expect(await placeOf(page)).toEqual(["late", "16 min old", "polite"]);
  await wait(page, MINUTE);
  expect(await placeOf(page)).toEqual(["late", "17 min old", "off"]);
  const spoken = page.locator('[data-part="trend"] .state.load');
  expect(await spoken.textContent()).toBe("17 min old, last update 12:00");

  // Other data that is late too has an age of its own.
  await give(page, { at: ago(3), filled: true });
  expect(await placeOf(page)).toEqual(["late", "20 min old", "polite"]);
  await give(page, { at: ago(-17), filled: true });
  expect(await placeOf(page)).toEqual([null, "", "polite"]);
});

test.each(["pageshow", "visibilitychange"])(
  "the age is right when the page shows again: %s",
  async (type) => {
    const { page } = await openApp();
    await give(page, { at: ago(0), filled: true });
    // The device slept, so no timer ran.
    await page.clock.setSystemTime(new Date(Date.parse(NOW) + 180 * MINUTE));
    expect((await placeOf(page))[1]).toBe("");
    await page.evaluate((name) => {
      const target = name === "pageshow" ? window : document;
      target.dispatchEvent(new Event(name));
    }, type);
    await wait(page, 0);
    expect((await placeOf(page))[1]).toBe("3 h old");
  },
);

test("Try again calls the app, keeps the focus and counts the tries", async () => {
  const { page, errors } = await openApp();
  await give(page, { load: "failed", cause: "offline" });
  const names = await page
    .getByRole("button")
    .evaluateAll((all) => all.map((each) => each.ariaLabel));
  // The figure has no claim yet, so it has the heading around it.
  expect(names).toEqual([
    "Try again: By the numbers",
    "Try again: Slots in use",
    "Try again: Work",
  ]);
  const focus = () =>
    page.evaluate(
      () => (document.activeElement as HTMLElement | null)?.dataset.part,
    );
  await page.getByRole("button", { name: "Try again: Work" }).click();
  expect(await page.evaluate(() => live.retried)).toEqual(["work"]);
  expect(await focus()).toBe("work");
  expect(await page.getByRole("button").count()).toBe(0);
  for (const words of ["Did not load, 2 tries", "Did not load, 3 tries"]) {
    await give(page, { load: "failed" });
    expect(await placeOf(page, "work")).toEqual(["failed", words, "polite"]);
    await give(page, { load: "loading" });
  }
  // Data between two failures starts the count again.
  await give(page, { at: ago(0), filled: true });
  await give(page, { load: "failed", filled: true });
  expect((await placeOf(page))[1]).toBe("Did not load");

  // The app loads again with no press. The button that had the focus goes.
  await page.getByRole("button", { name: "Try again: By the" }).focus();
  await give(page, { load: "loading" });
  expect(await focus()).toBe("numbers");
  expect(errors).toEqual([]);
});

test("on a phone Try again is 44 px high, and no text is under 14 px", async () => {
  const { page } = await openApp();
  for (const [name, given, ms = 0] of STEPS) {
    await give(page, given);
    await wait(page, ms);
    const { heights, sizes } = await page.evaluate(() => {
      const shown = [...document.querySelectorAll("[data-part] *")].filter(
        (each) =>
          each.checkVisibility({ visibilityProperty: true }) &&
          [...each.childNodes].some(
            (node) => node instanceof Text && node.data.trim(),
          ),
      );
      return {
        heights: [...document.querySelectorAll("button")].map(
          (button) => button.getBoundingClientRect().height,
        ),
        sizes: shown.map((each) => parseFloat(getComputedStyle(each).fontSize)),
      };
    });
    expect(heights, name).toHaveLength(given.load === "failed" ? 3 : 0);
    for (const height of heights) expect(height).toBeGreaterThanOrEqual(44);
    expect(Math.min(...sizes), name).toBeGreaterThanOrEqual(14);
  }
});

test("a value with no meaning hides no data, and gives one error", async () => {
  const { page, errors } = await openApp();
  const wrong = { load: "ready", at: "2026-12-22" } as unknown as Given;
  await give(page, { ...wrong, filled: true });
  await give(page, { ...wrong, filled: true });
  expect(await page.locator(".value").first().isVisible()).toBe(true);
  expect(await placeOf(page)).toEqual([null, "", null]);
  expect(errors).toHaveLength(6);
  for (const name of ["numbers", "trend", "work"])
    expect(errors.filter((each) => each.startsWith(`Part "${name}"`))).toEqual([
      `Part "${name}": data-load="ready" is not one of: loading, empty, failed`,
      `Part "${name}": data-at="2026-12-22" is not one of: a time such as 2026-12-22T09:08Z`,
    ]);

  // A code of the server never shows.
  const code = { load: "failed", cause: "502" } as unknown as Given;
  await give(page, code);
  expect(await page.locator(".fail > p").allTextContents()).toEqual(
    Array(3).fill("The cause is not known."),
  );
  expect(await page.locator("main").innerText()).not.toContain("502");
  expect(errors).toHaveLength(9);
});

/** The place of each element that stands under a part. */
const boxesOf = (page: Page) =>
  page.evaluate(() =>
    [
      ...document.querySelectorAll(
        ".section-head, .stats, .source, .row, .foot",
      ),
    ].map((each) => {
      const { top, height } = each.getBoundingClientRect();
      return [top, height].map(Math.round);
    }),
  );

test("from the page of the server to its data, nothing moves", async () => {
  for (const width of [390, 1360]) {
    const given: Given = { load: "loading" };
    const markup = renderToString(<Floor {...given} />);
    const { page, errors } = await open(
      pageOf(LIVE.css + APP, markup, LIVE.js),
      { width },
    );
    const first = await boxesOf(page);
    await page.evaluate((all) => live.hydrateFloor(all), given);
    await wait(page, 400);
    expect(await page.locator(".chart .baseline").count()).toBe(1);
    expect(await boxesOf(page), `${width} px`).toEqual(first);
    await give(page, { load: "failed" });
    expect((await boxesOf(page)).slice(0, 5)).toEqual(first.slice(0, 5));
    expect(errors).toEqual([]);
    await page.context().close();
  }
});

test("a chart that loads again keeps the height of its last drawing", async () => {
  const { page } = await openApp();
  const drawing = '<svg width="300" height="170" class="chart-svg"></svg>';
  const height = () =>
    page.locator(".chart-svg").evaluate((svg) => svg.clientHeight);
  await give(page, { load: "loading" });
  expect(await height()).toBe(230);
  await give(page, { at: ago(0), drawing });
  expect(await height()).toBe(170);
  // The browser tells the size with a frame.
  await wait(page, 100);
  await page.screenshot();
  await give(page, { load: "loading", drawing });
  expect(await height()).toBe(170);
  // Another width is another drawing.
  await page.setViewportSize({ width: 800, height: 900 });
  await page.screenshot();
  await expect.poll(height).toBe(290);
});

/** The answer that the page shows: the chart as text, what a screen reader
 * hears, and where the focus is. */
const answerOf = (page: Page) =>
  page.evaluate(() => ({
    hairs: document.querySelectorAll(".chart .hair").length,
    words: document.querySelector(".chart-status")?.textContent,
    focus: document.activeElement?.className,
    chart: document.querySelector(".chart")!.outerHTML,
  }));

/** Gives a chart a mouse, a finger and the keys, and keeps each answer. */
async function answersTo(page: Page) {
  const box = (await page.locator(".chart svg").boundingBox())!;
  const at = (week: number): Point => ({
    x: box.x + 80 * week + 40,
    y: box.y + 100,
  });
  const outside = { x: box.x + 40, y: 700 };
  const mouse = async ({ x, y }: Point) => page.mouse.move(x, y);
  const press = (key: string) => () => page.keyboard.press(key);
  const steps: [name: string, step: () => Promise<unknown>][] = [
    ["a mouse peeks", () => mouse(at(1))],
    ["a mouse leaves", () => mouse(outside)],
    ["a click holds", () => page.mouse.click(at(0).x, at(0).y)],
    ["a mouse leaves a held answer", () => mouse(outside)],
    ["Escape releases", press("Escape")],
    ["a finger taps", () => finger(page, at(3), null)],
    ["a finger drags", () => finger(page, at(0), at(1), at(2), null)],
    ["a finger taps outside", () => finger(page, outside, null)],
    ["a focus shows nothing", () => page.locator(".chart-plot").focus()],
    ["an arrow goes back", press("ArrowLeft")],
    ["Home goes to the first row", press("Home")],
    ["an arrow goes on", press("ArrowRight")],
    ["End goes to the last row", press("End")],
    ["the focus leaves", press("Tab")],
  ];
  const answers = [];
  for (const [name, step] of steps) {
    await step();
    answers.push({ name, ...(await answerOf(page)) });
  }
  return answers;
}

test("a chart in a part answers a mouse, a finger and the keys as in a figure", async () => {
  // The browser tells the moves of a finger with a frame, so the clock runs. A
  // page that gets its markup after it opened does not hear a mouse that leaves.
  const html = pageOf(LIVE.css + APP, "", LIVE.js);
  const [figure, part] = [await openPage(html), await openPage(html)];
  await figure.evaluate(() => live.charted("figure"));
  const expected = await answersTo(figure);
  expect(expected.map(({ hairs }) => hairs)).toEqual([
    ...[1, 0, 1, 1, 0],
    ...[1, 1, 0],
    ...[0, 1, 1, 1, 1, 0],
  ]);

  // The data comes after the part, as in an app.
  const show = (as: "part" | "loading part") =>
    part.evaluate((each) => live.charted(each), as);
  const { x, y } = (await figure.locator(".chart svg").boundingBox())!;
  await show("loading part");
  await part.mouse.move(x + 40, y + 100);
  expect((await answerOf(part)).hairs).toBe(0);
  await part.mouse.move(0, 0);
  await show("part");
  expect(await answersTo(part)).toEqual(expected);

  // A part that loads again has no answer, and new data brings none back.
  const hold = () => part.locator(".chart-plot").press("Home");
  await hold();
  expect((await answerOf(part)).words).toContain("Week 49");
  for (const as of ["loading part", "part"] as const) {
    await show(as);
    // The part sees a change of its marks after the task of that change.
    const { hairs, words } = await answerOf(part);
    expect({ hairs, words }, as).toEqual({ hairs: 0, words: "" });
  }
  await hold();
  expect((await answerOf(part)).words).toContain("Week 49");
});
