// The page of a server with a strict policy: README.md, "A page with a strict
// policy". Its files are in test/strict/.
import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { test } from "node:test";
import { cssOf, fill } from "../blocks.mjs";
import { openPage } from "./browser.mjs";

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
