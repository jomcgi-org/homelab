// The server writes the views. Only the kit script runs on this page.
import assert from "node:assert/strict";
import { test } from "node:test";
import { faultsOf, openPage } from "./browser.mjs";
import { readsPage } from "./reads-page.mjs";

const PAGE = readsPage();
const open = async (t, options) => {
  const page = await openPage(PAGE, options);
  t.after(() => page.context().close());
  return page;
};

test("the seed library passes the page check in all four states", async () => {
  assert.deepEqual(await faultsOf(PAGE), []);
});

test("the kit leaves the tabs from the server alone", async (t) => {
  const before = await open(t, { script: false });
  const after = await open(t);
  assert.equal(await after.evaluate(() => typeof Kit.piece), "function");
  const markup = (page) =>
    page.locator(".tabs").evaluate((row) => row.outerHTML);
  assert.equal(await markup(after), await markup(before));
});

test("a long tab row can wrap on a phone and stays one line on a wide page", async (t) => {
  for (const width of [390, 1360]) {
    const page = await open(t, { width });
    const measure = () =>
      page.locator(".tabs").evaluate((row) => {
        const box = row.getBoundingClientRect();
        const tabs = [...row.children].map((tab) =>
          tab.getBoundingClientRect(),
        );
        return {
          lines: new Set(tabs.map((tab) => tab.top)).size,
          inView: tabs.every(
            (tab) => tab.left >= box.left && tab.right <= box.right,
          ),
          scrolls: row.scrollWidth > row.clientWidth,
          heights: tabs.map((tab) => tab.height),
          widths: tabs.map((tab) => tab.width),
        };
      });
    const wrapped = await measure();
    assert.equal(wrapped.lines, width === 390 ? 2 : 1);
    assert.ok(wrapped.inView && !wrapped.scrolls);
    assert.ok(wrapped.heights.every((height) => height >= 44));
    await page
      .locator(".tabs")
      .evaluate((row) => row.removeAttribute("data-wrap"));
    const plain = await measure();
    if (width === 1360) assert.deepEqual(plain, wrapped);
    else {
      assert.equal(plain.lines, 1);
      assert.ok(plain.scrolls && !plain.inView);
    }
  }
});

for (const width of [390, 1360]) {
  const sticky = width === 390 ? ".tools-find" : ".tools";
  test(`at ${width} px the search stays in view as the list scrolls`, async (t) => {
    const page = await open(t, { width });
    await page.evaluate(() => scrollTo(0, 700));
    const box = (selector) => page.locator(selector).boundingBox();
    assert.equal((await box(sticky)).y, 0);
    assert.ok((await box(".tools-search")).y >= 0);
    const choices = await box(".tools-choices");
    if (width === 390) assert.ok(choices.y + choices.height <= 0);
    else assert.ok(choices.y >= 0);
  });

  test(`at ${width} px Shift and Tab put the focus below the tools`, async (t) => {
    const page = await open(t, { width });
    const rows = page.locator(".row > a");
    await rows.nth(12).evaluate((row) => {
      row.focus();
      row.scrollIntoView({ block: "start" });
    });
    await page.keyboard.press("Shift+Tab");
    const tools = await page.locator(sticky).boundingBox();
    const row = rows.nth(11);
    assert.ok(await row.evaluate((link) => link === document.activeElement));
    assert.equal(tools.y, 0);
    const box = await row.boundingBox();
    assert.ok(box.y >= tools.height, `${box.y} below ${tools.height}`);
    assert.ok(box.y + box.height <= page.viewportSize().height);
  });

  test(`at ${width} px hidden takes each part out of view`, async (t) => {
    const page = await open(t, { width });
    for (const [selector, visible] of [
      [".console-scope", ".console-scope"],
      [".tools-line .btn:first-of-type", ".tools-line .btn:first-of-type"],
      [".tools-choices", ".tools-choices"],
      [".tools", ".tools-search"],
    ]) {
      const part = page.locator(visible);
      assert.ok(await part.isVisible(), selector);
      await page.locator(selector).evaluate((element) => {
        element.hidden = true;
      });
      assert.ok(await part.isHidden(), selector);
    }
  });
}

test("on a phone only the second button shares the line of the search", async (t) => {
  const page = await open(t);
  const beside = async (button, selector) => {
    const [a, b] = await Promise.all([
      page.locator(selector).boundingBox(),
      button.boundingBox(),
    ]);
    assert.ok(a.x + a.width <= b.x);
    assert.ok(Math.abs(a.y + a.height / 2 - b.y - b.height / 2) < 1);
  };
  const buttons = page.locator(".tools-line .btn");
  await beside(buttons.first(), ".tools-line .readout");
  await beside(buttons.last(), ".tools-search");
  await buttons.first().evaluate((button) => {
    button.hidden = true;
  });
  await beside(buttons.last(), ".tools-line .readout");
});

test("a bounded readout holds one to three lines on a phone", async (t) => {
  const page = await open(t);
  const measure = (text) =>
    page.locator(".tools-line .readout").evaluate((line, words) => {
      line.textContent = words;
      return {
        lines: Math.round(
          line.getBoundingClientRect().height /
            parseFloat(getComputedStyle(line).lineHeight),
        ),
        scrolls:
          line.scrollHeight > line.clientHeight &&
          getComputedStyle(line).overflowY === "auto",
      };
    }, text);
  assert.deepEqual(await measure(""), { lines: 1, scrolls: false });
  assert.deepEqual(await measure("w".repeat(200)), { lines: 3, scrolls: true });
});

test("a placeholder uses the second ink in both themes", async (t) => {
  for (const theme of ["light", "dark"]) {
    const page = await open(t, { theme });
    const [colour, ink] = await page
      .locator('input[type="search"]')
      .evaluate((input) => {
        const sample = document.createElement("span");
        sample.style.color = "var(--ink2)";
        document.body.append(sample);
        return [
          getComputedStyle(input, "::placeholder").color,
          getComputedStyle(sample).color,
        ];
      });
    assert.equal(colour, ink, theme);
  }
});
