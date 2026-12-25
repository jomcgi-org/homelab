// The marks of the states and the ring of the search field on the built Factory
// pages, in Chromium (HOME-2680).
// CI target :factory_browser_test.
// Usage: node factory-browser.mjs <dist> <folder of the factory fixtures>
import assert from "node:assert/strict";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { after, before, test } from "node:test";
import { launchBrowser } from "../../shared/design-system/check/browser.mjs";
import { BEACON, siteServer } from "./preview-shots.mjs";

const [dist, fixtures] = process.argv.slice(2).map((path) => resolve(path));
const { issues } = JSON.parse(
  readFileSync(join(fixtures, "manifest.json"), "utf8"),
);
const STATES = ["Working", "In review", "In merge queue", "Shipped", "Stopped"];

// Chromium treats an existing output as unpacked, so this process gets a
// folder of its own.
const root = mkdtempSync(join(process.env.TEST_TMPDIR ?? tmpdir(), "marks-"));
process.env.TMPDIR = root;
const server = siteServer(dist, fixtures);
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

/** Opens a page of the site and gives what `read` returns there. `missing` is
 * an issue whose record does not load. */
async function look(path, { width, shows, missing }, read) {
  const context = await browser.newContext({
    viewport: { width, height: 900 },
  });
  try {
    const page = await context.newPage();
    const refused = [];
    page.on("console", (message) => {
      if (/Content Security Policy/.test(message.text()))
        refused.push(message.text());
    });
    await page.route(BEACON, (route) =>
      route.fulfill({ contentType: "text/javascript", body: "" }),
    );
    if (missing)
      await page.route(`**/${issues[missing]}`, (route) =>
        route.fulfill({ status: 404, body: "" }),
      );
    await page.goto(`http://127.0.0.1:${server.address().port}${path}`);
    await page.locator(shows).first().waitFor();
    const found = await page.evaluate(read);
    assert.deepEqual(refused, []);
    return found;
  } finally {
    await context.close();
  }
}

/** The look of each square of the floor and of its key. It runs in the page. */
function squares() {
  const look = (element, pseudo) => {
    const { backgroundColor, boxShadow, opacity, width } = getComputedStyle(
      element,
      pseudo,
    );
    return { look: [backgroundColor, boxShadow, opacity].join(" "), width };
  };
  const all = (selector, pseudo) =>
    Object.fromEntries(
      [...document.querySelectorAll(selector)].map((element) => [
        element.dataset.state ?? "unread",
        look(element, pseudo),
      ]),
    );
  return {
    floor: all(".floor-grid a[data-key]"),
    key: all(".floor-key li", "::before"),
  };
}

test("each state has its own mark, in the look of the kit", async () => {
  for (const width of [390, 1360]) {
    const labels = await look(
      "/factory/work",
      { width, shows: ".records .state" },
      () => {
        const title = getComputedStyle(document.querySelector("h1")).color;
        return [...document.querySelectorAll(".records .state")].map(
          (label) => {
            const word = getComputedStyle(label);
            const mark = getComputedStyle(label, "::before");
            return {
              key: label.dataset.state,
              mask: mark.maskImage,
              size: `${mark.width} ${mark.height}`,
              word: `${word.fontSize} ${word.fontWeight}`,
              ink: word.color === title,
            };
          },
        );
      },
    );
    assert.equal(
      labels
        .map(({ key }) => key)
        .sort()
        .join(" "),
      "merging review running shipped stopped",
    );
    assert.equal(new Set(labels.map(({ mask }) => mask)).size, 5);
    for (const { key, mask, size, word, ink } of labels) {
      assert.match(mask, /^url\("data:image\/svg/, key);
      assert.deepEqual([size, word, ink], ["14px 14px", "14px 600", true], key);
    }
  }
});

test("the marks of a list share one left edge", async () => {
  const { rows, short } = await look(
    "/factory/work",
    { width: 1360, shows: ".records .state" },
    () => {
      const edges = () =>
        [...document.querySelectorAll(".records li")].map((row) => [
          row.querySelector("time").textContent,
          row.querySelector(".state").getBoundingClientRect().left,
        ]);
      const rows = edges();
      // The fixture has one project, so one row gets a shorter name.
      document.querySelector(".record-parent").textContent = "Project: Short";
      return { rows, short: edges() };
    },
  );
  assert.ok(rows.some(([fact]) => fact.startsWith("Merged ")));
  assert.ok(rows.some(([fact]) => !fact.startsWith("Merged ")));
  for (const list of [rows, short])
    assert.equal(new Set(list.map(([, left]) => left)).size, 1, `${list}`);
});

test("the search field has one focus ring and keeps its size", async () => {
  for (const width of [390, 1360]) {
    const { rest, focus } = await look(
      "/factory/work",
      { width, shows: ".work-fields input" },
      () => {
        const input = document.querySelector(".work-fields input");
        const box = input.closest(".astryx-text-input");
        const read = () => {
          // The component moves to its focus colours over a short time.
          for (const move of box.getAnimations()) move.finish();
          const { borderColor, boxShadow, outlineStyle, outlineWidth } =
            getComputedStyle(box);
          const { x, y, width, height } = box.getBoundingClientRect();
          return {
            input: getComputedStyle(input).outlineStyle,
            ring: outlineStyle === "none" ? "none" : outlineWidth,
            box: [borderColor, boxShadow, x, y, width, height].join(" "),
          };
        };
        const rest = read();
        input.focus();
        return { rest, focus: read() };
      },
    );
    assert.equal(rest.ring, "none");
    assert.deepEqual(focus, { input: "none", ring: "2px", box: rest.box });
  }
});

test("the key has the square of each state in the floor", async () => {
  const { floor, key } = await look(
    "/factory",
    { width: 1360, shows: ".floor-key a" },
    squares,
  );
  assert.deepEqual(Object.keys(key), STATES);
  assert.equal(new Set(STATES.map((state) => key[state].look)).size, 5);
  for (const state of STATES) {
    assert.equal(key[state].look, floor[state].look, state);
    assert.equal(key[state].width, "10px", state);
  }
});

test("an issue that did not load is not a stopped one", async () => {
  for (const width of [390, 1360]) {
    const { floor, key } = await look(
      "/factory",
      {
        width,
        shows: ".floor-key [data-state='unread']",
        missing: "DEMO-104",
      },
      squares,
    );
    assert.equal(floor.unread.look, key.unread.look);
    assert.match(floor.unread.look, /^rgba\(0, 0, 0, 0\) .* 1px inset 1$/);
    assert.notEqual(floor.unread.look, floor.Stopped.look);
    assert.notEqual(key.unread.look, key.Stopped.look);
  }
});
