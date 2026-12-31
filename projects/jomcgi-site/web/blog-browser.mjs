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

test("the first screen of a phone has the three newest titles", async (t) => {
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

test("the first screen dates each engineering snapshot and identifies retired systems", async (t) => {
  const snapshots = posts.filter(({ date }) => date === "2026-08-22");
  assert.equal(snapshots.length, 10);
  const { page, errors } = await open(t, "/blog", PHONE);
  for (const { slug, date } of snapshots) {
    await page.goto(origin + "/blog/" + slug);
    await page.evaluate(() => document.fonts.ready);
    const hero = page.locator(".post-hero");
    const time = hero.locator("time");
    assert.equal(await time.getAttribute("datetime"), date, slug);
    assert.match(await hero.innerText(), /As of/i, slug);
    const retired = !["bazel", "stargazer"].includes(slug);
    const note = page.getByRole("note");
    assert.equal(await note.count(), retired ? 1 : 0, slug);
    if (retired) assert.match(await note.innerText(), /was retired/, slug);
    for (const part of retired ? [time, note] : [time]) {
      const box = await part.boundingBox();
      assert.ok(
        box && box.y >= 0 && box.y + box.height <= PHONE.viewport.height,
        slug,
      );
    }
    assert.ok(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
      slug,
    );
  }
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

test("the summary of a post stands under its title on a wide page", async (t) => {
  const { page, errors } = await open(t, "/blog", WIDE);
  const rows = await page.locator(".blog-row").evaluateAll((rows) =>
    rows.map((row) => {
      const box = (selector) => {
        const range = document.createRange();
        range.selectNodeContents(row.querySelector(selector));
        const { left, top, bottom } = range.getBoundingClientRect();
        // One box for each line of the text.
        const lines = [...range.getClientRects()].map(({ width }) => width);
        return { left, top, bottom, lines };
      };
      return {
        width: row.getBoundingClientRect().width,
        title: box(".row-title"),
        summary: box(".row-facts"),
      };
    }),
  );
  assert.equal(rows.length, posts.length);
  rows.forEach(({ width, title, summary }, i) => {
    const { slug } = posts[i];
    assert.ok(Math.abs(summary.left - title.left) < 1, `${slug}: left edge`);
    assert.ok(summary.top >= title.bottom - 1, `${slug}: under the title`);
    assert.ok(summary.lines.length > 0, `${slug}: lines`);
    for (const line of summary.lines.slice(0, -1))
      assert.ok(line >= width / 2, `${slug}: ${line} px of ${width} px`);
  });
  assert.deepEqual(errors, []);
});

/** The walkthrough has its own checks for wide figures and prose. */
const INFERENCE = "/blog/125b-on-a-4090";
const POSTS = posts
  .filter(({ slug }) => slug !== "homelab-walkthrough")
  .map(({ slug }) => "/blog/" + slug);

test("a line of text is short, and a figure is wider", async (t) => {
  for (const path of POSTS) {
    const { page, errors } = await open(t, path, WIDE);
    const lines = await page.evaluate(() => {
      const wide = "figure, table, pre, .blog-embed";
      const found = [];
      for (const block of document.querySelectorAll(
        "article :is(h1, h2, h3, p, li, blockquote)",
      )) {
        if (block.closest(wide)) continue;
        const walker = document.createTreeWalker(block, NodeFilter.SHOW_TEXT);
        const range = document.createRange();
        let line = "";
        let left = -Infinity;
        // A character that stands left of the one before it starts a line.
        for (let node; (node = walker.nextNode());)
          for (let i = 0; i < node.length; i++) {
            range.setStart(node, i);
            range.setEnd(node, i + 1);
            const box = range.getBoundingClientRect();
            if (!box.width) continue;
            if (box.left < left) {
              found.push(line);
              line = "";
            }
            line += node.data[i];
            left = box.left;
          }
        found.push(line);
      }
      return found.map((line) => line.trim()).filter(Boolean);
    });
    assert.ok(lines.length > 5, `${path}: ${lines.length} lines`);
    assert.deepEqual(
      lines.filter((line) => line.length > 68),
      [],
      path,
    );
    const widths = await page.evaluate(() => {
      const width = (selector) =>
        [...document.querySelectorAll(selector)].map(
          (element) => element.getBoundingClientRect().width,
        );
      return {
        text: Math.max(...width("#post-body > p, .blog-passage > p")),
        wide: width("#post-body > figure, .blog-embed"),
      };
    });
    assert.ok(widths.text > 300, `${path}: ${widths.text} px`);
    if (path === INFERENCE || path === "/blog/ember-conformance")
      assert.ok(widths.wide.length > 0, path);
    for (const width of widths.wide)
      assert.ok(width > 1000, `${path}: ${width} px`);
    assert.deepEqual(errors, []);
  }
});

/** The heading that a link of the sections names, and its place. */
const FIFTH = "#post-body h2:nth-of-type(5)";
const idOf = (page) => page.locator(FIFTH).getAttribute("id");
const topOf = (page) =>
  page.locator(FIFTH).evaluate((h2) => h2.getBoundingClientRect().top);

/** Waits until the page stands still, and returns the place of the heading. */
async function settled(page) {
  let last;
  for (let i = 0; i < 100; i++) {
    const top = await topOf(page);
    if (top === last) return top;
    last = top;
    await page.waitForTimeout(100);
  }
  throw new Error("The page does not stand still");
}

test("a section link has an address, and Back and a reload keep the place", async (t) => {
  for (const size of [PHONE, WIDE]) {
    const { page, errors } = await open(t, INFERENCE, size);
    const fold = page.locator('nav[aria-label="Sections"] details');
    assert.equal(await fold.evaluate((it) => it.open), size === WIDE);
    await page.locator(".post-sections").scrollIntoViewIfNeeded();
    // The recordings above the list load as they come near.
    await page.waitForFunction(
      () => document.querySelectorAll(".blog-embed input").length >= 2,
    );
    if (size === PHONE) await page.locator(".post-sections summary").tap();
    const id = await idOf(page);
    const link = page.locator(`.post-sections a[href="#${id}"]`);
    await link.scrollIntoViewIfNeeded();
    const before = await settled(page);
    await link.click();
    assert.equal(new URL(page.url()).hash, `#${id}`);
    assert.ok(Math.abs(await settled(page)) < 8, `${await topOf(page)}`);
    await page.goBack();
    assert.equal(new URL(page.url()).hash, "");
    assert.ok(Math.abs((await settled(page)) - before) < 8);
    await page.goForward();
    await page.reload({ waitUntil: "networkidle" });
    assert.equal(new URL(page.url()).hash, `#${id}`);
    assert.ok(Math.abs(await settled(page)) < 8, `${await topOf(page)}`);
    assert.deepEqual(errors, []);
  }
});

test("with no script the sections open and their links work", async (t) => {
  for (const size of [PHONE, WIDE]) {
    const { page } = await open(t, INFERENCE, {
      ...size,
      javaScriptEnabled: false,
    });
    const link = page.locator(`.post-sections a[href="#${await idOf(page)}"]`);
    if (size === PHONE) {
      assert.equal(await link.isVisible(), false);
      await page.locator(".post-sections summary").tap();
    }
    await link.click();
    assert.ok(Math.abs(await settled(page)) < 8, `${await topOf(page)}`);
  }
});

test("each control that the page of a post adds takes a finger", async (t) => {
  for (const path of POSTS) {
    const { page, errors } = await open(t, path, PHONE);
    const summary = page.locator(".post-sections summary");
    if (await summary.count()) await summary.tap();
    const boxes = await page
      .locator(
        ".post-hero a, .post-sections :is(summary, a), .post-foot a, .blog > section > a, .blog-prose > ul > li > a:only-child",
      )
      .evaluateAll((controls) =>
        controls.map((control) => {
          const { width, height } = control.getBoundingClientRect();
          return { text: control.textContent, width, height };
        }),
      );
    assert.ok(boxes.length >= 9, `${path}: ${boxes.length} controls`);
    assert.deepEqual(
      boxes.filter(({ width, height }) => width < 44 || height < 44),
      [],
    );
    assert.deepEqual(errors, []);
  }
});

const WALKTHROUGH = "/blog/homelab-walkthrough";
const chapters = [
  "service-map",
  "sandbox-boundaries",
  "failure-modes",
  "designed-solutions",
];

test("old walkthrough addresses land on the section before script runs", async (t) => {
  for (const id of chapters) {
    const { page, errors } = await open(t, WALKTHROUGH + "#" + id, {
      ...PHONE,
      javaScriptEnabled: false,
    });
    const heading = id === "service-map" ? "cluster-service-map" : id;
    const { y } = await page.locator("#" + heading).boundingBox();
    assert.ok(Math.abs(y) < 8, `${id}: ${y}`);
    assert.deepEqual(errors, []);
  }
});

test("the walkthrough scrolls as one post and Back returns to the section list", async (t) => {
  for (const size of [PHONE, WIDE]) {
    const { page, errors } = await open(t, WALKTHROUGH, size);
    const figures = page.locator("#post-body figure");
    assert.equal(await figures.count(), 4);
    for (const figure of await figures.all())
      assert.ok(await figure.isVisible());
    const scrollers = await page
      .locator("article *")
      .evaluateAll((elements) =>
        elements
          .filter(
            (el) =>
              /auto|scroll/.test(getComputedStyle(el).overflowX) &&
              el.scrollWidth > el.clientWidth,
          )
          .map((el) => el.className),
      );
    assert.deepEqual(scrollers, size === PHONE ? ["wt-map-wrap"] : []);
    const frame = page.locator(".wt-map-wrap");
    assert.equal(await frame.getAttribute("tabindex"), "0");
    assert.equal(
      await page.evaluate(() => document.documentElement.scrollWidth),
      size.viewport.width,
    );

    const nav = page.locator(".post-sections");
    if (size === PHONE) await nav.locator("summary").tap();
    for (const id of chapters) {
      const link = nav.locator(`a[href="#${id}"]`);
      await link.scrollIntoViewIfNeeded();
      const before = await page.evaluate(() => scrollY);
      await link.click();
      assert.equal(page.url(), origin + WALKTHROUGH + "#" + id);
      const section = page.locator("#" + id);
      const { y } = await section.boundingBox();
      assert.ok(Math.abs(y) < 8, `${id}: ${y}`);
      await page.goBack();
      assert.equal(page.url(), origin + WALKTHROUGH);
      await page.waitForFunction((y) => Math.abs(scrollY - y) < 8, before, {
        timeout: 3000,
      });
    }
    await page.goForward();
    assert.equal(page.url(), origin + WALKTHROUGH + "#designed-solutions");
    assert.deepEqual(errors, []);
  }
});

test("the Envoy replay and evaluator work with keys and touch", async (t) => {
  for (const size of [PHONE, WIDE]) {
    const { page, errors } = await open(t, "/blog/perf-loop", size);
    const step = page.getByRole("button", { name: "Next", exact: true });
    await step.focus();
    await page.keyboard.press("ArrowRight");
    assert.match(
      await page.locator(".perf-copy").first().innerText(),
      /Rebase conflict/,
    );
    await page.keyboard.press("ArrowLeft");
    assert.equal(await page.getByText("Trial 1 of 9").count(), 1);
    const select = async (name) => {
      const control = page.getByRole("radio", { name });
      if (size === PHONE) await control.tap();
      else {
        await control
          .locator("..")
          .getByRole("radio", { checked: true })
          .press("ArrowRight");
      }
      assert.equal(await control.getAttribute("aria-checked"), "true");
    };
    for (let i = 0; i < 8; i++) {
      if (size === PHONE) await step.tap();
      else await step.press("ArrowRight");
      if (i === 2)
        assert.ok(
          await page.getByText("fast_path_ns", { exact: true }).isVisible(),
        );
    }
    assert.ok(await page.getByText("Trial 9 of 9").isVisible());
    await select("Loopback p99 pilot");
    const batch = page.getByRole("button", { name: /Batched getrandom/ });
    if (size === PHONE) await batch.tap();
    else await batch.press("Enter");
    assert.equal(await batch.getAttribute("aria-pressed"), "true");
    assert.ok(await page.getByText(/9252 ns/).isVisible());
    await select("Live model replay");
    assert.ok(await page.getByText(/blocks no extra good PRs/).isVisible());
    const faults = await page
      .locator(".perf-figure button")
      .evaluateAll((buttons) =>
        buttons
          .filter((button) => {
            const { width, height } = button.getBoundingClientRect();
            return (
              Math.min(width, height) < 44 ||
              button.scrollWidth > button.clientWidth
            );
          })
          .map((button) => button.textContent),
      );
    assert.deepEqual(faults, []);
    assert.ok(
      await page.evaluate(
        () => document.documentElement.scrollWidth <= innerWidth,
      ),
    );
    assert.deepEqual(errors, []);
  }
});
