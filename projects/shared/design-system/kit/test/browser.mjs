// What a browser test needs: the built kit and its fonts, one browser for all
// the test files, and a page at a width, in a theme.
import {
  copyFileSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { basename, dirname, join, resolve } from "node:path";
import { after } from "node:test";
import { launchBrowser } from "../../check/browser.mjs";
import { checkPage, faultLine, LIB_URL } from "../../check/check.mjs";
import { artifactPolicy } from "../../check/policy.mjs";

const read = (path) => readFileSync(new URL(path, import.meta.url), "utf8");
const policy = artifactPolicy(
  read("../../../../home-cluster/platform/edge/chart/values.yaml"),
);

// The browser unpacks into TMPDIR. A folder of its own keeps two tests apart.
const root = mkdtempSync(join(process.env.TEST_TMPDIR ?? tmpdir(), "kit-"));
process.env.TMPDIR = root;

/** The folder that answers `https://artifact.jomcgi.dev/_lib/`. */
export const libDir = join(root, "lib");
mkdirSync(libDir);
const built = dirname(resolve(process.env.BUILT_CSS));
for (const file of ["kit.css", "kit.js"])
  copyFileSync(join(built, file), join(libDir, file));
const fontFiles = new Map(
  process.env.FONT_FILES.split(" ").map((font) => font.split("=")),
);
const css = readFileSync(join(libDir, "kit.css"), "utf8");
for (const [, name] of css.matchAll(/url\("([^":]+\.woff2)"\)/g))
  copyFileSync(fontFiles.get(name), join(libDir, name));

/** The font families of the kit. */
export const FONTS = [
  ...new Set(
    [...css.matchAll(/@font-face \{\s*font-family: "([^"]+)"/g)].map(
      (match) => match[1],
    ),
  ),
];

let browser;
const launched = () => (browser ??= launchBrowser());
after(async () => {
  await (await browser)?.close();
  rmSync(root, { recursive: true, force: true });
});

/** The time of each page, so no test depends on the day of its run. */
export const NOW = "2026-12-22T12:00:00Z";

/** The text of a file of `pages/`, or the text itself. */
const htmlOf = (page) =>
  page.endsWith(".html") ? read(`../pages/${page}`) : page;

const PAGE_URL = "http://page.test/";
const TYPES = {
  ".css": "text/css",
  ".js": "text/javascript",
  ".json": "application/json",
  ".svg": "image/svg+xml",
};
const typeOf = (name) => TYPES[name.slice(name.lastIndexOf("."))];

/**
 * Opens a file of `pages/` or the text of a page, and waits for its fonts.
 * Returns the Playwright page. The browser closes it after the last test.
 * The page reads the time `now`. With `stopped`, its timers stand still too,
 * and only the test moves them, with `clock.runFor` of the page. `zone` is the
 * time zone of the reader. With `motion`, the reader does not ask
 * for less motion.
 *
 * With `site`, the page is one of a server with files of its own, and not of the
 * artifact service: `site.policy` is its policy, and `site.files` has the text of
 * each file by its name, or a promise of it. The page and its files have one
 * origin. `before` gets the Playwright page before it opens.
 */
export async function openPage(
  page,
  {
    width = 390,
    theme = "light",
    script = true,
    now = NOW,
    stopped = false,
    zone = "UTC",
    motion = false,
    site = undefined,
    before = undefined,
  } = {},
) {
  const context = await (
    await launched()
  ).newContext({
    viewport: { width, height: width < 760 ? 844 : 900 },
    colorScheme: theme,
    javaScriptEnabled: script,
    reducedMotion: motion ? "no-preference" : "reduce",
    timezoneId: zone,
  });
  if (stopped) {
    await context.clock.install({ time: now });
    await context.clock.pauseAt(now);
  } else await context.clock.setFixedTime(now);
  await context.route("**/*", async (route) => {
    const url = route.request().url();
    if (url === PAGE_URL)
      return route.fulfill({
        contentType: "text/html; charset=utf-8",
        headers: { "content-security-policy": site?.policy ?? policy },
        body: htmlOf(page),
      });
    const own = url.startsWith(PAGE_URL) && url.slice(PAGE_URL.length);
    if (site && Object.hasOwn(site.files, own))
      return route.fulfill({
        contentType: typeOf(own),
        body: await site.files[own],
      });
    if (!url.startsWith(LIB_URL)) return route.abort("blockedbyclient");
    const name = basename(new URL(url).pathname);
    return route.fulfill({
      contentType: typeOf(name) ?? "font/woff2",
      // The policy gives the page an opaque origin, so a font needs this.
      headers: { "access-control-allow-origin": "*" },
      path: join(libDir, name),
    });
  });
  const tab = await context.newPage();
  await before?.(tab);
  await tab.goto(PAGE_URL);
  await tab.evaluate(() => document.fonts.ready.then(() => {}));
  return tab;
}

/** The faults of a page in the four states of the check library, as lines. */
export async function faultsOf(page, options) {
  const { faults } = await checkPage(htmlOf(page), {
    policy,
    libDir,
    fonts: FONTS,
    browser: await launched(),
    now: NOW,
    ...options,
  });
  return faults.map(faultLine);
}
