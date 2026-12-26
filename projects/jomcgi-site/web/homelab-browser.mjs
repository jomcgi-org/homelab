// The built /homelab in Chromium (HOME-2744): the first screen of a phone, the
// table as records, the marks of the stages, the size of each control, and the
// page with no script. CI target :homelab_browser_test.
// Usage, from this directory: node homelab-browser.mjs <dist>
import assert from "node:assert/strict";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { after, before, test } from "node:test";
import { launchBrowser } from "../../shared/design-system/check/browser.mjs";
import { BEACON, siteServer } from "./preview-shots.mjs";

const dist = resolve(process.argv[2]);
const out = process.env.TEST_UNDECLARED_OUTPUTS_DIR;

// Chromium treats an existing output as unpacked, so this process gets a
// folder of its own.
const root = mkdtempSync(join(process.env.TEST_TMPDIR ?? tmpdir(), "homelab-"));
process.env.TMPDIR = root;
// The page reads no file of the factory.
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

/** Opens /homelab and gives the page to `run`. */
async function visit({ width, script = true }, run) {
  const phone = width === 390;
  const context = await browser.newContext({
    viewport: { width, height: phone ? 844 : 900 },
    ...{ isMobile: phone, hasTouch: phone },
    javaScriptEnabled: script,
  });
  try {
    const page = await context.newPage();
    const faults = [];
    page.on("pageerror", (error) => faults.push(String(error)));
    page.on("console", (message) => {
      if (/Content Security Policy/.test(message.text()))
        faults.push(message.text());
    });
    await page.route(BEACON, (route) =>
      route.fulfill({ contentType: "text/javascript", body: "" }),
    );
    await page.goto(`http://127.0.0.1:${server.address().port}/homelab`, {
      waitUntil: "networkidle",
    });
    await run(page);
    assert.deepEqual(faults, []);
  } finally {
    await context.close();
  }
}

/** Opens the fold of the retired projects, with a finger or a mouse. */
async function unfold(page, width) {
  const fold = page.locator("main details > summary");
  assert.equal(await fold.count(), 1);
  const link = page.locator("main details li > a").first();
  assert.equal(await link.isVisible(), false);
  await (width === 390 ? fold.tap() : fold.click());
  await link.waitFor();
}

test("the first screen of a phone has the claim, both numbers and a way on", async () => {
  await visit({ width: 390 }, async (page) => {
    const found = await page.evaluate(() => {
      const ends = (selector) =>
        [...document.querySelectorAll(selector)].map(
          (each) => each.getBoundingClientRect().bottom,
        );
      return {
        title: ends("h1"),
        lede: ends("h1 + p"),
        numbers: ends(".homelab-numbers dl > div"),
        way: ends('main a[href="/factory"]'),
      };
    });
    assert.equal(found.title.length, 1);
    assert.equal(found.lede.length, 1);
    assert.equal(found.numbers.length, 2);
    assert.equal(found.way.length, 1);
    for (const [name, ends] of Object.entries(found))
      for (const end of ends)
        assert.ok(end > 0 && end < 844, `${name} ends at ${end}`);
  });
});

test("the table is a list of records on a phone", async () => {
  for (const width of [390, 1360])
    await visit({ width }, async (page) => {
      await unfold(page, width);
      const found = await page.evaluate(() => {
        const table = document.querySelector("section:has(#containment) table");
        const box = table.parentElement;
        const [name, reach] = table
          .querySelector("tbody tr")
          .querySelectorAll("th, td");
        return {
          under:
            reach.getBoundingClientRect().top >=
            name.getBoundingClientRect().bottom,
          label: getComputedStyle(reach, "::before").content,
          table: box.scrollWidth - box.clientWidth,
          page: document.documentElement.scrollWidth - innerWidth,
        };
      });
      assert.deepEqual(found, {
        under: width === 390,
        label: width === 390 ? '"Reach by design"' : "none",
        table: 0,
        page: 0,
      });
    });
});

test("each control of a phone is 44 px high and wide", async () => {
  await visit({ width: 390 }, async (page) => {
    await unfold(page, 390);
    const { controls, small } = await page.evaluate(() => {
      // A link in a line of text is no control of its own.
      const controls = [
        ...document.querySelectorAll("main :is(a, summary, button)"),
      ].filter((each) => getComputedStyle(each).display !== "inline");
      return {
        controls: controls.length,
        small: controls
          .map((each) => [each.textContent, each.getBoundingClientRect()])
          .filter(([, { width, height }]) => width < 44 || height < 44)
          .map(([text, { width, height }]) => `${text}: ${width} by ${height}`),
      };
    });
    // The ways on, the links of the method and the rows.
    assert.ok(controls > 30, `${controls}`);
    assert.deepEqual(small, []);
  });
});

