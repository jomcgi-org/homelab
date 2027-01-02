// The pages of the blog under the headers of the site, in Chromium (HOME-2745).
// CI target :blog_browser_test.
// Usage: node blog-browser.mjs <dist> <folder of the factory fixtures>
import assert from "node:assert/strict";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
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
const LAPTOP = { viewport: { width: 1366, height: 768 } };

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

const PERF_LOOP = "/blog/perf-loop";
const FEATURED = "/factory/experiments/HOME-2806-c0b94954e6d2";
/** From the smallest phone to a large screen, with each side of the widths
 * where a drawing changes. */
const PERF_SIZES = [
  { ...SMALL_PHONE, viewport: { width: 320, height: 640 } },
  SMALL_PHONE,
  PHONE,
  { ...PHONE, viewport: { width: 430, height: 932 } },
  { viewport: { width: 768, height: 1024 } },
  { viewport: { width: 991, height: 900 } },
  { viewport: { width: 1040, height: 900 } },
  BREAKPOINT,
  WIDE,
  { viewport: { width: 1920, height: 1080 } },
];

/** The box of the readout that the page shows, as text. */
const readout = (page) =>
  page.locator(".opt-panel[data-shown]").evaluate((box) => box.textContent);
const TRIAL_4 =
  "Trial 4 rejected: wall-time guard" +
  "Measured37,344 cycles (37,344.2)" +
  "Change7.1% below the previous best of 40,189 (40,188.5)" +
  "Best retained40,189, unchanged";

test("the perf-loop post is complete with no script and asks for no factory data", async (t) => {
  for (const javaScriptEnabled of [false, true])
    for (const size of [PHONE, WIDE]) {
      const context = await browser.newContext({ ...size, javaScriptEnabled });
      t.after(() => context.close());
      const page = await context.newPage();
      const asked = [];
      page.on("request", (request) => asked.push(request.url()));
      await page.route(
        (url) => url.origin !== origin,
        (route) => route.abort(),
      );
      await page.goto(origin + PERF_LOOP, { waitUntil: "networkidle" });
      assert.deepEqual(
        asked.filter((url) => /\/data\/|\/factory/.test(url)),
        [],
      );
      for (const words of [
        "Five of nine patches ratcheted the fast path",
        "Explorers never grade their own patches",
        "Gate 1: correctness.",
        "Gate 2: measurement.",
        "Loopback flipped",
        "Cachegrind has no SHA extensions",
        "Merged: −50.1%.",
        "Closed: −57.4%.",
      ])
        assert.ok(await page.getByText(words).first().isVisible(), words);
      // The nine trials are in a fold, which opens with no script.
      await page.locator(".opt-all > summary").click();
      const links = page.locator(".opt-key a");
      assert.equal(await links.count(), 9);
      assert.ok(await links.nth(3).isVisible());
      assert.equal(
        await links.nth(3).getAttribute("href"),
        FEATURED + "#trial-4",
      );
      // A button with no script behind it is no control.
      assert.equal(
        await page.locator(".opt-steps").isVisible(),
        javaScriptEnabled,
      );
    }
});

