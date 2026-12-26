// The look of the unit plot. The kit has no script for it, so the markup of
// each state stands in the page.
import assert from "node:assert/strict";
import { test } from "node:test";
import { faultsOf, openPage } from "./browser.mjs";
import {
  drawnUnits,
  linksOf,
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
    // Each list of links has the room of the row, and no list has none.
    const rooms = [[undefined], [[], [1], [0, 1, 2]]].map(async (lists) => {
      const heights = new Set();
      for (const links of lists)
        for (const at of [-1, 0, 1, 2])
          for (const held of [false, true])
            heights.add(
              await inPage(
                drawnUnits(items, {
                  ...{ at, held },
                  links: links?.filter((i) => at >= 0 && i !== at),
                }),
                { width },
                () => document.querySelector(".unit-answer").offsetHeight,
              ),
            );
      assert.equal(heights.size, 1, [...heights].join());
      return [...heights][0];
    });
    const [plain, linked] = await Promise.all(rooms);
    assert.equal(linked - plain, 44);
  }
});

const HELD = 700;
const threadOf = (count, more = {}) =>
  drawnUnits(ITEMS, {
    ...{ at: HELD, held: true, links: linksOf(ITEMS, HELD, count) },
    ...more,
  });

test("a thread is ink, and its squares keep their colour in a faint grid", async () => {
  for (const theme of ["light", "dark"]) {
    const found = await inPage(
      threadOf(12, { only: "stopped" }),
      { theme },
      () => {
        const look = (selector) =>
          getComputedStyle(document.querySelector(selector));
        const own = [...document.querySelectorAll(".chart-front > .unit")];
        return {
          ink: look(".claim").color,
          line: look(".unit-line").stroke,
          ring: [look(".unit-ring").stroke, look(".unit-ring").strokeWidth],
          lines: document.querySelectorAll(".unit-line").length,
          marks: look(".chart-marks").opacity,
          states: own.length,
          faint: own.filter((path) => getComputedStyle(path).opacity !== "1")
            .length,
        };
      },
    );
    const { ink, states, ...rest } = found;
    assert.ok(states > 1);
    assert.deepEqual(rest, {
      ...{ line: ink, ring: [ink, "1px"], lines: 12 },
      ...{ marks: "0.3", faint: 0 },
    });
  }
});

test("the row is one line that scrolls, with room for a finger", async () => {
  for (const width of [390, 1360]) {
    const { row, inside, small, side, words } = await inPage(
      threadOf(40),
      { width },
      () => {
        const row = document.querySelector(".unit-links");
        const buttons = [...row.querySelectorAll("button")].map((button) =>
          button.getBoundingClientRect(),
        );
        return {
          row: row.offsetHeight,
          inside: row.scrollWidth > row.clientWidth,
          small: buttons.filter(
            ({ width, height }) => width < 44 || height < 44,
          ).length,
          side: document.documentElement.scrollWidth - innerWidth,
          words: document.querySelector(".unit-answer > .unit-mark").innerText,
        };
      },
    );
    assert.deepEqual([row, small, side], [44, 0, 0], `${width}`);
    if (width === 390) assert.ok(inside);
    assert.match(words, /12 of 40 linked$/);
  }
});

test("the lines draw at Plotted, fade in at Quiet, and are there at once at Still", async () => {
  for (const [level, motion, wanted] of [
    ["plotted", true, ["unit-draw", 240]],
    ["quiet", true, ["unit-fade", 120]],
    ["", true, undefined],
    ["plotted", false, undefined],
  ])
    for (const held of [true, false]) {
      const page = await openPage(unitsPage(threadOf(2, { held })), { motion });
      // The style of a level starts the moves of the page. This reads them in
      // the same task.
      const found = await page.evaluate((level) => {
        document.documentElement.dataset.motion = level;
        return [...document.querySelectorAll(".unit-line")].flatMap((line) =>
          line
            .getAnimations()
            .map((each) => [
              each.animationName,
              each.effect.getTiming().duration,
            ]),
        );
      }, level);
      const at = `${level}, motion ${motion}, held ${held}`;
      const moves = held && wanted ? [wanted, wanted] : [];
      assert.deepEqual(found, moves, at);
      await page.context().close();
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
  "with a thread of 2": [threadOf(2)],
  "with 12 of 40 links": [threadOf(40)],
  "that scrolls, with a thread": [
    drawnUnits(ITEMS, {
      ...{ most: 130, dense: true, at: 1300, held: true },
      links: linksOf(ITEMS, 1300, 5),
    }),
  ],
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
      unitsPage(threadOf(5, { most, only: "review" })),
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
        line: shown(".unit-line"),
        marks: shown(".chart-marks"),
        faded: [
          ...document.querySelectorAll(".chart-marks, .chart-marks > *"),
        ].some((path) => getComputedStyle(path).opacity !== "1"),
        inside: drawing.left >= plot.left && drawing.right <= plot.right,
        ratio: drawing.width / drawing.height,
        whole: (({ width, height }) => width / height)(
          document.querySelector(".chart-svg").viewBox.baseVal,
        ),
      };
    });
    const { ratio, whole, ...rest } = found;
    assert.deepEqual(rest, {
      ...{ answer: false, row: false, ring: false, line: false },
      ...{ marks: true, faded: false, inside: true },
    });
    assert.ok(Math.abs(ratio / whole - 1) < 0.02, `${ratio} ${whole}`);
    await page.context().close();
  }
});
