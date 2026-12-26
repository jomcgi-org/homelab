// The places of a story: the numbers in its title, the ways on under the sheet,
// the comment of a figure, the name of a chapter, and the marks of the rows.
import assert from "node:assert/strict";
import { test } from "node:test";
import { faultsOf, openPage } from "./browser.mjs";
import { storyPage } from "./story-page.mjs";

test("a story has no fault of the page checks", async () => {
  assert.deepEqual(await faultsOf(storyPage()), []);
});

/** Runs in the page: each number in text, and the digits that stand over it. */
const numbersOf = () =>
  [...document.querySelectorAll("[data-roll]")].map((number) => {
    const [value, roll] = number.children;
    const box = (element) => {
      const { left, top, width, height } = element.getBoundingClientRect();
      return [left, top, width, height];
    };
    return {
      text: number.textContent,
      shows: getComputedStyle(value).opacity === "1",
      far:
        roll &&
        Math.max(...box(roll).map((side, i) => Math.abs(side - box(value)[i]))),
    };
  });

test("the numbers of a title roll once, on their place", async () => {
  for (const width of [390, 1360]) {
    const tab = await openPage(storyPage("plotted"), { width, motion: true });
    const lines = () =>
      tab.evaluate(() => document.querySelector("h1").offsetHeight);
    const before = await lines();
    const [first, second] = await tab.evaluate(numbersOf);
    for (const [number, text] of [
      [first, "1,018"],
      [second, "1,367"],
    ]) {
      assert.deepEqual([number.text, number.shows], [text, false]);
      // The digits end where the number stands, so the change does not show.
      assert.ok(number.far < 1, `${number.far}`);
    }
    // The second one starts 60 ms after the first one.
    assert.deepEqual(
      await tab.evaluate(() =>
        [...document.querySelectorAll("h1 .roll")].map((roll) =>
          Math.min(
            ...roll
              .getAnimations({ subtree: true })
              .map(({ effect }) => effect.getTiming().delay),
          ),
        ),
      ),
      [0, 60],
    );
    await tab.waitForFunction(() => !document.querySelector("h1 .roll"));
    assert.ok((await tab.evaluate(numbersOf))[0].shows);
    assert.equal(await lines(), before);
    await tab.context().close();
  }
});

test("a number in a title does not roll below Plotted or with less motion", async () => {
  for (const [level, motion] of [
    ["", true],
    ["quiet", true],
    ["plotted", false],
  ]) {
    const tab = await openPage(storyPage(level), { motion });
    for (const { shows, far } of await tab.evaluate(numbersOf))
      assert.deepEqual([shows, far], [true, undefined], level);
    await tab.context().close();
  }
});

test("the ways on stand under the frame of the hero, 44 px high", async () => {
  for (const width of [390, 1360]) {
    const tab = await openPage(storyPage(), { width });
    const { room, left, heights } = await tab.evaluate(() => {
      const box = (selector) =>
        document.querySelector(selector).getBoundingClientRect();
      const frame = Math.max(box(".meta").bottom, box(".lede").bottom);
      return {
        room: box(".hero > .actions").top - frame,
        left: box(".hero > .actions").left - box("h1").left,
        heights: [...document.querySelectorAll(".hero > .actions > a")].map(
          (link) => link.offsetHeight,
        ),
      };
    });
    assert.ok(room >= 16, `${room}`);
    assert.equal(left, 0);
    assert.deepEqual(heights, [44, 44, 44]);
    await tab.context().close();
  }
});

test("a comment in one figure of a pair moves no frame", async () => {
  const tab = await openPage(storyPage(), { width: 1360 });
  const [one, two] = await tab.evaluate(() =>
    [...document.querySelectorAll(".grid.two > .figure")].map((figure) => {
      const box = (selector) =>
        figure.querySelector(selector)?.getBoundingClientRect();
      const [chart, source] = [box(".chart"), box(".source")];
      return {
        lines: [chart.top, chart.bottom, source.top],
        words: (box(".comment") ?? box(".claim")).bottom,
      };
    }),
  );
  assert.deepEqual(one.lines, two.lines);
  assert.ok(Math.abs(one.words - two.words) < 1);
  await tab.context().close();
});

test("the mark of a row says what a press does", async () => {
  const tab = await openPage(storyPage());
  const marksOf = (selector) =>
    tab.evaluate(
      (row) => [
        ...new Set(
          [...document.querySelectorAll(row)].map((each) => {
            const mark = each.querySelector(".chev");
            return mark && getComputedStyle(mark).rotate;
          }),
        ),
      ],
      selector,
    );
  assert.deepEqual(await marksOf(".row summary"), ["none"]);
  assert.deepEqual(await marksOf(".row > a"), ["-90deg"]);
  assert.deepEqual(await marksOf(".row-line"), [null]);
  await tab.context().close();
});

test("a jump to a chapter gives its name the focus, and no ring", async () => {
  const jumps = {
    "a script, with no press before": (tab) =>
      tab.evaluate(() => document.querySelector("#numbers").focus()),
    "a click": (tab) => tab.locator('.hero a[href="#numbers"]').click(),
    "a key": (tab) => tab.locator('.hero a[href="#numbers"]').press("Enter"),
  };
  for (const [name, jump] of Object.entries(jumps)) {
    const tab = await openPage(storyPage());
    await jump(tab);
    await tab.waitForFunction(() => document.activeElement.id === "numbers");
    const { ring, top } = await tab.evaluate(() => ({
      ring: getComputedStyle(document.activeElement).outlineStyle,
      top: document.activeElement.getBoundingClientRect().top,
    }));
    assert.equal(ring, "none", name);
    // Room for what stands over it.
    assert.ok(top >= 23, `${name}: ${top}`);
    await tab.context().close();
  }
});

test("a link in a stat takes a finger, and one number needs no other", async () => {
  const tab = await openPage(storyPage());
  const { height, found } = await tab.evaluate(() => {
    const link = document.querySelector(".delta a");
    link.scrollIntoView({ block: "center" });
    const { left, right, top, bottom } = link.getBoundingClientRect();
    const [x, y] = [(left + right) / 2, (top + bottom) / 2];
    return {
      height: bottom - top,
      found: [-21, 21].map(
        (far) => document.elementFromPoint(x, y + far) === link,
      ),
    };
  });
  assert.ok(height < 30);
  assert.deepEqual(found, [true, true]);
  await tab.context().close();
});
