// The not-found page as a list of links, and the CV on paper, on the built site
// in Chromium (HOME-2735). The colours of the first paint (HOME-2771).
// CI target :small_pages_browser_test.
// Usage: node small-pages-browser.mjs <dist>
import assert from "node:assert/strict";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { after, before, test } from "node:test";
import { inflateSync } from "node:zlib";
import { launchBrowser } from "../../shared/design-system/check/browser.mjs";
import { BEACON, siteServer } from "./preview-shots.mjs";

const dist = resolve(process.argv[2] ?? "dist");
const out = process.env.TEST_UNDECLARED_OUTPUTS_DIR ?? resolve("small-pages");
// Chromium treats an existing output as unpacked, so this process gets a
// folder of its own.
const root = mkdtempSync(join(process.env.TEST_TMPDIR ?? tmpdir(), "small-"));
process.env.TMPDIR = root;
const server = siteServer(dist, root);
let browser;
before(async () => {
  mkdirSync(out, { recursive: true });
  await new Promise((done) => server.listen(0, "127.0.0.1", done));
  browser = await launchBrowser();
});
after(async () => {
  await browser?.close();
  server.closeAllConnections();
  await new Promise((done) => server.close(done));
  rmSync(root, { recursive: true, force: true });
});

const STATES = [390, 1360].flatMap((width) =>
  ["light", "dark"].map((colorScheme) => ({ width, colorScheme })),
);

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

/** Runs in the page: the words of its text, in their order. A menu is no text of
 * the page. */
function wordsOf() {
  const words = [];
  const walk = (element) => {
    if (element.matches(".site-header, nav, footer, script, style")) return;
    // A wrapper with "display: contents" has no box, but its text is drawn.
    const { display, visibility } = getComputedStyle(element);
    if (display === "none" || visibility === "hidden") return;
    for (const node of element.childNodes)
      if (node instanceof Element) walk(node);
      else if (node instanceof Text)
        words.push(...(node.data.match(/\S+/g) ?? []));
  };
  walk(document.body);
  return words;
}

test("the CV on paper has its words, and no menu", async (t) => {
  for (const colorScheme of ["light", "dark"]) {
    const { page, faults } = await open(t, "/cv", { colorScheme });
    const words = await page.evaluate(wordsOf);
    assert.ok(words.length > 100, `the CV has ${words.length} words`);
    assert.ok(await page.locator(".site-header").isVisible());

    await page.emulateMedia({ media: "print", colorScheme });
    assert.deepEqual(await page.evaluate(wordsOf), words);
    // What the page draws is these words and no other one.
    const drawn = (await page.locator("body").innerText()).match(/\S+/g);
    assert.equal(drawn.join(""), words.join(""));
    assert.equal(
      await page
        .locator(
          ":is(header.site-header, nav, footer, button, summary, input):visible",
        )
        .count(),
      0,
    );
    assert.deepEqual(faults, []);
  }
});

test("the CV on paper is black on white, and a link is its text", async (t) => {
  for (const colorScheme of ["light", "dark"]) {
    const { page } = await open(t, "/cv", { colorScheme });
    await page.emulateMedia({ media: "print", colorScheme });
    const looks = await page.evaluate(
      async (picture) => {
        const found = new Set();
        const isText = (node) => node instanceof Text && node.data.trim();
        for (const element of document.querySelectorAll("body *")) {
          if (!element.checkVisibility()) continue;
          if (![...element.childNodes].some(isText)) continue;
          const { color, textDecorationLine } = getComputedStyle(element);
          found.add(`${color} ${textDecorationLine}`);
          for (let each = element; each; each = each.parentElement) {
            const ground = getComputedStyle(each).backgroundColor;
            if (ground === "rgba(0, 0, 0, 0)") continue;
            found.add(`on ${ground}`);
            break;
          }
        }
        // The ground of the page is what its picture has in a corner.
        const bytes = Uint8Array.from(atob(picture), (c) => c.charCodeAt(0));
        const bitmap = await createImageBitmap(new Blob([bytes]));
        const pen = new OffscreenCanvas(9, 9).getContext("2d");
        pen.drawImage(bitmap, 0, 0);
        found.add(
          `on rgb(${[...pen.getImageData(2, 2, 1, 1).data.slice(0, 3)].join(", ")})`,
        );
        return [...found].sort();
      },
      (await page.screenshot()).toString("base64"),
    );
    assert.deepEqual(looks, ["on rgb(255, 255, 255)", "rgb(0, 0, 0) none"]);
  }
});

