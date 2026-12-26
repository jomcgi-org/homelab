// Opens the pages of the real memory viewer in headless Chromium, with an
// invented store (fake.mjs). It measures each page with the house page check
// and writes its pictures at 390 px and 1360 px, light and dark.
// VIEWER is the program of the viewer.
import assert from "node:assert/strict";
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { after, before, test } from "node:test";
import { launchBrowser } from "../../../../shared/design-system/check/browser.mjs";
import {
  checkUrl,
  faultLine,
} from "../../../../shared/design-system/check/check.mjs";
import { GARDEN, startViewer } from "./fake.mjs";

const out = resolve(process.env.TEST_UNDECLARED_OUTPUTS_DIR ?? "pictures");
mkdirSync(out, { recursive: true });

let browser;
let viewer;
before(async () => {
  viewer = await startViewer(resolve(process.env.VIEWER));
  browser = await launchBrowser();
});
after(async () => {
  await browser?.close();
  await viewer?.close();
});

/** Waits until the page shows these words. */
const shows = (page, words) =>
  page.getByText(words).filter({ visible: true }).first().waitFor();

/**
 * One page: its pictures, and no fault. `steps` brings the page to the state
 * of the picture. The browser logs each answer that is an error, so `fails`
 * says that the page asks for one.
 */
async function look(name, url, steps, { fails = false } = {}) {
  const { faults, screenshots } = await checkUrl(url, {
    browser,
    ready: steps,
    screenshots: true,
  });
  for (const { width, theme, png } of screenshots)
    writeFileSync(join(out, `${name}-${width}-${theme}.png`), png);
  assert.deepEqual(
    faults
      .filter((f) => !(fails && /^Failed to load resource/.test(f.value)))
      .map(faultLine),
    [],
  );
}

const member = () => `${viewer.member}/${GARDEN}/`;
const admin = () => `${viewer.admin}/admin/${GARDEN}/`;
const loaded = (page) => shows(page, /seed swap is on/);

test("the style has the values of the house", () => {
  const css = readFileSync(
    new URL("../static/app.css", import.meta.url),
    "utf8",
  );
  const own = css.replace(/^\/\* kit-block:begin[^]*kit-block:end \*\/$/m, "");
  assert.notEqual(own, css);
  assert.doesNotMatch(own, /#[\da-f]{3,8}\b|\b(?:rgb|hsl|oklch)a?\(/i);
  // The policy of the pages permits no image of the block.
  assert.doesNotMatch(css, /url\(|outline: none/);
});

test("the root page", async () => {
  await look("root-member", `${viewer.member}/`);
  await look("root-admin", `${viewer.admin}/`);
  await look("root-nobody", `${viewer.nobody}/`);
});

test("a server page", async () => {
  await look("server-member", member(), loaded);
  await look("server-admin", admin(), loaded);
});

test("a search", async () => {
  await look("search", member(), async (page) => {
    await loaded(page);
    await page.locator("#q").fill("tomatoes");
    await shows(page, /Two sorts/);
    await page.getByText(/seed swap is on/).waitFor({ state: "detached" });
  });
});

test("a store that fails", async () => {
  viewer.faults.store = (path) => path.endsWith("/list");
  try {
    await look("store-fails", member(), (page) => shows(page, /unavailable/), {
      fails: true,
    });
  } finally {
    viewer.faults.store = () => false;
  }
});
