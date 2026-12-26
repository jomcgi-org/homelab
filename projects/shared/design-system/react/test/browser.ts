// A page in headless Chromium, with the parts, the kit and the fonts.
import {
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { build as bundle, type Rollup } from "vite";
import { afterAll, beforeAll } from "vitest";
import { launchBrowser } from "../../check/browser.mjs";
import { build } from "../../kit/build.mjs";
import { read } from "./files.ts";
import type { Drawing } from "./parts.tsx";

/** `name=path` of each font file. A path starts at the root of the sandbox. */
const FONTS = new Map(
  (process.env.FONT_FILES ?? "").split(" ").map((font) => {
    const [name = "", path = ""] = font.split("=");
    return [name, resolve(process.env.FONT_ROOT ?? "", path)];
  }),
);
const FACES = read("kit/src/pieces/fonts.css");

const kit: Record<string, string> = build();
export const KIT = { css: kit["kit.css"] ?? "", js: kit["kit.js"] ?? "" };

/** What an app gives the parts: the font, the ground and the room. */
export const APP = `${FACES}
  html { background: var(--ground); }
  body {
    container: page / inline-size;
    margin: 0;
    font: 400 var(--read-size) / var(--read-leading) var(--font-text);
    color: var(--ink);
  }
  .room { height: 1500px; }`;

let browser: Awaited<ReturnType<typeof launchBrowser>>;
/** The script and the style of the parts as an app builds them, minified. */
export const LIVE = { css: "", js: "" };

/** Builds the parts as an app does, or as its developer does. */
export async function buildLive(mode: "production" | "development") {
  // The test runner sets another value, and the build reads this one.
  process.env.NODE_ENV = mode;
  const [{ output }] = (await bundle({
    configFile: false,
    logLevel: "error",
    mode,
    define: { "process.env.NODE_ENV": JSON.stringify(mode) },
    build: {
      write: false,
      target: "esnext",
      // As the apps of this repository: the build keeps light-dark().
      cssTarget: false,
      minify: true,
      cssMinify: true,
      lib: {
        entry: fileURLToPath(new URL("live.tsx", import.meta.url)),
        formats: ["iife"],
        name: "live",
      },
    },
  })) as [Rollup.RollupOutput];
  const live = { css: "", js: "" };
  for (const file of output)
    if (file.type === "chunk") live.js += file.code;
    else if (file.fileName.endsWith(".css")) live.css += String(file.source);
  return live;
}

// The browser unpacks into TMPDIR. A folder of its own keeps two tests apart.
const folder = mkdtempSync(join(process.env.TEST_TMPDIR ?? tmpdir(), "live-"));
beforeAll(async () => {
  process.env.TMPDIR = folder;
  browser = await launchBrowser();
  Object.assign(LIVE, await buildLive("production"));
});
afterAll(async () => {
  await browser?.close();
  rmSync(folder, { recursive: true, force: true });
});

export type Theme = "light" | "dark";

type OpenedPage = Awaited<ReturnType<(typeof browser)["newPage"]>>;
/** Loads each font that the style of the page names. `document.fonts.ready`
 * waits only for the fonts of the text that the page has now. A page that opens
 * empty has none, and then its first drawing is in a fallback font. */
export const fontsOf = (page: OpenedPage) =>
  page.evaluate(async () => {
    await Promise.all([...document.fonts].map((face) => face.load()));
  });

/** Opens a page and waits for its fonts. With `motion`, the reader does not ask
 * for less motion. With `now`, the clock of the page has that time and stands
 * still, and only the test moves it. */
export async function openPage(
  html: string,
  {
    width = 390,
    theme = "light" as Theme,
    motion = false,
    script = true,
    now = "",
  } = {},
) {
  const context = await browser.newContext({
    viewport: { width, height: width < 760 ? 844 : 900 },
    colorScheme: theme,
    reducedMotion: motion ? "no-preference" : "reduce",
    javaScriptEnabled: script,
    timezoneId: now ? "UTC" : undefined,
  });
  if (now) {
    await context.clock.install({ time: now });
    await context.clock.pauseAt(now);
  }
  await context.route("**/*", (route) => {
    const name = new URL(route.request().url()).pathname.split("/").at(-1);
    if (!name) return route.fulfill({ contentType: "text/html", body: html });
    if (name === "kit.css")
      return route.fulfill({ contentType: "text/css", body: KIT.css });
    if (name === "kit.js")
      return route.fulfill({ contentType: "text/javascript", body: KIT.js });
    const font = FONTS.get(name);
    return font
      ? route.fulfill({ contentType: "font/woff2", body: readFileSync(font) })
      : route.abort();
  });
  const page = await context.newPage();
  await page.goto("http://parts.test/");
  await fontsOf(page);
  return page;
}

/** A page with one style and, if it has one, its script at the end. */
export const pageOf = (css: string, body: string, script = "") =>
  `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Parts</title><style>${css}</style></head><body><main>${body}</main>${
    script && `<script>${script.replaceAll("</script", "<\\/script")}</script>`
  }</body></html>`;

/** What the kit draws for each table of a page. */
export async function drawingsOf(html: string, options = {}) {
  const page = await openPage(html, options);
  const drawings: Drawing[] = await page.evaluate(() =>
    [...document.querySelectorAll<HTMLElement>(".chart")].map((chart) => ({
      type: chart.dataset.type ?? "",
      html: chart.innerHTML,
    })),
  );
  await page.context().close();
  return drawings;
}

/** Keeps a picture with the outputs of the test. */
export function keep(name: string, picture: Buffer) {
  const out = process.env.TEST_UNDECLARED_OUTPUTS_DIR;
  if (!out) return;
  mkdirSync(out, { recursive: true });
  writeFileSync(join(out, `${name}.png`), picture);
}

type OpenPage = Awaited<ReturnType<typeof openPage>>;
export type Point = { x: number; y: number };
/** Moves a finger from place to place. `null` lifts it, and with `"cancel"` the
 * browser takes it. */
export async function finger(
  page: OpenPage,
  ...places: (Point | "cancel" | null)[]
) {
  const cdp = await page.context().newCDPSession(page);
  await cdp.send("Emulation.setTouchEmulationEnabled", { enabled: true });
  for (const [i, place] of places.entries()) {
    const down = i ? "touchMove" : "touchStart";
    await cdp.send("Input.dispatchTouchEvent", {
      type:
        place === "cancel" ? "touchCancel" : place === null ? "touchEnd" : down,
      touchPoints: place === "cancel" || place === null ? [] : [place],
    });
    // The browser gives the moves of a finger to the page once a frame.
    await page.evaluate(() => new Promise(requestAnimationFrame));
  }
}
