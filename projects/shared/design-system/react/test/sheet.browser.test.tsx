// The rows and the sheet in the test app, with a history of its own. Its build
// has the checks of React for development, so StrictMode runs each effect two
// times.
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { build, type Rollup } from "vite";
import { afterAll, beforeAll, describe, expect, test } from "vitest";
import { launchBrowser } from "../../check/browser.mjs";
import { read } from "./files.ts";

type Browser = Awaited<ReturnType<typeof launchBrowser>>;
type Page = Awaited<ReturnType<Browser["newPage"]>>;

/** `name=path` of each font file. A path starts at the root of the sandbox. */
const FONTS = new Map(
  (process.env.FONT_FILES ?? "").split(" ").map((font) => {
    const [name = "", path = ""] = font.split("=");
    return [name, resolve(process.env.FONT_ROOT ?? "", path)];
  }),
);
const FACES = `<style>${read("kit/src/pieces/fonts.css").replaceAll('url("', 'url("/')}</style></head>`;
const WIDTHS = [390, 1360];
const HEIGHT = 844;

const files = new Map<string, string>();
let browser: Browser;
// The browser unpacks into TMPDIR. A folder of its own keeps two tests apart.
const folder = mkdtempSync(join(process.env.TEST_TMPDIR ?? tmpdir(), "sheet-"));
beforeAll(async () => {
  process.env.TMPDIR = folder;
  const { output } = (await build({
    root: fileURLToPath(new URL("app", import.meta.url)),
    configFile: false,
    logLevel: "error",
    define: { "process.env.NODE_ENV": '"development"' },
    // As an app builds it: the style is minified and keeps light-dark().
    build: { write: false, minify: false, cssTarget: false, cssMinify: true },
  })) as Rollup.RollupOutput;
  for (const file of output)
    files.set(
      `/${file.fileName}`,
      String(file.type === "chunk" ? file.code : file.source),
    );
  browser = await launchBrowser();
});
afterAll(async () => {
  await browser?.close();
  rmSync(folder, { recursive: true, force: true });
});

/** The animations of the page and of its sheet, and those of the chart. */
declare const moves: () => Animation[];
declare const draws: () => Animation[];

const TYPES: Record<string, string> = {
  js: "text/javascript",
  css: "text/css",
};
/** Opens the app. It reports each error of the page and of its policy. */
async function openApp(
  width: number,
  { motion = true, path = "/work", y = 0 } = {},
) {
  const phone = width < 760;
  const context = await browser.newContext({
    viewport: { width, height: HEIGHT },
    isMobile: phone,
    hasTouch: phone,
    reducedMotion: motion ? "no-preference" : "reduce",
  });
  await context.route("**/*", (route) => {
    const { pathname } = new URL(route.request().url());
    const font = FONTS.get(pathname.slice(1));
    if (font)
      return route.fulfill({
        contentType: "font/woff2",
        body: readFileSync(font),
      });
    return route.fulfill({
      contentType: TYPES[pathname.split(".").at(-1)!] ?? "text/html",
      headers: { "content-security-policy": "style-src-attr 'none'" },
      body:
        files.get(pathname) ??
        files.get("/index.html")!.replace("</head>", FACES),
    });
  });
  const page = await context.newPage();
  const errors: string[] = [];
  page.on("pageerror", (error) => errors.push(error.message));
  page.on(
    "console",
    (message) => message.type() === "error" && errors.push(message.text()),
  );
  await page.addInitScript(() => {
    // The chart in the sheet has a draw of its own.
    const inChart = ({ effect }: Animation) =>
      !!(effect as KeyframeEffect).target?.closest(".chart");
    Object.assign(globalThis, {
      moves: () => document.getAnimations().filter((each) => !inChart(each)),
      draws: () => document.getAnimations().filter(inChart),
    });
  });
  await page.goto(`http://app.test${path}`);
  await rowOf(page, 0).waitFor();
  await page.evaluate(async (top) => {
    await document.fonts.ready;
    scrollTo(0, top);
  }, y);
  return {
    page,
    async done() {
      await context.close();
      expect(errors).toEqual([]);
    },
  };
}

