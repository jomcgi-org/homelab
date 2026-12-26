// A page in headless Chromium, with the parts, the kit and the fonts.
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { build as bundle, type Rollup } from "vite";
import { afterAll, beforeAll } from "vitest";
import { launchBrowser } from "../../check/browser.mjs";
import { cssOf } from "../../kit/blocks.mjs";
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

/** What an app gives the parts: the font, the ground and the room. The look of
 * a kit chart is a block of the app, because no part draws a chart. A block does
 * not hold the look that ranked bars add to it. */
export const APP = `${FACES}${cssOf(["chart"])}
  @layer grammar { ${read("kit/src/grammar/chart-hbars.css")} }
  body {
    container: page / inline-size;
    margin: 0;
    font: 400 var(--read-size) / var(--read-leading) var(--font-text);
    color: var(--ink);
    background: var(--ground);
  }
  .room { height: 1500px; }`;

let browser: Awaited<ReturnType<typeof launchBrowser>>;
/** The script and the style of the parts as an app builds them, minified. */
export const LIVE = { css: "", js: "" };

// The browser unpacks into TMPDIR. A folder of its own keeps two tests apart.
const folder = mkdtempSync(join(process.env.TEST_TMPDIR ?? tmpdir(), "live-"));
beforeAll(async () => {
  process.env.TMPDIR = folder;
  browser = await launchBrowser();
  // The test runner sets another value, and then the build is one for a developer.
  process.env.NODE_ENV = "production";
  const [{ output }] = (await bundle({
    configFile: false,
    logLevel: "error",
    define: { "process.env.NODE_ENV": '"production"' },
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
  for (const file of output)
    if (file.type === "chunk") LIVE.js += file.code;
    else if (file.fileName.endsWith(".css")) LIVE.css += String(file.source);
});
afterAll(async () => {
  await browser?.close();
  rmSync(folder, { recursive: true, force: true });
});

export type Theme = "light" | "dark";

/** Opens a page and waits for its fonts. With `motion`, the reader does not ask
 * for less motion. */
export async function openPage(
  html: string,
  { width = 390, theme = "light" as Theme, motion = false, script = true } = {},
) {
  const context = await browser.newContext({
    viewport: { width, height: width < 760 ? 844 : 900 },
    colorScheme: theme,
    reducedMotion: motion ? "no-preference" : "reduce",
    javaScriptEnabled: script,
  });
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
  await page.evaluate(() => document.fonts.ready.then(() => {}));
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
