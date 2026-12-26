// A row with an address, and the look of an open sheet. The kit has no script
// for the sheet, so each test opens it.
import assert from "node:assert/strict";
import { test } from "node:test";
import { faultsOf, openPage } from "./browser.mjs";
import { foldRows, linkRows, MANY, sheet, sheetPage } from "./sheet-page.mjs";

const STATES = [390, 1360].flatMap((width) =>
  ["light", "dark"].map((theme) => ({ width, theme })),
);
/** Opens the page of the sheet as a script does it. */
async function openSheet(options, body) {
  const page = await openPage(
    sheetPage(linkRows(MANY) + sheet(body), "quiet"),
    options,
  );
  await page.locator(".sheet").evaluate((dialog) => dialog.showModal());
  return page;
}

test("a row with an address has the picture of the closed fold, but its mark", async () => {
  for (const state of STATES) {
    const pictures = [];
    for (const rows of [foldRows(), linkRows()]) {
      const page = await openPage(sheetPage(rows), state);
      await page.evaluate(() => {
        for (const mark of document.querySelectorAll(".chev")) mark.remove();
      });
      pictures.push(await page.locator(".rows").screenshot());
      await page.context().close();
    }
    assert.ok(pictures[0].equals(pictures[1]), JSON.stringify(state));
  }
});

test("a press makes both forms of a row smaller", async () => {
  for (const [rows, target] of [
    [foldRows(), "summary"],
    [linkRows(), ".row > a"],
  ]) {
    const page = await openPage(sheetPage(rows, "quiet"), { motion: true });
    const row = page.locator(target).first();
    await row.hover();
    await page.mouse.down();
    assert.match(
      await row.evaluate((element) => getComputedStyle(element).transform),
      /^matrix/,
      target,
    );
    await page.context().close();
  }
});

test("the pages have no fault in four states", async () => {
  assert.deepEqual(await faultsOf(sheetPage(linkRows())), []);
  const open = sheet().replace("<dialog", "<dialog open");
  assert.deepEqual(await faultsOf(sheetPage(open)), []);
});

test("the sheet fills a phone, and stands at the right of a wide window", async () => {
  for (const [width, box] of [
    [390, { x: 0, y: 0, width: 390, height: 844 }],
    [1360, { x: 800, y: 0, width: 560, height: 900 }],
  ]) {
    const page = await openSheet({ width });
    assert.deepEqual(await page.locator(".sheet").boundingBox(), box);
    // The actions stay in view.
    const actions = await page.locator(".sheet .actions").boundingBox();
    assert.ok(actions.y + actions.height <= box.height);
    await page.context().close();
  }
});

test("the page behind an open sheet does not scroll, and keeps its place", async () => {
  const page = await openSheet({ width: 1360 });
  const place = () => page.evaluate(() => scrollY);
  const wheel = async (x) => {
    await page.mouse.move(x, 400);
    await page.mouse.wheel(0, 300);
    await page.waitForTimeout(200);
  };
  await wheel(200);
  await wheel(1100);
  assert.equal(await place(), 0);
  await page.locator(".sheet").evaluate((dialog) => dialog.close());
  await wheel(200);
  assert.ok((await place()) > 0);
});

test("the times of a move are there only for a reader who wants motion", async () => {
  const timesOf = (page) =>
    page.evaluate(() =>
      ["--m-sheet", "--m-sheet-back", "--e-sheet"].map((name) =>
        getComputedStyle(document.documentElement).getPropertyValue(name),
      ),
    );
  for (const [level, motion, want] of [
    ["quiet", true, ["240ms", "200ms", "cubic-bezier(0.22, 1, 0.36, 1)"]],
    ["plotted", true, ["240ms", "200ms", "cubic-bezier(0.22, 1, 0.36, 1)"]],
    ["quiet", false, ["", "", ""]],
    ["", true, ["", "", ""]],
  ]) {
    const page = await openPage(sheetPage(linkRows(), level), { motion });
    assert.deepEqual(await timesOf(page), want, `${level} ${motion}`);
    await page.context().close();
  }
});

test("on paper the open sheet is the document", async () => {
  const page = await openSheet({ width: 1360 }, "<p>A line.</p>".repeat(80));
  const shown = () =>
    page.evaluate(() => {
      const { height } = document
        .querySelector(".sheet-body")
        .getBoundingClientRect();
      const sheet = document.querySelector(".sheet");
      return {
        rows: document.querySelector(".rows").checkVisibility(),
        title: document.querySelector(".sheet-title").checkVisibility(),
        back: document.querySelector(".sheet-back").checkVisibility(),
        dim: getComputedStyle(sheet, "::backdrop").display,
        whole: sheet.getBoundingClientRect().height > height,
      };
    });
  assert.deepEqual(await shown(), {
    rows: true,
    title: true,
    back: true,
    dim: "block",
    whole: false,
  });
  await page.emulateMedia({ media: "print" });
  assert.deepEqual(await shown(), {
    rows: false,
    title: true,
    back: false,
    dim: "none",
    whole: true,
  });
  // With no open sheet the list prints.
  await page.locator(".sheet").evaluate((dialog) => dialog.close());
  assert.equal((await shown()).rows, true);
});