const rowOf = (page: Page, i: number) => page.locator(".row > a").nth(i);
/** The sheet is at rest in its place. */
const opened = (page: Page) =>
  page.waitForFunction(
    () => document.querySelector(".sheet[open]") && !moves().length,
    null,
    { polling: 20 },
  );
const closed = (page: Page) =>
  page.waitForFunction(() => !document.querySelector(".sheet"), null, {
    polling: 20,
  });
/** What the reader has: the address, the place of the list and the focus. */
const seen = (page: Page) =>
  page.evaluate(() => ({
    path: location.pathname,
    y: scrollY,
    open: !!document.querySelector(".sheet[open]"),
    focus:
      document.activeElement?.getAttribute("href") ??
      document.activeElement?.className,
  }));
/** A row in the middle of the list, and the place of the list with it. */
const NINTH = { y: 333, i: 9, path: "/work/JOB-131" };
const AWAY = { path: "/work", y: NINTH.y, open: false, focus: NINTH.path };

describe.each(WIDTHS)("at %i px", (width) => {
  const ways: Record<string, (page: Page) => Promise<unknown>> = {
    "the back control": (page) => page.locator(".sheet-back").click(),
    Escape: (page) => page.keyboard.press("Escape"),
    // The second one must not leave the page of the reader.
    "two times Escape": async (page) => {
      await page.keyboard.press("Escape");
      await page.keyboard.press("Escape");
    },
    "Back in the history": (page) => page.goBack(),
  };
  // On a phone the sheet covers the page, so there is no dim to press.
  if (width > 760)
    ways["a click on the dim"] = (page) => page.mouse.click(100, 400);

  for (const [name, close] of Object.entries(ways))
    test(`a row opens the sheet, and ${name} closes it`, async () => {
      const { page, done } = await openApp(width, { y: NINTH.y });
      await rowOf(page, NINTH.i).click();
      await opened(page);
      expect(await seen(page)).toEqual({
        path: NINTH.path,
        y: NINTH.y,
        open: true,
        focus: "btn sheet-back",
      });
      await close(page);
      await closed(page);
      expect(await seen(page)).toEqual(AWAY);
      // Nothing else went out of the history.
      await page.goForward();
      await opened(page);
      expect((await seen(page)).path).toBe(NINTH.path);
      await done();
    });

  test.each(["Enter", "Space"])("%s opens the row", async (key) => {
    const { page, done } = await openApp(width);
    await rowOf(page, 2).focus();
    await page.keyboard.press(key);
    await opened(page);
    expect((await seen(page)).focus).toBe("btn sheet-back");
    await done();
  });

  test("Tab goes round in the sheet, in both directions", async () => {
    const { page, done } = await openApp(width);
    await rowOf(page, 2).click();
    await opened(page);
    const stops = () =>
      page.evaluate(() => {
        const at = document.activeElement!;
        return at.closest(".sheet") ? at.className || at.localName : "outside";
      });
    const round = [
      "btn sheet-back",
      "btn sheet-previous",
      "btn sheet-next",
      "input",
      "a",
      "btn primary",
    ];
    const found = [];
    for (let i = 0; i < 7; i++) {
      found.push(await stops());
      await page.keyboard.press("Tab");
    }
    expect(found).toEqual([...round, round[0]]);
    await page.keyboard.press("Shift+Tab");
    await page.keyboard.press("Shift+Tab");
    expect(await stops()).toBe("btn primary");
    await done();
  });

  test("previous and next keep the sheet, and Back goes to the new row", async () => {
    const { page, done } = await openApp(width);
    await rowOf(page, 1).click();
    await opened(page);
    const view = page.locator(".sheet-view");
    await page.keyboard.press("PageDown");
    expect(await view.evaluate((element) => element.scrollTop)).not.toBe(0);
    await page.keyboard.press("ArrowRight");
    expect(await view.evaluate((element) => element.scrollTop)).toBe(0);
    expect(await seen(page)).toMatchObject({ path: "/work/JOB-138" });
    await page.locator(".sheet-previous").click();
    await page.keyboard.press("ArrowLeft");
    expect(await seen(page)).toMatchObject({ path: "/work/JOB-140" });
    // The first item has none before it.
    await page.keyboard.press("ArrowLeft");
    expect(await seen(page)).toMatchObject({ path: "/work/JOB-140" });
    // In a field an arrow moves the caret, and Alt with an arrow is Back.
    await page.locator(".sheet input").focus();
    await page.keyboard.press("ArrowRight");
    expect(await seen(page)).toMatchObject({ path: "/work/JOB-140" });

    // The row of a far item comes into the window.
    await page.locator(".sheet-back").focus();
    for (let i = 0; i < 30; i++) await page.keyboard.press("ArrowRight");
    expect(await seen(page)).toMatchObject({ open: true, y: 0 });
    await page.goBack();
    await closed(page);
    expect((await seen(page)).focus).toBe("/work/JOB-110");
    const box = (await rowOf(page, 30).boundingBox())!;
    expect(box.y).toBeGreaterThan(0);
    expect(box.y + box.height).toBeLessThan(HEIGHT);
    await done();
  });

  test("the page behind does not scroll", async () => {
    const { page, done } = await openApp(width, { y: NINTH.y });
    await rowOf(page, NINTH.i).click();
    await opened(page);
    if (width > 760) {
      await page.mouse.move(100, 400);
      await page.mouse.wheel(0, 500);
      await page.mouse.move(1000, 400);
      for (let i = 0; i < 4; i++) await page.mouse.wheel(0, 900);
      await page.waitForTimeout(200);
    } else {
      await finger(page, 700, -500);
      await finger(page, 700, -500);
    }
    await page.keyboard.press("End");
    await page.keyboard.press("PageDown");
    expect((await seen(page)).y).toBe(NINTH.y);
    await done();
  });

  test("a move uses transform, opacity and clip-path, in its time", async () => {
    const { page, done } = await openApp(width);
    const start = (selector: string) =>
      page.locator(selector).evaluate(async (element: HTMLElement) => {
        element.click();
        while (!moves().length) await new Promise((next) => setTimeout(next));
        const properties = moves().flatMap(({ effect }) =>
          (effect as KeyframeEffect).getKeyframes().flatMap(Object.keys),
        );
        const all = {
          time: Math.max(
            ...moves().map(({ effect }) =>
              Number(effect!.getComputedTiming().endTime),
            ),
          ),
          properties: [...new Set(properties)]
            .filter((name) => !/offset|easing|composite/i.test(name))
            .sort(),
          copy: document.querySelector(".sheet-ghost .row-id")?.textContent,
        };
        return all;
      });
    const cheap = ["clipPath", "opacity", "transform"];
    expect(await start('.row > a[href="/work/JOB-138"]')).toEqual({
      time: 240,
      properties: cheap,
      copy: "JOB-138",
    });
    await opened(page);
    expect(await page.locator(".sheet-ghost, .sheet-edge").count()).toBe(0);
    expect(await start(".sheet-back")).toEqual({
      time: 200,
      properties: cheap,
      copy: "JOB-138",
    });
    await closed(page);
    await done();
  });

  test("a move starts at the row, and an input turns it from where it is", async () => {
    const { page, done } = await openApp(width);
    // Each move stands still until the test sets its time.
    await page.evaluate(() => {
      const animate = Element.prototype.animate;
      Element.prototype.animate = function (...given) {
        const animation = animate.apply(this, given);
        if (!this.closest(".chart")) animation.pause();
        return animation;
      };
      // The watchdog would end the move.
      const wait = window.setTimeout;
      window.setTimeout = ((run: () => void, ms = 0) =>
        ms > 700 ? 0 : wait(run, ms)) as typeof setTimeout;
    });
    const at = (time: number) =>
      page.evaluate((ms) => {
        for (const animation of moves()) animation.currentTime = ms;
      }, time);
    const pose = () =>
      page.evaluate(() => {
        const sheet = document.querySelector(".sheet")!;
        const numbers = getComputedStyle(sheet).clipPath.match(/[\d.]+/g)!;
        const [top = 0, , bottom = top] = numbers.map(Number);
        return {
          top,
          bottom: innerHeight - bottom,
          dim: Number(getComputedStyle(sheet, "::backdrop").opacity),
        };
      });
    const row = (await rowOf(page, 3).boundingBox())!;
    await rowOf(page, 3).click();
    await at(0);
    const first = await pose();
    expect(Math.abs(first.top - row.y)).toBeLessThanOrEqual(1);
    expect(Math.abs(first.bottom - row.y - row.height)).toBeLessThanOrEqual(2);
    expect(first.dim).toBe(0);

    await at(50);
    const half = await pose();
    expect(half.top).toBeLessThan(first.top);
    expect(half.dim).toBeGreaterThan(0.2);
    const turned = () =>
      page.waitForFunction(() =>
        moves().every(({ currentTime }) => !currentTime),
      );
    await page.goBack();
    await turned();
    expect(await pose()).toEqual(half);
    await at(30);
    const back = await pose();
    expect(back.top).toBeGreaterThan(half.top);

    // A press on the row, on its way back, opens it again.
    await page.mouse.click(row.x + 20, row.y + 20);
    await turned();
    expect(await pose()).toEqual(back);
    expect((await seen(page)).path).toBe("/work/JOB-137");
    await done();
  });

  test("with less motion each change is a cut", async () => {
    const { page, done } = await openApp(width, { motion: false, y: NINTH.y });
    await page.evaluate(() => {
      const animate = Element.prototype.animate;
      Element.prototype.animate = function (...given) {
        document.title = "It moves";
        return animate.apply(this, given);
      };
    });
    await rowOf(page, NINTH.i).click();
    await opened(page);
    expect((await seen(page)).focus).toBe("btn sheet-back");
    await page.goBack();
    await closed(page);
    expect(await seen(page)).toEqual(AWAY);
    expect(await page.title()).toBe("An app");
    await done();
  });

  test("a chart in the body draws, and the sheet closes during its draw", async () => {
    const { page, done } = await openApp(width, { y: NINTH.y });
    const row = rowOf(page, NINTH.i);
    await row.click();
    await page.waitForFunction(() =>
      draws().some(({ playState }) => playState === "running"),
    );
    expect(await page.evaluate(() => draws().length)).toBe(4);
    await page.goBack();
    await closed(page);
    expect(await seen(page)).toEqual(AWAY);

    await row.click();
    await opened(page);
    await page.waitForFunction(() => !draws().length);
    const marks = await page
      .locator(".sheet .chart rect")
      .evaluateAll((all) =>
        all.map((mark) => getComputedStyle(mark).transform),
      );
    expect(marks).toEqual(["none", "none", "none", "none"]);
    // The chart is whole, and the way back is the same.
    await page.keyboard.press("Escape");
    await closed(page);
    expect(await seen(page)).toEqual(AWAY);
    await done();
  });

  test("the address of an item opens its sheet over the list", async () => {
    const { page, done } = await openApp(width, { path: "/work/JOB-139" });
    await opened(page);
    expect((await seen(page)).focus).toBe("btn sheet-back");
    await page.keyboard.press("Escape");
    await closed(page);
    expect(await seen(page)).toMatchObject({
      path: "/work",
      focus: "/work/JOB-139",
    });
    await done();
  });

  test("the focus goes to the list when the row is gone", async () => {
    const { page, done } = await openApp(width);
    await rowOf(page, 1).click();
    await opened(page);
    await rowOf(page, 1).evaluate((link) => link.parentElement!.remove());
    await page.goBack();
    await closed(page);
    expect((await seen(page)).focus).toBe("rows");
    await done();
  });
});