test("the perf-loop sheet fits each width, and its text stays readable", async (t) => {
  for (const size of PERF_SIZES) {
    const { page, errors } = await open(t, PERF_LOOP, size);
    const { width: across, height: down } = size.viewport;
    const isPhone = across < 500;
    const body = page.locator("#post-body");
    assert.equal(await body.locator("figure").count(), 3);
    assert.equal(await body.locator("table").count(), 1);
    assert.equal(await body.locator("[style]").count(), 0);
    // The mark and the text of a selected trial are in each check.
    await page.locator(".opt-scrub").focus();
    for (let step = 0; step < 4; step++)
      await page.keyboard.press("ArrowRight");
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
    const full = across >= 1200;
    assert.deepEqual(
      drawings.map(({ width }) => width),
      // The noise has the full sheet at 768px and 991px, and two thirds of it
      // on a wider page.
      [
        full ? 1104 : 340,
        full ? 1104 : 340,
        full || across === 768 || across === 991 ? 704 : 340,
      ],
      `${across}`,
    );
    for (const { width, overlaps, out, small } of drawings) {
      assert.deepEqual(overlaps, [], `${across}/${width}: text on text`);
      assert.deepEqual(out, [], `${across}/${width}: text outside`);
      assert.deepEqual(small, [], `${across}/${width}: text under 14 px`);
    }
    const layout = await page.evaluate(() => {
      const box = (element) => element.getBoundingClientRect();
      const body = document.querySelector("#post-body");
      const figure = body.querySelector("figure");
      const plot = [...figure.querySelectorAll("svg.opt-art")].find(
        (svg) => box(svg).width > 0,
      );
      const place = (element) => ({
        top: box(element).top + scrollY,
        bottom: box(element).bottom + scrollY,
      });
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
        // The three metrics of the result, before the plot.
        metrics: [...body.querySelectorAll(".opt-metric")].map(
          (metric) => box(metric).top,
        ),
        deltas: [...body.querySelectorAll(".opt-metric-delta")].map(
          (delta) => box(delta).right,
        ),
        result: place(body.querySelector(".opt-metrics")),
        plot: place(plot),
        // The lists: the gates, the pull requests and what comes next.
        lists: [...body.querySelectorAll(".blog-passage > ul")].map((list) =>
          [...list.children].map((item) => box(item).top),
        ),
        sections: [...document.querySelectorAll(".post-sections li")].map(
          (item) => box(item).top,
        ),
        sticky: [...document.querySelectorAll("body *")].filter((element) =>
          /sticky|fixed/.test(getComputedStyle(element).position),
        ).length,
      };
    });
    assert.ok(layout.page <= across, `${layout.page} px of ${across}`);
    assert.deepEqual(layout.scrollers, [], `${across}`);
    assert.deepEqual(layout.out, [], `${across}`);
    assert.equal(layout.spreads.length, 2);
    assert.deepEqual(layout.wide, [1, 1]);
    assert.equal(layout.sticky, 0);
    assert.ok(layout.result.bottom <= layout.plot.top);
    const rows = (tops) => new Set(tops.map(Math.round)).size;
    if (full) {
      // One third of words beside two thirds of figure.
      for (const { beside, share } of layout.spreads) {
        assert.ok(beside);
        assert.ok(share > 0.6 && share < 0.68, `${share}`);
      }
      assert.equal(rows(layout.metrics), 1);
      assert.deepEqual(layout.lists.map(rows), [1, 1, 1]);
      assert.equal(rows(layout.sections), 1);
      // The result and its whole plot are near the top of the page.
      assert.ok(layout.plot.bottom < 815, `${layout.plot.bottom}`);
    } else if (isPhone) {
      for (const { beside, share } of layout.spreads) {
        assert.ok(!beside);
        assert.equal(share, 1);
      }
      assert.equal(rows(layout.metrics), 3);
      // The three changes stand in one column.
      assert.equal(rows(layout.deltas), 1);
      assert.deepEqual(layout.lists.map(rows), [2, 2, 3]);
      // The result and the start of the plot are on the first screen.
      assert.ok(layout.result.bottom < down + 8, `${layout.result.bottom}`);
      assert.ok(layout.plot.top < (across === 320 ? 680 : 600));
    }
    assert.deepEqual(errors, []);
  }
});

