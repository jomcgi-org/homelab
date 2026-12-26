// The page of a server with a strict policy: README.md, "A page with a strict
// policy". Its files are in test/strict/.
import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { test } from "node:test";
import { cssOf, fill, fillScript, NAMES, SCRIPTS } from "../blocks.mjs";
import { openPage } from "./browser.mjs";
import { KIT_CSS } from "./rules.mjs";

/** The policy of a service whose files come from its own host. */
const POLICY =
  "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; font-src 'self'; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'";

const folder = new URL("strict/", import.meta.url);
/** The text of each file of the page, by its name. */
const FILES = Object.fromEntries(
  readdirSync(folder).map((name) => [
    name,
    readFileSync(new URL(name, folder), "utf8"),
  ]),
);

/** Opens the page. `files` takes the place of its own files. Returns the
 * Playwright page, and what the browser refused or reported. */
async function open({ files, policy = POLICY, ...options } = {}) {
  const site = { policy, files: { ...FILES, ...files } };
  const errors = [];
  const page = await openPage(site.files["page.html"], {
    ...options,
    site,
    async before(tab) {
      tab.on("pageerror", (error) => errors.push(error.message));
      tab.on("console", (message) => {
        if (message.type() === "error") errors.push(message.text());
      });
      await tab.addInitScript(() => {
        globalThis.refused = [];
        document.addEventListener("securitypolicyviolation", (event) =>
          globalThis.refused.push(
            `${event.effectiveDirective} ${event.blockedURI}`,
          ),
        );
      });
    },
  });
  /** All that the browser refused, and each error of the console. */
  const faults = async () => [
    ...(await page.evaluate(() => globalThis.refused)),
    ...errors,
  ];
  return { page, faults };
}

/** The same style with each mark as a `data:` image. */
const names = fill(FILES["page.css"]).blocks[0].names;
const DATA_CSS = `${cssOf(names.filter((name) => name !== "mark-files"))}\n${
  FILES["page.css"].split("/* kit-block:end */")[1]
}`;

/** The pictures of a fold row, of its mark and of a state. */
async function picturesOf(options) {
  const { page, faults } = await open(options);
  const row = page.locator("#copies > .row").first();
  const pictures = [];
  for (const part of [row, row.locator(".chev"), row.locator(".state")])
    pictures.push((await part.screenshot()).toString("base64"));
  const found = await faults();
  await page.context().close();
  return { pictures, faults: found };
}

/** Runs in a blank page: the most that one colour channel of two pictures
 * differs, of 255. */
async function apart(pair) {
  const [one, other] = await Promise.all(
    pair.map(async (png) => {
      const image = new Image();
      image.src = `data:image/png;base64,${png}`;
      await image.decode();
      const { width, height } = image;
      const context = new OffscreenCanvas(width, height).getContext("2d");
      context.drawImage(image, 0, 0);
      return context.getImageData(0, 0, width, height);
    }),
  );
  if (one.width !== other.width || one.height !== other.height) return 255;
  return one.data.reduce(
    (most, value, i) => Math.max(most, Math.abs(value - other.data[i])),
    0,
  );
}

for (const theme of ["light", "dark"])
  test(`a mark from a file has the picture of the mark of the kit, ${theme}`, async () => {
    const own = await picturesOf({ theme });
    assert.deepEqual(own.faults, []);
    const files = { "page.css": DATA_CSS };
    const kit = await picturesOf({
      theme,
      files,
      policy: POLICY.replace("img-src 'self'", "$& data:"),
    });
    assert.deepEqual(kit.faults, []);
    // The policy of the page refuses the marks of the kit, and nothing shows.
    const refused = await picturesOf({ theme, files });
    assert.ok(refused.faults.includes("img-src data"), refused.faults.join());

    const lab = await openPage("<!doctype html><title>Lab</title>");
    for (const [i, part] of ["the row", "its mark", "its state"].entries()) {
      const differs = (other) =>
        lab.evaluate(apart, [kit.pictures[i], other.pictures[i]]);
      // Chromium does not draw a round corner the same each time.
      assert.ok((await differs(own)) <= 2, part);
      assert.ok((await differs(refused)) > 50, `${part} with no mark`);
    }
    await lab.context().close();
  });

/** Runs in the page: presses the row, and returns the move that starts. */
const press = (summary) => {
  summary.click();
  return summary.parentElement.dataset.fold;
};

for (const motion of [true, false])
  test(`a fold row has its chevron, and it opens and closes, ${motion ? "with its move" : "with less motion"}`, async () => {
    const { page, faults } = await open({ motion });
    const late = page.locator("#done > .rows > .row");
    await late.nth(2).waitFor();
    // The row of the page, and one that the host wrote later.
    for (const row of [page.locator("#copies > .row").first(), late.nth(1)]) {
      const [summary, body, chevron] = ["summary", ".row-body", ".chev"].map(
        (part) => row.locator(part),
      );
      assert.deepEqual(
        await chevron.evaluate((mark) => {
          const { width, height, maskImage } = getComputedStyle(mark);
          return [width, height, maskImage];
        }),
        ["16px", "16px", 'url("http://page.test/mark-chevron.svg")'],
      );
      assert.equal(await body.isVisible(), false);
      assert.equal(await summary.evaluate(press), motion ? "open" : undefined);
      await body.waitFor({ state: "visible" });
      await row.locator("details:not([data-fold])").waitFor();
      assert.equal(await summary.evaluate(press), motion ? "close" : undefined);
      await body.waitFor({ state: "hidden" });
      assert.equal(await row.locator("details[open]").count(), 0);
    }
    assert.deepEqual(await faults(), []);
    await page.context().close();
  });

