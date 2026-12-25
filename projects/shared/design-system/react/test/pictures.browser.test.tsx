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
/** The nine states and the Foot fit, also with the margins of a plain list. */
const HEIGHT = 520;
const STATES = kitStates();

/** `name=path` of each font file. A path starts at the root of the sandbox. */
const FONTS = new Map(
  (process.env.FONT_FILES ?? "").split(" ").map((font) => {
    const [name = "", path = ""] = font.split("=");
    return [name, resolve(process.env.FONT_ROOT ?? "", path)];
  }),
);

const FACES = read("kit/src/pieces/fonts.css");
/** What each host gives the parts: a font, the ground and the room. */
const HOST = `${FACES}
  body {
    margin: 0;
    font: 400 var(--read-size) / var(--read-leading) var(--font-text);
    color: var(--ink);
    background: var(--ground);
  }`;
const HOSTS = {
  // The rules of the kit for plain elements, in a layer before the parts.
  base: `@layer app {\n${FACES}${read("kit/src/pieces/base.css")}}\n`,
  // Each element of the parts has the defaults of the browser.
  plain: HOST,
  // The rules of the Astryx reset that reach an element of the parts.
  astryx: `@layer reset, astryx-base, astryx-theme;
    @layer reset {
      :where(h1, h2, h3, h4, h5, h6, p, blockquote, figure, pre, dl, dd) {
        margin: 0;
      }
      :where(a) {
        color: inherit;
        text-decoration: inherit;
      }
    }
    ${HOST}`,
};
type Theme = "light" | "dark";
/** The room around the parts, the same in both pages. */
const ROOM = "main { padding: 16px; --section-gap: 24px; }";

const STYLE = read("react/src/parts.css");
/** The style with a Foot that leaves its margins and its links to the host. */
const LEANING = STYLE.replace(
  /(\.prov(?: dd)? \{[^}]*?) +margin: 0;\n/g,
  "$1",
).replace(/ +\.prov a \{[^}]*\}\n/, "");
/** The faults of that style. A browser has a link colour for each theme. */
const lost = (host: "plain" | "astryx", theme: Theme) =>
  host === "astryx"
    ? ["line of a: none"]
    : [
        "margin of dl: 14px 0px",
        "margin of dd: 0px 0px 0px 40px",
        `colour of a: ${theme === "light" ? "rgb(0, 0, 238)" : "rgb(158, 158, 255)"}`,
      ];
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

/** What a host changes in the elements of a Foot. It runs in the page. */
function footFaults() {
  const faults: string[] = [];
  const see = (name: string, value: string, wanted: string) => {
    if (value !== wanted) faults.push(`${name}: ${value}`);
  };
  for (const list of document.querySelectorAll(".prov, .prov dd"))
    see(`margin of ${list.localName}`, getComputedStyle(list).margin, "0px");
  for (const link of document.querySelectorAll(".prov dd > a")) {
    const { color, textDecorationLine } = getComputedStyle(link);
    see("line of a", textDecorationLine, "underline");
    see("colour of a", color, getComputedStyle(link.parentElement!).color);
  }
  return [...new Set(faults)];
}

/** Opens two pages side by side: the plain markup with the kit on the left,
 * and the parts in a host with the style of the package on the right. */
async function sideBySide(
  theme: Theme,
  { host = "base" as keyof typeof HOSTS, parts = REACT, css = STYLE } = {},
) {
  const pages = new Map([
    ["/left", pageOf(KIT, PLAIN)],
    ["/right", pageOf(HOSTS[host] + css, parts)],
    [
      "/",
      `<!doctype html><html lang="en"><head><title>Both</title><style>
        body { margin: 0; display: flex; gap: 20px; background: #808080; }
        iframe { width: ${WIDTH}px; height: ${HEIGHT}px; border: 0; }
      </style></head><body><iframe src="/left"></iframe><iframe src="/right"></iframe></body></html>`,
    ],
  ]);
  const context = await browser.newContext({
    viewport: { width: 2 * WIDTH + 20, height: HEIGHT },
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
  const faults = await frames[1]?.evaluate(footFaults);
  await context.close();
  return {
    equal: left.equals(picture),
    both,
    marks: marks ?? [],
    faults: faults ?? [],
  };
}

/** Keeps a picture with the outputs of the test. */
function keep(name: string, picture: Buffer) {
  const out = process.env.TEST_UNDECLARED_OUTPUTS_DIR;
  if (!out) return;
  mkdirSync(out, { recursive: true });
  writeFileSync(join(out, `${name}.png`), picture);
}

for (const theme of ["light", "dark"] as const) {
  test(`the parts have the picture of the kit, ${theme}`, async () => {
    const { equal, both, marks } = await sideBySide(theme);
    keep(`side-by-side-${theme}`, both);
    expect(equal, "the two pictures differ").toBe(true);

    expect(marks).toHaveLength(9);
    expect(new Set(marks).size).toBe(9);
    for (const mark of marks) expect(mark).toMatch(/^url\("data:image/);
  });

  test(`the comparison sees one changed value, ${theme}`, async () => {
    const style = STYLE.replace("--mark-size: 14px", "--mark-size: 13px");
    expect(style).not.toBe(STYLE);
    expect((await sideBySide(theme, { css: style })).equal).toBe(false);

    const word = REACT.replace(">Queued<", ">Queue<");
    expect(word).not.toBe(REACT);
    expect((await sideBySide(theme, { parts: word })).equal).toBe(false);
  });

  for (const host of ["plain", "astryx"] as const)
    test(`the Foot gives its elements their look, ${host}, ${theme}`, async () => {
      const { both, faults } = await sideBySide(theme, { host });
      keep(`host-${host}-${theme}`, both);
      expect(faults).toEqual([]);

      const without = await sideBySide(theme, { host, css: LEANING });
      expect(without.faults).toEqual(lost(host, theme));
    });
}