test("a trial of the perf-loop chart moves nothing, and each control takes a finger", async (t) => {
  for (const size of PERF_SIZES) {
    const { page, errors } = await open(t, PERF_LOOP, size);
    const { width: across } = size.viewport;
    const places = () =>
      page
        .locator(
          ".opt-stage, .opt-readout, .opt-steps > button, .opt-all, .opt-ratchet, #how-it-works",
        )
        .evaluateAll((parts) =>
          parts.map((part) => {
            const { top, left, width, height } = part.getBoundingClientRect();
            return [top + scrollY, left, width, height].map(Math.round);
          }),
        );
    const first = await places();
    const next = page.getByRole("button", { name: "Next trial" });
    for (let trial = 1; trial <= 9; trial++) {
      await next.click();
      assert.match(await readout(page), new RegExp(`^Trial ${trial} `));
      assert.deepEqual(await places(), first, `${across}: trial ${trial}`);
      assert.equal(new URL(page.url()).hash, `#trial-${trial}`);
    }
    await page.keyboard.press("Escape");
    assert.match(await readout(page), /^9 trials, 5 kept/);
    assert.equal(new URL(page.url()).hash, "");
    assert.deepEqual(await places(), first, `${across}: no trial`);
    if (across < 500) {
      // The keys select here: a button is smaller while it is pressed.
      await page.locator(".opt-scrub").focus();
      await page.keyboard.press("ArrowRight");
      await page.locator(".opt-all > summary").tap();
      const low = await page
        .locator(
          "#post-body :is(button, summary, .opt-scrub, .opt-action, .opt-evidence, .opt-key a, .perf-targets a, .perf-ways a)",
        )
        .evaluateAll((controls) =>
          controls
            .map((control) => {
              const { width, height } = control.getBoundingClientRect();
              return { text: control.textContent, width, height };
            })
            .filter(({ width, height }) => width < 44 || height < 44),
        );
      assert.deepEqual(low, [], `${across}`);
      assert.ok(
        await page.evaluate(
          () => document.documentElement.scrollWidth <= innerWidth,
        ),
      );
    }
    assert.deepEqual(errors, []);
  }
});

test("the line of a trial does not cross the label of the rejected value", async (t) => {
  for (const size of [LAPTOP, WIDE]) {
    const { page, errors } = await open(t, PERF_LOOP, size);
    const next = page.getByRole("button", { name: "Next trial" });
    for (let trial = 1; trial <= 9; trial++) {
      await next.click();
      const { label, lines } = await page
        .locator('.opt-stage svg[data-from="69"]')
        .evaluate((svg) => {
          const box = (element) => {
            const { left, right, top, bottom } =
              element.getBoundingClientRect();
            return { left, right, top, bottom };
          };
          // The line can have a gap, so each part of it has its own box.
          const { a, d, e, f } = svg.getScreenCTM();
          const path = svg.querySelector(".opt-cursor").getAttribute("d");
          return {
            label: box(svg.querySelector(".opt-t:has(> .opt-plain)")),
            lines: [...path.matchAll(/M([\d.]+) ([\d.]+)V([\d.]+)/g)].map(
              ([, x, top, bottom]) => ({
                x: x * a + e,
                top: top * d + f,
                bottom: bottom * d + f,
              }),
            ),
          };
        });
      assert.equal(lines.length, trial === 4 ? 2 : 1);
      for (const { x, top, bottom } of lines)
        assert.ok(
          x < label.left ||
            x > label.right ||
            bottom <= label.top ||
            top >= label.bottom,
          `trial ${trial}: ${JSON.stringify({ label, x, top, bottom })}`,
        );
    }
    assert.deepEqual(errors, []);
  }
});

test("the perf-loop post fits the window with text of 20 px", async (t) => {
  for (const size of [
    SMALL_PHONE,
    PHONE,
    { viewport: { width: 768, height: 1024 } },
    BREAKPOINT,
    LAPTOP,
    { viewport: { width: 1480, height: 900 } },
    { viewport: { width: 1920, height: 1080 } },
  ]) {
    const { page, errors } = await open(t, PERF_LOOP, size);
    await page.evaluate(() =>
      document.documentElement.style.setProperty("font-size", "20px"),
    );
    const { over, out } = await page.evaluate(() => {
      const { scrollWidth, clientWidth } = document.documentElement;
      return {
        over: scrollWidth - clientWidth,
        out: [...document.querySelectorAll(".post-room, .post-room *")]
          .filter(
            (element) => element.getBoundingClientRect().right > innerWidth + 1,
          )
          .map((element) => element.tagName + "." + element.className),
      };
    });
    assert.equal(over, 0, `${size.viewport.width}`);
    assert.deepEqual(out, [], `${size.viewport.width}`);
    assert.deepEqual(errors, []);
  }
});

