// The pages of the blog under the headers of the site, in Chromium (HOME-2745).
// CI target :blog_browser_test.
// Usage: node blog-browser.mjs <dist> <folder of the factory fixtures>
import assert from "node:assert/strict";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { after, before, test } from "node:test";
import { launchBrowser } from "../../shared/design-system/check/browser.mjs";
import { BEACON, siteServer } from "./preview-shots.mjs";
import { posts } from "./site-inputs.mjs";

const [dist, fixtures] = process.argv.slice(2).map((path) => resolve(path));
// Chromium treats an existing output as unpacked, so this process gets a
// folder of its own.
const root = mkdtempSync(join(process.env.TEST_TMPDIR ?? tmpdir(), "blog-"));
process.env.TMPDIR = root;
const server = siteServer(dist, fixtures);
let browser;
let origin;
before(async () => {
  await new Promise((done) => server.listen(0, "127.0.0.1", done));
  origin = `http://127.0.0.1:${server.address().port}`;
  browser = await launchBrowser();
});
after(async () => {
  await browser?.close();
  server.closeAllConnections();
  await new Promise((done) => server.close(done));
  rmSync(root, { recursive: true, force: true });
});

const PHONE = {
  viewport: { width: 390, height: 844 },
  isMobile: true,
  hasTouch: true,
};
const WIDE = { viewport: { width: 1360, height: 900 } };

/** Opens a page of the site and collects its errors. */
async function open(t, path, options) {
  const context = await browser.newContext(options);
  t.after(() => context.close());
  const page = await context.newPage();
  const errors = [];
  page.on("pageerror", (error) => errors.push(error.message));
  page.on("console", (message) => {
    if (message.type() === "error") errors.push(message.text());
  });
  await page.route(
    (url) => url.origin !== origin,
    (route) =>
      route.request().url() === BEACON
        ? route.fulfill({ contentType: "text/javascript", body: "" })
        : route.abort(),
  );
  await page.goto(origin + path, { waitUntil: "networkidle" });
  await page.evaluate(() => document.fonts.ready);
  return { page, errors };
}

test("the first screen of a phone has the title of each post", async (t) => {
  const { page, errors } = await open(t, "/blog", PHONE);
  const newest = posts.slice(0, 3);
  assert.equal(newest.length, 3);
  for (const { title } of newest) {
    const box = await page.getByText(title, { exact: true }).boundingBox();
    assert.ok(box, title);
    assert.ok(box.y >= 0 && box.y + box.height <= 844, `${title}: ${box.y}`);
  }
  const low = await page
    .locator("main a")
    .evaluateAll((links) =>
      links
        .map((link) => link.getBoundingClientRect())
        .filter(({ width, height }) => width < 44 || height < 44),
    );
  assert.deepEqual(low, []);
  assert.deepEqual(errors, []);
});

test("a row is one link, and Back returns to the tag", async (t) => {
  const { page, errors } = await open(t, "/blog?tag=homelab", WIDE);
  const tagged = posts.filter(({ tags }) => tags.includes("homelab"));
  const rows = page.locator(".blog-row");
  await page.getByText("Posts with the tag homelab").waitFor();
  assert.equal(await rows.count(), tagged.length);
  const loads = [];
  page.on("load", () => loads.push(page.url()));
  await page.getByRole("link", { name: "All posts" }).click();
  await page.waitForURL(`${origin}/blog`);
  assert.equal(await rows.count(), posts.length);
  await page.goBack();
  await page.getByText("Posts with the tag homelab").waitFor();
  assert.equal(page.url(), `${origin}/blog?tag=homelab`);
  assert.deepEqual(loads, []);
  // The edge of a row is a part of its link.
  const box = await rows.first().boundingBox();
  await page.mouse.click(box.x + box.width - 2, box.y + box.height / 2);
  await page.waitForURL(`${origin}/blog/${tagged[0].slug}`);
  assert.deepEqual(errors, []);
});