/** A finger that goes down at `from`, goes `way` px and rests. */
async function finger(page: Page, from: number, way: number, x = 200) {
  const session = await page.context().newCDPSession(page);
  const send = (type: "touchStart" | "touchMove" | "touchEnd", y = 0) =>
    session.send("Input.dispatchTouchEvent", {
      type,
      touchPoints: type === "touchEnd" ? [] : [{ x, y }],
    });
  await send("touchStart", from);
  // The browser keeps the first 15 px for itself. The drag starts after them,
  // and its way counts from this place.
  const start = from + Math.sign(way) * 20;
  await send("touchMove", start);
  for (let i = 1; i <= 8; i++) {
    await send("touchMove", start + (way * i) / 8);
    await page.waitForTimeout(16);
  }
  // A finger that rests has no speed.
  await page.waitForTimeout(150);
  const top = await page
    .locator(".sheet")
    .evaluate((sheet) => sheet.getBoundingClientRect().top);
  await send("touchEnd");
  return Math.round(top);
}

describe("a drag on a phone", () => {
  for (const [part, from] of [
    ["bar", 30],
    ["content", 400],
  ] as const) {
    test(`of 31% on the ${part} closes the sheet`, async () => {
      const { page, done } = await openApp(390, { y: NINTH.y });
      await rowOf(page, NINTH.i).click();
      await opened(page);
      const way = 0.31 * HEIGHT;
      expect(await finger(page, from, way)).toBe(Math.round(way));
      await closed(page);
      expect(await seen(page)).toEqual(AWAY);
      await done();
    });

    test(`of 10% on the ${part} does not`, async () => {
      const { page, done } = await openApp(390);
      await rowOf(page, 1).click();
      await opened(page);
      const way = 0.1 * HEIGHT;
      expect(await finger(page, from, way)).toBe(Math.round(way));
      await opened(page);
      expect((await seen(page)).open).toBe(true);
      expect((await page.locator(".sheet").boundingBox())!.y).toBe(0);
      await done();
    });
  }

  test("in content that can scroll up is a scroll", async () => {
    const { page, done } = await openApp(390);
    await rowOf(page, 1).click();
    await opened(page);
    const view = page.locator(".sheet-view");
    await view.evaluate((element) => element.scrollTo(0, 400));
    expect(await finger(page, 200, 300)).toBe(0);
    expect(await view.evaluate((element) => element.scrollTop)).toBeLessThan(
      400,
    );
    expect((await seen(page)).open).toBe(true);
    await done();
  });
});

test("a click with a modifier key or the middle button opens a new tab", async () => {
  const { page, done } = await openApp(1360);
  for (const how of [
    { modifiers: ["Control" as const] },
    { button: "middle" as const },
  ]) {
    const [tab] = await Promise.all([
      page.context().waitForEvent("page"),
      rowOf(page, 2).click(how),
    ]);
    await tab.waitForURL("**/work/JOB-138");
    await tab.close();
    expect(await seen(page)).toMatchObject({ path: "/work", open: false });
  }
  await done();
});

test("a double click opens the row, and does not close it", async () => {
  const { page, done } = await openApp(1360);
  await rowOf(page, 2).dblclick({ position: { x: 20, y: 20 } });
  await opened(page);
  expect((await seen(page)).open).toBe(true);
  // A press that starts in the sheet and ends beside it selects text.
  await page.mouse.move(1000, 400);
  await page.mouse.down();
  await page.mouse.move(300, 410);
  await page.mouse.up();
  await opened(page);
  expect((await seen(page)).open).toBe(true);
  await done();
});
