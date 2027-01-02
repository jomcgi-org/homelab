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

const SMALL_PHONE = {
  viewport: { width: 360, height: 800 },
  isMobile: true,
  hasTouch: true,
};
const PHONE = {
  viewport: { width: 390, height: 844 },
  isMobile: true,
  hasTouch: true,
};
const BREAKPOINT = { viewport: { width: 1120, height: 900 } };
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

test("the perf-loop sheet is static and fits a phone and a wide page", async (t) => {
  for (const size of [SMALL_PHONE, PHONE, BREAKPOINT, WIDE]) {
    const { page, errors } = await open(t, "/blog/perf-loop", size);
    const body = page.locator("#post-body");
    // Three figures and one table, and no control in them.
    assert.equal(await body.locator("figure").count(), 3);
    assert.equal(await body.locator("table").count(), 1);
    assert.equal(await body.locator("button, [role=tab], input").count(), 0);
    assert.equal(await body.locator("[style]").count(), 0);
    for (const words of [
      "Five of nine patches ratcheted the fast path",
      "Explorers never grade their own patches",
      "Loopback flipped −18.6% to +9.0%",
      "Cachegrind has no SHA extensions",
    ])
      assert.ok(await page.getByText(words).first().isVisible(), words);
    // Each figure shows one of its two drawings: the loop and the ratchet on
    // the full sheet, and the noise in two thirds of it.
    const drawings = await body.locator("svg.opt-art").evaluateAll((all) =>
      all
        .filter((svg) => svg.getBoundingClientRect().width > 0)
        .map((svg) => {
          const box = svg.getBoundingClientRect();
          const scale = box.width / svg.viewBox.baseVal.width;
          const texts = [...svg.querySelectorAll("text")].map((text) => ({
            words: text.textContent,
            box: text.getBoundingClientRect(),
          }));
          const overlaps = [];
          for (let a = 0; a < texts.length; a++)
            for (let b = a + 1; b < texts.length; b++) {
              const [p, q] = [texts[a].box, texts[b].box];
              // The box of a line is higher than its letters.
              if (
                p.left < q.right - 1 &&
                q.left < p.right - 1 &&
                p.top + 3 < q.bottom - 3 &&
                q.top + 3 < p.bottom - 3
              )
                overlaps.push(`${texts[a].words} / ${texts[b].words}`);
            }
          return {
            width: svg.viewBox.baseVal.width,
            overlaps,
            // A word that ends outside its drawing.
            out: texts
              .filter(
                ({ box: text }) =>
                  text.left < box.left - 1 ||
                  text.right > box.right + 1 ||
                  text.bottom > box.bottom + 1,
              )
              .map(({ words }) => words),
            // The size on the screen of each piece of text.
            small: [...svg.querySelectorAll("text, tspan")]
              .map((el) => parseFloat(getComputedStyle(el).fontSize) * scale)
              .filter((px) => px < 13.95),
          };
        }),
    );
    assert.deepEqual(
      drawings.map(({ width }) => width),
      size === WIDE ? [1104, 1104, 704] : [340, 340, 340],
    );
    for (const { width, overlaps, out, small } of drawings) {
      assert.deepEqual(
        overlaps,
        [],
        `${size.viewport.width}/${width}: text on text`,
      );
      assert.deepEqual(
        out,
        [],
        `${size.viewport.width}/${width}: text outside`,
      );
      assert.deepEqual(
        small,
        [],
        `${size.viewport.width}/${width}: text under 14 px`,
      );
    }
    // The wide ratchet has its labels on the marks. The narrow one has a key.
    assert.equal(
      await body.getByText("bearer cache", { exact: true }).isVisible(),
      size === WIDE,
    );
    assert.equal(await body.locator(".opt-key").isVisible(), size !== WIDE);
    assert.equal(await body.locator(".opt-key li").count(), 9);
    const layout = await page.evaluate(() => {
      const box = (element) => element.getBoundingClientRect();
      const body = document.querySelector("#post-body");
      return {
        page: document.documentElement.scrollWidth,
        // Nothing scrolls sideways inside the post.
        scrollers: [...body.querySelectorAll("*")]
          .filter((el) => el.scrollWidth > el.clientWidth + 1)
          .filter((el) => /auto|scroll/.test(getComputedStyle(el).overflowX))
          .map((el) => el.className),
        // A mark or a word that ends past the edge of the body.
        out: [...body.querySelectorAll("figure *, table *")]
          .filter((el) => box(el).right > box(body).right + 1)
          .map((el) => el.tagName + "." + el.getAttribute("class")),
        spreads: [...body.querySelectorAll(".post-spread")].map((spread) => {
          const [words, visual] = [...spread.children].map(box);
          return {
            beside: visual.left >= words.right,
            share: visual.width / box(spread).width,
          };
        }),
        wide: [...body.querySelectorAll(":scope > figure")].map(
          (figure) => box(figure).width / box(body).width,
        ),
        // The three metrics of the result, as lines of words.
        metrics: [...body.querySelectorAll(".opt-metric")].map(
          (metric) => box(metric).top,
        ),
        next: [...body.querySelectorAll(".perf-next li")].map(
          (item) => box(item).top,
        ),
        sections: [...document.querySelectorAll(".post-sections li")].map(
          (item) => box(item).top,
        ),
      };
    });
    assert.ok(layout.page <= size.viewport.width, `${layout.page} px`);
    assert.deepEqual(layout.scrollers, []);
    assert.deepEqual(layout.out, []);
    assert.equal(layout.spreads.length, 2);
    assert.deepEqual(layout.wide, [1, 1]);
    const rows = (tops) => new Set(tops.map(Math.round)).size;
    if (size === WIDE) {
      // One third of words beside two thirds of figure.
      for (const { beside, share } of layout.spreads) {
        assert.ok(beside);
        assert.ok(share > 0.6 && share < 0.68, `${share}`);
      }
      assert.equal(rows(layout.metrics), 1);
      assert.equal(rows(layout.next), 1);
      assert.equal(rows(layout.sections), 1);
    } else if (size === PHONE || size === SMALL_PHONE) {
      for (const { beside, share } of layout.spreads) {
        assert.ok(!beside);
        assert.equal(share, 1);
      }
      assert.equal(rows(layout.metrics), 3);
      assert.equal(rows(layout.next), 3);
    }
    assert.deepEqual(errors, []);
  }
});