test("a tap on the perf-loop chart selects the nearest trial, and a scroll selects none", async (t) => {
  const { page, errors } = await open(t, PERF_LOOP, PHONE);
  const scrub = page.locator(".opt-scrub");
  assert.equal(
    await scrub.evaluate((it) => getComputedStyle(it).touchAction),
    "pan-y pinch-zoom",
  );
  await scrub.scrollIntoViewIfNeeded();
  const box = await scrub.boundingBox();
  // Trial 4 has its centre at 172.3 of 340. This tap is between two marks.
  const x = box.x + (box.width * 180) / 340;
  const y = box.y + box.height - 20;
  const before = await page.evaluate(() => scrollY);
  const session = await page.context().newCDPSession(page);
  const touch = (type, y) =>
    session.send("Input.dispatchTouchEvent", {
      type,
      touchPoints: y === undefined ? [] : [{ x, y }],
    });
  await touch("touchStart", y);
  for (let up = 20; up <= 200; up += 20) await touch("touchMove", y - up);
  await touch("touchEnd");
  await page.waitForFunction((before) => scrollY > before + 60, before);
  assert.match(await readout(page), /^9 trials/);
  assert.equal(new URL(page.url()).hash, "");

  await scrub.tap({
    position: { x: (box.width * 180) / 340, y: 20 },
  });
  assert.equal(await readout(page), TRIAL_4);
  // The list has the same trial, and a row of it selects one too.
  await page.locator(".opt-all > summary").tap();
  const row = (number) => page.locator(".opt-key button").nth(number - 1);
  assert.equal(await row(4).getAttribute("aria-pressed"), "true");
  await row(9).tap();
  assert.match(await readout(page), /^Trial 9 rejected: failed Gate 1/);
  assert.deepEqual(errors, []);
});

test("a mouse previews a trial of the perf-loop chart, and the keys step", async (t) => {
  const { page, errors } = await open(t, PERF_LOOP, WIDE);
  const steps = await page.evaluate(() => history.length);
  const scrub = page.locator(".opt-scrub");
  const box = await scrub.boundingBox();
  const over = (number) => box.x + 40 + 100 * (number + 0.5);
  await page.mouse.move(over(4) + 30, box.y + 200);
  assert.equal(await readout(page), TRIAL_4);
  assert.equal(new URL(page.url()).hash, "");
  await page.mouse.move(over(4), box.y - 40);
  assert.match(await readout(page), /^9 trials/);
  await page.mouse.click(over(7), box.y + 200);
  await page.mouse.move(0, 0);
  assert.match(await readout(page), /^Trial 7 kept/);
  const y = await page.evaluate(() => scrollY);
  for (const [key, trial] of [
    ["Home", 1],
    ["ArrowRight", 2],
    ["End", 9],
    ["ArrowLeft", 8],
  ]) {
    await page.keyboard.press(key);
    assert.match(await readout(page), new RegExp(`^Trial ${trial} `), key);
  }
  assert.equal(await page.evaluate(() => scrollY), y);
  assert.equal(await page.evaluate(() => history.length), steps);
  // Outside the chart a key is for the page.
  await page.keyboard.press("Escape");
  await page.evaluate(() => document.activeElement.blur());
  await page.keyboard.press("End");
  await page.waitForFunction((y) => scrollY > y + 200, y);
  assert.match(await readout(page), /^9 trials/);
  assert.deepEqual(errors, []);
});

