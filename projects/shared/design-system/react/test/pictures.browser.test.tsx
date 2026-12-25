import {
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { renderToStaticMarkup } from "react-dom/server";
import { afterAll, beforeAll, expect, test } from "vitest";
import { launchBrowser } from "../../check/browser.mjs";
import { build } from "../../kit/build.mjs";
import type { StateKey } from "../src/states.ts";
import { kitStates, read } from "./files.ts";
import { plainParts, ReactParts } from "./parts.tsx";

const WIDTH = 390;
const STATES = kitStates();

/** `name=path` of each font file. A path starts at the root of the sandbox. */
const FONTS = new Map(
  (process.env.FONT_FILES ?? "").split(" ").map((font) => {
    const [name = "", path = ""] = font.split("=");
    return [name, resolve(process.env.FONT_ROOT ?? "", path)];
  }),
);

/** What an app has of its own: its fonts and its rules for plain elements.
 * They stand in a layer before the parts, as the reset of an app does. */
const APP = `@layer app {\n${read("kit/src/pieces/fonts.css")}${read("kit/src/pieces/base.css")}}\n`;
/** The room around the parts, the same in both pages. */
const ROOM = "main { padding: 16px; --section-gap: 24px; }";

const STYLE = read("react/src/parts.css");
const KIT: string = build()["kit.css"];
const PLAIN = plainParts(STATES);
const REACT = renderToStaticMarkup(
  <ReactParts states={STATES.map(([key]) => key as StateKey)} />,
);

const pageOf = (css: string, parts: string) =>
  `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Parts</title><style>${css}</style><style>${ROOM}</style></head><body><main>${parts}</main></body></html>`;

let browser: Awaited<ReturnType<typeof launchBrowser>>;
// The browser unpacks into TMPDIR. A folder of its own keeps two tests apart.
const folder = mkdtempSync(join(process.env.TEST_TMPDIR ?? tmpdir(), "react-"));
beforeAll(async () => {
  process.env.TMPDIR = folder;
  browser = await launchBrowser();
});
afterAll(async () => {
  await browser?.close();
  rmSync(folder, { recursive: true, force: true });
});

/** Opens two pages side by side: the plain markup with the kit on the left,
 * and the parts with the style of the package on the right. */
async function sideBySide(theme: "light" | "dark", right = REACT, css = STYLE) {
  const pages = new Map([
    ["/left", pageOf(KIT, PLAIN)],
    ["/right", pageOf(APP + css, right)],
    [
      "/",
      `<!doctype html><html lang="en"><head><title>Both</title><style>
        body { margin: 0; display: flex; gap: 20px; background: #808080; }
        iframe { width: ${WIDTH}px; height: 400px; border: 0; }
      </style></head><body><iframe src="/left"></iframe><iframe src="/right"></iframe></body></html>`,
    ],
  ]);
  const context = await browser.newContext({
    viewport: { width: 2 * WIDTH + 20, height: 400 },
    colorScheme: theme,
    deviceScaleFactor: 2,
  });
  await context.route("**/*", (route) => {
    const path = new URL(route.request().url()).pathname;
    const body = pages.get(path);
    if (body) return route.fulfill({ contentType: "text/html", body });
    const font = FONTS.get(path.slice(1));
    return font
      ? route.fulfill({ contentType: "font/woff2", body: readFileSync(font) })
      : route.abort();
  });
  const page = await context.newPage();
  await page.goto("http://parts.test/");
  const frames = page.frames().slice(1);
  expect(frames).toHaveLength(2);
  for (const frame of frames)
    expect(
      await frame.evaluate(async () => {
        await document.fonts.ready;
        const { scrollWidth, scrollHeight } = document.documentElement;
        return {
          font: document.fonts.check('600 14px "Source Sans 3"'),
          fits: scrollWidth <= innerWidth && scrollHeight <= innerHeight,
        };
      }),
    ).toEqual({ font: true, fits: true });
  const [left, both] = [
    await page.locator("iframe").first().screenshot(),
    await page.screenshot(),
  ];
  const picture = await page.locator("iframe").last().screenshot();
  const marks = await frames[1]?.evaluate(() =>
    [...document.querySelectorAll(".state")].map(
      (state) => getComputedStyle(state, "::before").maskImage,
    ),
  );
  await context.close();
  return { equal: left.equals(picture), both, marks: marks ?? [] };
}

const out = process.env.TEST_UNDECLARED_OUTPUTS_DIR;

for (const theme of ["light", "dark"] as const) {
  test(`the parts have the picture of the kit, ${theme}`, async () => {
    const { equal, both, marks } = await sideBySide(theme);
    if (out) {
      mkdirSync(out, { recursive: true });
      writeFileSync(join(out, `side-by-side-${theme}.png`), both);
    }
    expect(equal, "the two pictures differ").toBe(true);

    expect(marks).toHaveLength(7);
    expect(new Set(marks).size).toBe(7);
    for (const mark of marks) expect(mark).toMatch(/^url\("data:image/);
  });

  test(`the comparison sees one changed value, ${theme}`, async () => {
    const style = STYLE.replace("--mark-size: 14px", "--mark-size: 13px");
    expect(style).not.toBe(STYLE);
    expect((await sideBySide(theme, REACT, style)).equal).toBe(false);

    const word = REACT.replace(">Queued<", ">Queue<");
    expect(word).not.toBe(REACT);
    expect((await sideBySide(theme, word)).equal).toBe(false);
  });
}
