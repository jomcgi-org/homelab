// The not-found page as a list of links, on the built site in Chromium
// (HOME-2735). CI target :small_pages_browser_test.
// Usage: node small-pages-browser.mjs <dist>
import assert from "node:assert/strict";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { after, before, test } from "node:test";
import { launchBrowser } from "../../shared/design-system/check/browser.mjs";
import { BEACON, siteServer } from "./preview-shots.mjs";

const dist = resolve(process.argv[2] ?? "dist");
// Chromium treats an existing output as unpacked, so this process gets a
// folder of its own.
const root = mkdtempSync(join(process.env.TEST_TMPDIR ?? tmpdir(), "small-"));
process.env.TMPDIR = root;
const server = siteServer(dist, root);
let browser;
before(async () => {
  await new Promise((done) => server.listen(0, "127.0.0.1", done));
  browser = await launchBrowser();
});
after(async () => {
  await browser?.close();
  server.closeAllConnections();
  await new Promise((done) => server.close(done));
  rmSync(root, { recursive: true, force: true });
});

/** Opens an address of the site in a tab of its own. */
async function open(t, path, { width = 1360, ...options } = {}) {
  const context = await browser.newContext({
    viewport: { width, height: 900 },
    ...options,
  });
  t.after(() => context.close());
  const page = await context.newPage();
  const faults = [];
  page.on("pageerror", ({ message }) => faults.push(message));
  const { origin } = new URL(`http://127.0.0.1:${server.address().port}`);
  await page.route(
    (url) => url.origin !== origin,
    (route) =>
      route.request().url() === BEACON
        ? route.fulfill({ contentType: "text/javascript", body: "" })
        : route.abort(),
  );
  const response = await page.goto(origin + path, { waitUntil: "networkidle" });
  if (options.javaScriptEnabled !== false)
    await page.evaluate(() => document.fonts.ready.then(() => {}));
  return { page, status: response.status(), faults };
}

test("a dead link gives a row for each section, also with no script", async (t) => {
  for (const javaScriptEnabled of [false, true]) {
    const { page, status, faults } = await open(t, "/no/such/page", {
      javaScriptEnabled,
    });
    assert.equal(status, 404);
    const linksIn = (selector) =>
      page
        .locator(selector)
        .evaluateAll((all) => all.map((link) => link.getAttribute("href")));
    // The menu of a phone has each section too, and both read sections.ts.
    const sections = await linksIn(".site-menu-all a");
    assert.ok(sections.length > 5);
    assert.deepEqual(await linksIn("main a"), sections);
    for (const link of await page.locator("main a").all())
      assert.match((await link.innerText()).trim(), /^\S.*\n+\S.*$/);
    assert.deepEqual(faults, []);
  }
});

test("each row is a target for a finger, and is as wide as its list", async (t) => {
  for (const width of [390, 1360]) {
    const { page } = await open(t, "/no/such/page", { width, hasTouch: true });
    const rows = await page.locator("main li").evaluateAll((all) =>
      all.map((row) => {
        const link = row.querySelector("a").getBoundingClientRect();
        return {
          height: link.height,
          rest: row.parentElement.getBoundingClientRect().width - link.width,
        };
      }),
    );
    assert.ok(rows.length > 5);
    for (const { height, rest } of rows) {
      assert.ok(height >= 44, `${width} px: a row is ${height} px high`);
      assert.ok(rest < 1, `${width} px: a row leaves ${rest} px`);
    }
    const low = await page
      .locator("a:visible, summary:visible")
      .evaluateAll((all) =>
        all
          .filter((each) => each.getBoundingClientRect().height < 44)
          .map((each) => each.textContent),
      );
    assert.deepEqual(low, []);
  }
});