/** The ledger of the fixtures with the run of the article in it. */
function featuredLedger() {
  const ledger = JSON.parse(
    readFileSync(join(fixtures, "experiments.json"), "utf8"),
  );
  const [run] = ledger.runs;
  const values = [
    42913.1,
    null,
    40188.5,
    37344.2,
    35292.8,
    null,
    32501.9,
    30443.3,
    null,
  ];
  const kept = [1, 3, 5, 7, 8];
  ledger.runs.push({
    ...run,
    id: "HOME-2806-c0b94954e6d2",
    issueKey: "HOME-2806",
    target: "envoy-module",
    metric: "fast_path_est_cycles",
    guards: [{ metric: "fast_path_ns", maxRegressionPct: 5 }],
    outcome: "pr_closed",
    prState: "closed",
    prNumber: 11294,
    baselineMetrics: { fast_path_est_cycles: 71474.9 },
    bestMetrics: { fast_path_est_cycles: 30443.3 },
    baselineMetric: 71474.9,
    bestMetric: 30443.3,
    deltaPct: -57.407,
    trialsSubmitted: 9,
    trialsKept: 5,
    trials: values.map((value, i) => ({
      trial: i + 1,
      explorer: "e1",
      hypothesis: `Hypothesis of trial ${i + 1}`,
      decision: kept.includes(i + 1)
        ? "kept"
        : value
          ? "discarded_guard_regression"
          : "rejected_patch",
      gate1Status: value ? "pass" : "skipped",
      microdollars: 1,
      ...(value ? { gate2Metric: value } : {}),
    })),
  });
  return JSON.stringify(ledger);
}

test("trial 4 opens in its run, and Back returns to the same place of the post", async (t) => {
  for (const size of [PHONE, WIDE, LAPTOP])
    for (const way of ["press", "Enter", "list"]) {
      const { page, errors } = await open(t, PERF_LOOP, size);
      await page.route("**/data/factory/experiments.json", (route) =>
        route.fulfill({
          contentType: "application/json",
          body: featuredLedger(),
        }),
      );
      const steps = await page.evaluate(() => history.length);
      const next = page.getByRole("button", { name: "Next trial" });
      for (let trial = 1; trial <= 4; trial++) await next.click();
      assert.equal(await readout(page), TRIAL_4);
      if (way === "list") await page.locator(".opt-all > summary").click();
      const link =
        way === "list"
          ? page.locator(".opt-key a").nth(3)
          : page.locator(".opt-evidence");
      assert.equal(await link.getAttribute("href"), FEATURED + "#trial-4");
      await link.scrollIntoViewIfNeeded();
      await page.evaluate(() => scrollBy(0, 60));
      if (way === "Enter")
        await page
          .locator(".opt-scrub")
          .evaluate((chart) => chart.focus({ preventScroll: true }));
      const before = await page.evaluate(() => scrollY);
      assert.ok(before > 0);
      if (way === "Enter") await page.keyboard.press("Enter");
      else await link.click();
      await page.waitForURL(origin + FEATURED + "#trial-4");

      // The run shows trial 4 open, and its row under the bar of the Factory.
      const row = page.locator("#trial-4");
      await row.waitFor();
      assert.equal(await row.getAttribute("aria-expanded"), "true");
      assert.ok(await page.locator("#trial-4-detail").isVisible());
      await page.waitForFunction(() => {
        const row = document.getElementById("trial-4");
        const { left, top, width } = row.getBoundingClientRect();
        const first = document.elementFromPoint(left + width / 2, top + 2);
        return first !== null && row.contains(first);
      });

      // Back, and Back again after Forward.
      for (const time of ["first", "second"]) {
        if (time === "second") {
          await page.goForward();
          await page.waitForURL(origin + FEATURED + "#trial-4");
          await row.waitFor();
        }
        await page.goBack();
        await page.waitForURL(origin + PERF_LOOP + "#trial-4");
        await page.locator(".opt-evidence").waitFor();
        assert.equal(await readout(page), TRIAL_4);
        assert.equal(
          await page.locator(".opt-all").evaluate((list) => list.open),
          way === "list",
        );
        // The page has its fonts and its last height, and stands still.
        await page.waitForLoadState("load");
        await page.evaluate(() => document.fonts.ready);
        await page.waitForTimeout(300);
        const now = await page.evaluate(() => scrollY);
        assert.ok(
          Math.abs(now - before) <= 2,
          `${size.viewport.width} ${way}, ${time} Back: ${before} to ${now}`,
        );
        assert.equal(
          await page.evaluate(() => history.scrollRestoration),
          "auto",
        );
      }
      // The four selections left no step in the history.
      assert.ok((await page.evaluate(() => history.length)) <= steps + 1);
      assert.deepEqual(errors, []);
      await page.context().close();
    }
});