test("the CV on paper divides no block, and a head stays with its text", async (t) => {
  const { page } = await open(t, "/cv");
  await page.emulateMedia({ media: "print" });
  const valuesOf = (selector, name) =>
    page
      .locator(selector)
      .evaluateAll(
        (all, name) => all.map((each) => getComputedStyle(each)[name]),
        name,
      );
  const allAvoid = async (selector, name, least) => {
    const values = await valuesOf(selector, name);
    assert.ok(values.length >= least, `${values.length} of ${selector}`);
    assert.deepEqual(new Set(values), new Set(["avoid"]), selector);
  };
  await allAvoid("article:not(:has(.cv-highlight))", "breakInside", 5);
  await allAvoid(".cv-highlight", "breakInside", 2);
  await allAvoid("main li:visible, main dl > div", "breakInside", 20);
  const lists = "main section:has(li, dl)";
  await allAvoid(
    "main header, main section:not(:has(li, dl))",
    "breakInside",
    2,
  );
  // A part with a list breaks between its items. What is before the list stays
  // with the first one.
  assert.deepEqual(await valuesOf(lists, "breakInside"), Array(3).fill("auto"));
  await allAvoid(`${lists} :has(+ :is(ul, dl))`, "breakAfter", 5);
  // A job with named parts breaks between them, and only there.
  const long = "article:has(.cv-highlight)";
  assert.deepEqual(
    new Set(await valuesOf(long, "breakInside")),
    new Set(["auto"]),
  );
  await allAvoid(
    `${long} :has(~ .cv-highlight):not(.cv-highlight)`,
    "breakAfter",
    3,
  );
  await allAvoid("main :is(h1, h2, h3, h4)", "breakAfter", 10);
});

/** The blank foot of each sheet of a PDF of Chromium, as a share of its height.
 * It reads the base line of each text: "cm" scales and moves, "Tm" places. */
function feetOf(pdf) {
  const feet = [];
  const raw = pdf.toString("latin1");
  for (const { 0: head, 1: length, index } of raw.matchAll(
    /\/Length (\d+)[^>]*>>\s*stream\r?\n/g,
  )) {
    const start = index + head.length;
    const bytes = pdf.subarray(start, start + Number(length));
    // Only a deflated stream starts with this byte.
    const text = bytes[0] === 0x78 ? inflateSync(bytes).toString("latin1") : "";
    const [, height] = text.match(/^\S+ 0 0 -\S+ 0 (\S+) cm\n/) ?? [];
    if (!height) continue;
    let now = [1, 0];
    let lowest = Number(height);
    const saved = [];
    for (const [, scale, y, name] of text.matchAll(
      /^(?:\S+ \S+ \S+ (\S+) \S+ (\S+) )?(cm|Tm|q|Q)$/gm,
    )) {
      if (name === "q") saved.push(now);
      else if (name === "Q") now = saved.pop();
      else {
        const at = now[0] * Number(y) + now[1];
        if (name === "cm") now = [now[0] * Number(scale), at];
        else lowest = Math.min(lowest, at);
      }
    }
    feet.push(lowest / Number(height));
  }
  return feet;
}

test("no sheet of the CV but the last has a large blank foot", async (t) => {
  const { page } = await open(t, "/cv");
  const pdf = await page.pdf({ format: "A4" });
  writeFileSync(join(out, "cv.pdf"), pdf);
  const feet = feetOf(pdf);
  t.diagnostic(feet.map((foot) => `${Math.round(foot * 100)}%`).join(", "));
  assert.equal(
    feet.length,
    pdf.toString("latin1").match(/\/Type \/Page\b/g).length,
  );
  assert.ok(feet.length > 1);
  for (const foot of feet) assert.ok(foot > 0 && foot < 1);
  for (const [i, foot] of feet.slice(0, -1).entries())
    assert.ok(
      foot <= 1 / 3,
      `Sheet ${i + 1} is ${Math.round(foot * 100)}% blank at its foot. A block that must stay whole is longer than a third of a sheet: let it break between its items in the print rules of src/site.css.`,
    );
});

test("the rules for paper change no pixel of the CV on a screen", async (t) => {
  for (const { width, colorScheme } of STATES) {
    const { page } = await open(t, "/cv", { width, colorScheme });
    const picture = () => page.screenshot({ fullPage: true });
    const first = await picture();
    const removed = await page.evaluate(() => {
      let count = 0;
      const clear = (list) => {
        for (let i = list.cssRules.length - 1; i >= 0; i -= 1) {
          const rule = list.cssRules[i];
          const isPaper =
            rule instanceof CSSPageRule ||
            (rule instanceof CSSMediaRule && rule.conditionText === "print");
          if (isPaper) {
            list.deleteRule(i);
            count += 1;
          } else if (rule.cssRules) clear(rule);
        }
      };
      for (const sheet of document.styleSheets) clear(sheet);
      return count;
    });
    assert.ok(removed > 1);
    assert.ok(
      first.equals(await picture()),
      `${width} px, ${colorScheme}: the picture differs`,
    );
    writeFileSync(join(out, `cv-${width}-${colorScheme}.png`), first);
  }
});

test("each page has the ground and the ink of its scheme before the script", async (t) => {
  const seen = { light: new Set(), dark: new Set() };
  for (const path of [
    "/",
    "/factory/work",
    "/blog",
    "/blog/ember-conformance",
    "/no/such/page",
  ])
    for (const colorScheme of ["light", "dark"]) {
      const looks = [];
      for (const javaScriptEnabled of [false, true]) {
        const { page } = await open(t, path, {
          colorScheme,
          javaScriptEnabled,
        });
        looks.push(
          await page.locator("body").evaluate((body) => {
            const { backgroundColor, color } = getComputedStyle(body);
            return `${color} on ${backgroundColor}`;
          }),
        );
      }
      assert.equal(looks[0], looks[1], `${path}, ${colorScheme}`);
      seen[colorScheme].add(looks[0]);
    }
  // One pair of colours for each scheme, so the sheets of the site did load.
  assert.equal(seen.light.size, 1);
  assert.equal(seen.dark.size, 1);
  assert.notDeepEqual(seen.light, seen.dark);
});
