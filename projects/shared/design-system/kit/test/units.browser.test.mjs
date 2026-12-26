// The look of the unit plot. The kit has no script for it, so the markup of
// each state stands in the page.
import assert from "node:assert/strict";
import { test } from "node:test";
import { faultsOf, openPage } from "./browser.mjs";
import {
  drawnUnits,
  plainUnits,
  UNIT_STATES,
  unitItems,
  unitsPage,
} from "./units-page.mjs";

const ITEMS = unitItems(1367);
/** What the script of a page measures at each width. */
const ROOMS = [
  { page: 390, width: 350, most: 260 },
  { page: 360, width: 320, most: 260 },
  { page: 1360, width: 1120, most: 130 },
];

/** Opens a page with one figure, and calls `look` in it. */
async function inPage(html, options, look, argument) {
  const page = await openPage(unitsPage(html), options);
  const found = await page.evaluate(look, argument);
  await page.context().close();
  return found;
}

test("the room of the plot is what a script has to measure", async () => {
  for (const { page, width, most } of ROOMS)
    for (const dense of [false, true])
      assert.deepEqual(
        await inPage(
          drawnUnits(ITEMS, { width, most, dense }),
          { width: page },
          () => {
            const chart = document.querySelector(".chart");
            const plot = document.querySelector(".chart-plot");
            const { paddingLeft, paddingRight } = getComputedStyle(plot);
            return {
              chart: chart.clientWidth,
              plot:
                plot.clientWidth -
                parseFloat(paddingLeft) -
                parseFloat(paddingRight),
              most: getComputedStyle(chart).getPropertyValue("--unit-height"),
            };
          },
        ),
        { chart: width, plot: width, most: `${dense ? 130 : most}px` },
      );
});

test("1,367 squares are whole, 6 px or more, and in the bound", async () => {
  for (const { page, width, most } of ROOMS) {
    const { side, height, over } = await inPage(
      drawnUnits(ITEMS, { width, most }),
      { width: page },
      () => {
        const boxes = [
          ...document.querySelectorAll(".chart-marks > .unit"),
        ].map((path) => path.getBoundingClientRect());
        const top = Math.min(...boxes.map((box) => box.top));
        const bottom = Math.max(...boxes.map((box) => box.bottom));
        const path = document.querySelector(".chart-marks > .unit");
        return {
          side: Number(/h([\d.]+)/.exec(path.getAttribute("d"))[1]) + 1,
          // The box of a path does not hold its line.
          height: bottom - top + 1,
          over: document.documentElement.scrollWidth - innerWidth,
        };
      },
    );
    assert.ok(side >= 6, `${side}`);
    assert.ok(height <= most, `${height}`);
    assert.ok(over <= 0);
  }
});

test("the answer has one height for the hint and for each item", async () => {
  const words = "a title with many words in it ".repeat(9);
  const items = [
    ["", []],
    ["Short", ["opened 1 Nov"]],
    [words, ["opened 1 Nov", "merged 2 Nov"]],
  ].map(([title, facts], i) => ({
    ...ITEMS[i],
    ...{ title, facts },
  }));
  for (const width of [390, 1360]) {
    const heights = new Set();
    for (const at of [-1, 0, 1, 2])
      for (const held of [false, true])
        heights.add(
          await inPage(
            drawnUnits(items, { at, held }),
            { width },
            () => document.querySelector(".unit-answer").offsetHeight,
          ),
        );
    assert.equal(heights.size, 1, [...heights].join());
  }
});

/** The inside and the line of each state, as the names of the tokens. */
function huesOf(states) {
  const chart = document.querySelector(".chart");
  const probe = chart.appendChild(document.createElement("i"));
  const names = new Map(
    ["focal", "comparison", "context", "surface"].map((name) => {
      probe.setAttribute("class", "probe");
      probe.style.color = `var(--${name})`;
      return [getComputedStyle(probe).color, name];
    }),
  );
  const list = document.querySelector(".units ol");
  return states.map((state) => {
    const path = document.querySelector(".chart-marks > .unit");
    path.dataset.state = state;
    const { fill, stroke } = getComputedStyle(path);
    const line = list.firstElementChild;
    line.dataset.state = state;
    const mark = getComputedStyle(line, "::before");
    return [fill, stroke, mark.backgroundColor, mark.borderTopColor].map(
      (colour) => names.get(colour) ?? colour,
    );
  });
}