test("the page has each word and opens its fold with no script", async () => {
  const words = (page) =>
    page.evaluate(() => ({
      text: document.querySelector("main").textContent,
      heads: [...document.querySelectorAll("main :is(h1, h2, h3)")].map(
        (head) => head.textContent,
      ),
    }));
  let hydrated;
  await visit({ width: 390 }, async (page) => {
    // The helper of a number that rolls has no text.
    hydrated = await words(page);
  });
  for (const width of [390, 1360])
    await visit({ width, script: false }, async (page) => {
      assert.deepEqual(await words(page), hydrated);
      assert.ok(hydrated.heads.some((head) => /^Live \d+$/.test(head)));
      await unfold(page, width);
      const links = await page.evaluate(() =>
        [...document.querySelectorAll("main a")].map((a) => a.href),
      );
      assert.ok(links.every((href) => /^https?:\/\/./.test(href)));
    });
});

test("the reset of Astryx takes no line from a part of the kit", async () => {
  await visit({ width: 1360 }, async (page) => {
    const lines = await page.evaluate(() =>
      ["figure > ol", "figure > ol > li", "main li:has(> a)"].map((part) =>
        parseFloat(
          getComputedStyle(document.querySelector(part)).borderBottomWidth,
        ),
      ),
    );
    assert.equal(lines.length, 3);
    for (const line of lines) assert.ok(line > 0, `${lines}`);
  });
});

/** Each mark as 14 by 14 values of grey, and the place of its word. */
function readMarks() {
  return Promise.all(
    [...document.querySelectorAll("svg[data-stage]")].map(async (mark) => {
      const box = mark.getBoundingClientRect();
      const line = document.createRange();
      line.selectNode(mark.nextSibling);
      const word = line.getBoundingClientRect();
      const picture = new Image();
      const copy = mark.cloneNode(true);
      copy.setAttribute("xmlns", "http://www.w3.org/2000/svg");
      picture.src = `data:image/svg+xml,${encodeURIComponent(copy.outerHTML)}`;
      await picture.decode();
      const canvas = new OffscreenCanvas(14, 14);
      const context = canvas.getContext("2d");
      context.fillStyle = "white";
      context.fillRect(0, 0, 14, 14);
      context.drawImage(picture, 0, 0);
      const { data } = context.getImageData(0, 0, 14, 14);
      const grey = [];
      for (let i = 0; i < data.length; i += 4)
        grey.push((data[i] + data[i + 1] + data[i + 2]) / 3);
      return {
        stage: mark.dataset.stage,
        word: mark.nextSibling.textContent,
        size: [box.width, box.height],
        beside:
          word.left >= box.right &&
          word.left - box.right < 14 &&
          word.top < box.bottom &&
          word.bottom > box.top,
        grey,
      };
    }),
  );
}

test("the marks on the page are 14 px, each with its word beside it", async () => {
  for (const width of [390, 1360])
    await visit({ width }, async (page) => {
      const marks = await page.evaluate(readMarks);
      // One mark for each group and one for the fold, not one for each row.
      const groups = await page.locator("main h3:has(svg)").count();
      assert.ok(groups > 0);
      assert.equal(marks.length, groups + 1);
      assert.equal(new Set(marks.map(({ word }) => word)).size, groups + 1);
      for (const { word, size, beside } of marks)
        assert.deepEqual([word, size, beside], [word, [14, 14], true]);
    });
});

test("the five stages have five shapes in a grey picture", async () => {
  // The page of today has no experiment, so this renders the part itself.
  const { createServer } = await import("vite");
  const vite = await createServer({
    ...{ configFile: false, appType: "custom", logLevel: "warn" },
    cacheDir: join(root, "vite"),
    optimizeDeps: { noDiscovery: true, include: [] },
    server: { middlewareMode: true, hmr: false, watch: null, ws: false },
  });
  let markup;
  try {
    const { Stage } = await vite.ssrLoadModule("/src/homelab-stage.tsx");
    const { STATUS_LABEL } = await vite.ssrLoadModule("/src/homelab-data.ts");
    const { createElement } = await import("react");
    const { renderToStaticMarkup } = await import("react-dom/server");
    markup = Object.keys(STATUS_LABEL)
      .map(
        (status) =>
          `<p>${renderToStaticMarkup(createElement(Stage, { status }))}</p>`,
      )
      .join("");
  } finally {
    await vite.close();
  }
  const page = await browser.newPage({
    viewport: { width: 200, height: 200 },
    deviceScaleFactor: 4,
  });
  try {
    await page.setContent(
      `<style>html { filter: grayscale(1) } p { display: flex; gap: 7px; align-items: center }</style>${markup}`,
    );
    const marks = await page.evaluate(readMarks);
    if (out) {
      mkdirSync(out, { recursive: true });
      writeFileSync(join(out, "stages.png"), await page.screenshot());
    }
    assert.deepEqual(
      marks.map(({ word }) => word),
      ["Live", "Moving", "Not deployed", "Experiment", "Retired"],
    );
    for (const [i, one] of marks.entries()) {
      assert.ok(one.beside, one.word);
      for (const other of marks.slice(i + 1)) {
        const apart = one.grey.filter(
          (value, at) => Math.abs(value - other.grey[at]) > 100,
        ).length;
        assert.ok(
          apart >= 10,
          `${one.word} and ${other.word}: ${apart} of 196 px differ`,
        );
      }
    }
  } finally {
    await page.close();
  }
});