test("a part that failed says its cause, and a press asks the host again", async () => {
  const { page, faults } = await open();
  const part = page.locator('[data-part="space"]');
  const place = part.locator(".load");
  assert.equal(await place.textContent(), "Did not load");
  assert.equal(
    await part.locator(".fail > p").textContent(),
    "The source did not answer in time.",
  );
  const again = part.getByRole("button", { name: "Try again: Space" });
  assert.equal(await again.textContent(), "Try again");
  await page.evaluate(() => {
    globalThis.asked = [];
    document.addEventListener("kit:retry", ({ target }) =>
      globalThis.asked.push(target.dataset.part),
    );
  });
  await again.click();
  assert.deepEqual(await page.evaluate(() => globalThis.asked), ["space"]);
  // The host of the page answers the event with data.
  await page.getByText("1.2 TB of 4 TB").waitFor();
  assert.equal(await part.locator(".fail").count(), 0);
  assert.equal(await place.textContent(), "");
  assert.deepEqual(await faults(), []);
  await page.context().close();
});

test("a part ends with the rows that the host writes after the page is ready", async () => {
  let answer;
  const late = new Promise((done) => {
    answer = () => done(FILES["checks.json"]);
  });
  const { page, faults } = await open({ files: { "checks.json": late } });
  const part = page.locator('[data-part="checks"]');
  const place = part.locator(".load");
  await place.getByText("Loading", { exact: true }).waitFor();
  assert.equal(await part.getByRole("tab").count(), 2);
  assert.equal(await part.locator(".row-title").count(), 0);

  answer();
  await part.locator(".row-title").first().waitFor();
  assert.deepEqual(await part.locator("#done .row-title").allTextContents(), [
    "Notes against their source",
    "Photos against their source",
    "Free space of the disk",
  ]);
  assert.equal(await part.getAttribute("data-load"), null);
  assert.equal(await part.getAttribute("data-at"), "2026-12-22T12:00Z");
  // The word "Loading" does not come back after its delay.
  await page.waitForTimeout(600);
  assert.equal(await place.textContent(), "");
  assert.equal(await part.locator(".fail").count(), 0);
  assert.doesNotMatch(await part.innerText(), /Loading|Did not load|Try again/);
  // A tab counts the rows of the host, and not those of the frame.
  assert.deepEqual(await part.locator(".count").allTextContents(), ["3", "1"]);
  assert.deepEqual(await faults(), []);
  await page.context().close();
});

test("the tabs of a board change the panel", async () => {
  const { page, faults } = await open();
  await page.locator("#done .row-title").first().waitFor();
  const shown = () =>
    page
      .locator(".board > section")
      .evaluateAll((panels) =>
        panels.filter((panel) => panel.checkVisibility()).map(({ id }) => id),
      );
  const [done, waiting] = ["Done 3", "Waiting 1"].map((name) =>
    page.getByRole("tab", { name, exact: true }),
  );
  assert.deepEqual(await shown(), ["done"]);
  await waiting.click();
  assert.deepEqual(await shown(), ["waiting"]);
  assert.equal(await waiting.getAttribute("aria-selected"), "true");
  await page.getByText("Photos against their source, again").waitFor();
  await waiting.press("ArrowLeft");
  assert.deepEqual(await shown(), ["done"]);
  assert.equal(await done.getAttribute("aria-selected"), "true");
  assert.deepEqual(await faults(), []);
  await page.context().close();
});

test("the policy refuses no part of the kit", async () => {
  const style = fill(
    `/* kit-block:begin ${NAMES.join(" ")} mark-files */\n/* kit-block:end */\n`,
  );
  const script = fillScript(`/* kit-script: ${SCRIPTS.join(" ")} */\n`);
  const own = {
    "page.css": style.text,
    "kit.js": script.text,
    ...Object.fromEntries(style.marks),
  };
  const pages = readdirSync(new URL("../pages/", import.meta.url)).filter(
    (name) => name.endsWith(".html"),
  );
  let drawings = 0;
  for (const name of pages) {
    const html = readFileSync(
      new URL(`../pages/${name}`, import.meta.url),
      "utf8",
    )
      .replace(KIT_CSS, "page.css")
      .replace(KIT_CSS.replace(/css$/, "js"), "kit.js");
    assert.ok(!html.includes(KIT_CSS.slice(0, -3)), name);
    const { page, faults } = await open({
      files: { ...own, "page.html": html },
      motion: true,
    });
    // At this level a script turns Arrive off with a sheet of its own.
    if (html.includes('data-motion="plotted"'))
      await page.waitForFunction(() => document.adoptedStyleSheets.length);
    drawings += await page.locator(".chart svg").count();
    assert.deepEqual(await faults(), [], name);
    await page.context().close();
  }
  assert.ok(drawings >= 5, `${drawings}`);
});