test("a hue says if the work is open, and a full square reached its next stage", async () => {
  const states =
    "shipped merged stopped failed review queued running merging blocked".split(
      " ",
    );
  for (const theme of ["light", "dark"])
    for (const [open, [shipped, stopped, review, ...rest]] of [
      [
        false,
        [
          ["focal", "focal"],
          ["surface", "context"],
          ["comparison", "comparison"],
          ["surface", "comparison"],
        ],
      ],
      [
        true,
        [
          ["context", "context"],
          ["surface", "context"],
          ["focal", "focal"],
          ["surface", "focal"],
        ],
      ],
    ]) {
      const hollow = rest[0];
      assert.deepEqual(
        await inPage(
          drawnUnits(ITEMS.slice(0, 40), { open }),
          { theme },
          huesOf,
          states,
        ),
        [
          ...[shipped, shipped, stopped, stopped, review],
          ...[hollow, hollow, hollow, hollow],
        ].map((pair) => [...pair, ...pair]),
        `${open} ${theme}`,
      );
    }
});

test("the fold is a box of 420 px at most, and a press on a line is its link", async () => {
  const page = await openPage(unitsPage(plainUnits(ITEMS)));
  await page.locator(".units summary").click();
  const { height, low, hit } = await page.evaluate(() => {
    const lines = [...document.querySelectorAll(".units li")];
    const box = lines[0].getBoundingClientRect();
    return {
      height: document.querySelector(".units ol").offsetHeight,
      low: Math.min(...lines.map((line) => line.offsetHeight)),
      hit: [
        [box.left + 2, box.top + 3],
        [box.right - 20, box.bottom - 3],
      ].map(([x, y]) => document.elementFromPoint(x, y)?.localName),
    };
  });
  assert.equal(height, 420);
  assert.ok(low >= 44, `${low}`);
  assert.deepEqual(hit, ["a", "a"]);
  await page.context().close();
});

const PAGES = {
  "without script": [plainUnits(ITEMS)],
  "at rest": [drawnUnits(ITEMS)],
  "with a held square": [drawnUnits(ITEMS, { at: 700, held: true })],
  "that scrolls, dense": [
    drawnUnits(ITEMS, { most: 130, dense: true, at: 1300 }),
  ],
  "of a console, with a state of the key": [
    drawnUnits(ITEMS, { open: true, only: UNIT_STATES[0][0] }),
  ],
};
for (const [name, figures] of Object.entries(PAGES))
  test(`a unit plot ${name} has no fault in four states`, async () => {
    assert.deepEqual(await faultsOf(unitsPage(...figures)), []);
  });

test("paper has the whole grid, and no answer", async () => {
  for (const most of [260, 20]) {
    const page = await openPage(
      unitsPage(
        drawnUnits(ITEMS, { most, at: 700, held: true, only: "review" }),
      ),
      { width: 640 },
    );
    await page.emulateMedia({ media: "print" });
    const found = await page.evaluate(() => {
      const shown = (selector) =>
        document.querySelector(selector)?.getClientRects().length > 0;
      const drawing = document
        .querySelector(".chart-svg")
        .getBoundingClientRect();
      const plot = document
        .querySelector(".chart-plot")
        .getBoundingClientRect();
      return {
        answer: shown(".unit-answer"),
        row: shown(".unit-row"),
        ring: shown(".unit-now"),
        marks: shown(".chart-marks"),
        faded: [...document.querySelectorAll(".chart-marks > *")].some(
          (path) => getComputedStyle(path).opacity !== "1",
        ),
        inside: drawing.left >= plot.left && drawing.right <= plot.right,
        ratio: drawing.width / drawing.height,
        whole: (({ width, height }) => width / height)(
          document.querySelector(".chart-svg").viewBox.baseVal,
        ),
      };
    });
    const { ratio, whole, ...rest } = found;
    assert.deepEqual(rest, {
      ...{ answer: false, row: false, ring: false, marks: true },
      ...{ faded: false, inside: true },
    });
    assert.ok(Math.abs(ratio / whole - 1) < 0.02, `${ratio} ${whole}`);
    await page.context().close();
  }
});
