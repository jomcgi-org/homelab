// Code: a long line stays in its box.
import assert from "node:assert/strict";
import { test } from "node:test";
import { openPage } from "./browser.mjs";

/** Runs in the page: the room to scroll, and the focus. */
const measure = () => {
  const code = document.querySelector(".code");
  return {
    inside: code.scrollWidth - code.clientWidth,
    page: document.documentElement.scrollWidth - innerWidth,
    focus: document.activeElement === code,
  };
};

for (const width of [390, 1360])
  test(`a long line scrolls in its box by keyboard at ${width} px`, async () => {
    const tab = await openPage("explainer.html", { width });
    const before = await tab.evaluate(measure);
    assert.ok(before.inside > 100, `${before.inside} px to scroll`);
    assert.equal(before.page, 0);

    // The code boxes are the only stops of the page.
    await tab.keyboard.press("Tab");
    assert.equal((await tab.evaluate(measure)).focus, true);
    await tab.keyboard.press("ArrowRight");
    await tab.waitForFunction(
      () => document.querySelector(".code").scrollLeft > 0,
      null,
      { timeout: 5_000 },
    );
    const ring = await tab.evaluate(() => {
      const { outlineStyle, outlineWidth } = getComputedStyle(
        document.activeElement,
      );
      return [outlineStyle, outlineWidth];
    });
    assert.deepEqual(ring, ["solid", "2px"]);
    for (const name of ["Commit message", "Gate rule (YAML)"])
      assert.equal(
        await tab.getByRole("region", { name, exact: true }).count(),
        1,
      );
    await tab.context().close();
  });

test("paper shows a long line in full", async () => {
  // The margins of the kit leave 673 px of A4.
  const tab = await openPage("explainer.html", { width: 673 });
  await tab.emulateMedia({ media: "print" });
  const { inside, page } = await tab.evaluate(measure);
  assert.deepEqual([inside, page], [0, 0]);
  await tab.context().close();
});
