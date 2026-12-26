// The answer of a chart that an app draws beside the answer of the kit. Both
// pages show the same charts, and get the same mouse, finger and keys.
import { expect, test } from "vitest";
import { chartPage, day } from "../../kit/test/hard-charts.mjs";
import { linksOf, unitGrid, unitItems } from "../../kit/test/units-page.mjs";
import {
  APP,
  finger,
  keep,
  KIT,
  LIVE,
  openPage,
  pageOf,
  type Point,
  type Theme,
} from "./browser.ts";
import type { Live } from "./live.tsx";
import { type Answering, answersMarkup } from "./parts.tsx";

declare const live: Live;
type Page = Awaited<ReturnType<typeof openPage>>;

const tableOf = (...given: Parameters<typeof chartPage>) =>
  /<table.*<\/table>/s.exec(chartPage(...given))![0];
/** A chart of each form of an app, in page order. */
const [LINE, COLUMNS, RANKED] = [0, 1, 2];
const CHARTS = [
  {
    claim: "The rounds fell under those of a year ago",
    table: tableOf(
      'data-chart="line" data-focal="Now"',
      ['data-label="now">Now', 'data-label="then">A year ago'],
      [
        day(1, "2,012", 1840),
        day(2, 1931, 1914),
        day(3, "no data", 1833),
        day(4, 1409, 1912),
        day(5, 1329, 1930),
        day(6, 1128, 1929),
      ],
    ),
  },
  {
    claim: "Most of the requests came on one day",
    table: tableOf(
      'data-chart="bars" data-focal-at="7 Dec"',
      [">Requests for a place in the queue of the night"],
      Array.from({ length: 14 }, (_, i) =>
        day(
          i + 1,
          i === 9 ? "none" : (900 + ((i * 7919) % 14_000)).toLocaleString("en"),
        ),
      ),
    ),
  },
  {
    claim: "Conflicts take the most time",
    table: tableOf(
      'data-chart="hbars" data-focal="Conflicts"',
      [">Hours"],
      [
        ["Conflicts", null, "1,234.5"],
        ["Rebases after a merge", null, 710],
        ["Other", null, 40],
      ],
    ),
  },
];

/** Runs in the page of the kit: gives the marks of each chart the names of an
 * app, and returns the drawing with its table. */
function nameMarks(): Omit<Answering, "claim">[] {
  return [...document.querySelectorAll<HTMLElement>(".chart")].map((chart) => {
    const own = chart.cloneNode(true) as HTMLElement;
    const all = (selector: string) => [
      ...own.querySelectorAll<SVGElement>(selector),
    ];
    const rows = [...own.querySelector("table")!.tBodies[0]!.rows];
    const kind = chart.dataset.type === "hbars" ? "row" : "column";
    /** The rows with a number in a series. */
    const filled = (k: number) =>
      [...rows.keys()].filter((i) =>
        /\d/.test(rows[i]!.cells[k + 1]!.innerText),
      );
    const name = (mark: SVGElement, kind: string, i: number, k: number) =>
      Object.assign(mark.dataset, {
        mark: kind,
        index: String(i),
        ...(k ? { series: String(k) } : {}),
      });
    all(".bar").forEach((bar, n) => name(bar, kind, filled(0)[n]!, 0));
    ["focal", "comparison"].forEach((role, k) =>
      all(`.point[data-role="${role}"]`).forEach((point, n) =>
        name(point, "point", filled(k)[n]!, k),
      ),
    );
    for (const value of all(".value")) value.dataset.mark = "value";
    for (const line of all(".series-line")) line.dataset.mark = "line";
    // The hair stands on the lines of the grid.
    const floor = all(".baseline")[0]!;
    floor.dataset.mark = "floor";
    floor.parentElement!.append(floor);
    // A gap between the bars has a place and no mark. On the lines, the point of
    // the other series has the row.
    rows.forEach((_, i) => {
      if (chart.dataset.type !== "bars" || filled(0).includes(i)) return;
      const place = document.createElementNS(
        "http://www.w3.org/2000/svg",
        "circle",
      );
      const slots = all(".bar").map((bar) => {
        const [x, width] = ["x", "width"].map((at) =>
          Number(bar.getAttribute(at)),
        );
        return x! + width! / 2;
      });
      // The bars on its two sides are as far from it as from the next one.
      place.setAttribute("cx", String((slots[i - 1]! + slots[i]!) / 2));
      place.setAttribute("cy", "9");
      name(place as SVGElement, "place", i, 0);
      own.querySelector(".chart-marks")!.append(place);
    });
    return {
      html:
        own.querySelector("svg")!.outerHTML +
        own.querySelector(".chart-table")!.outerHTML,
    };
  });
}

/** The table that a chart library adds. It is not the one of the reader. */
const HIDDEN =
  '<div aria-hidden="true" hidden><table><thead><tr><th>slot</th><th>value</th></tr></thead><tbody><tr><th>0</th><td>7</td></tr></tbody></table></div>';

/** Opens the charts with the script of the kit, and as an app. */
async function openBoth(options: object = {}, level?: "plotted") {
  const kit = await openPage(
    pageOf(KIT.css + APP, answersMarkup(CHARTS), KIT.js),
    options,
  );
  const named = await kit.evaluate(nameMarks);
  const app = await openPage(pageOf(LIVE.css + APP, "", LIVE.js), options);
  await app.evaluate(([charts, motion]) => live.answers(charts, motion), [
    named.map(({ html }, i) => ({ ...CHARTS[i]!, html: HIDDEN + html })),
    level,
  ] as const);
  return {
    kit,
    app,
    close: () => Promise.all([kit.context().close(), app.context().close()]),
  };
}

/** Runs in a page: the answer that shows, or null. */
function answerOf() {
  const charts = [...document.querySelectorAll<HTMLElement>(".chart")];
  const at = charts.findIndex((chart) => chart.matches("[data-scrub]"));
  const said = document.querySelector(".chart-status")!.textContent;
  const parts = document.querySelectorAll(
    ".hair, .ring, .scrub, [data-own], [data-under]",
  );
  const chart = charts[at];
  if (!chart)
    return parts.length || said ? `${parts.length} parts are left` : null;
  if (![...parts].every((part) => chart.contains(part))) return "two answers";
  const all = (selector: string) => [
    ...chart.querySelectorAll<SVGElement>(selector),
  ];
  return {
    at,
    said,
    box: all(".scrub").map((box) => box.outerHTML),
    hair: all(".hair").map((hair) => hair.getAttribute("d")),
    rings: all(".ring")
      .map((ring) =>
        ["cx", "cy", "r", "data-role"]
          .map((name) => ring.getAttribute(name))
          .join(" "),
      )
      .toSorted(),
    own: all(":is(.bar, .point)[data-own]").length,
    under: all("[data-under]").map((text) => text.textContent),
  };
}

/** Runs in a page: the place of each row in the window, from the drawing. */
function placesOf(at: number): Point[] {
  const chart = document.querySelectorAll<HTMLElement>(".chart")[at]!;
  chart.scrollIntoView({ block: "center", behavior: "instant" });
  const middles = (selector: string) =>
    [...chart.querySelectorAll(selector)].map((mark) => {
      const { left, right, top, bottom } = mark.getBoundingClientRect();
      return { x: (left + right) / 2, y: (top + bottom) / 2 };
    });
  const { top, height } = chart.querySelector("svg")!.getBoundingClientRect();
  return middles(
    chart.querySelector(".bar") ? ".bar" : '.point[data-role="comparison"]',
  ).map(({ x, y }) => ({
    x,
    y: chart.querySelector(".hbars, [data-mark='row']") ? y : top + height / 3,
  }));
}
/** A place that is in no chart. */
const OUTSIDE = { x: 1, y: 4 };

/** Two pages that get the same input, and that must show the same answer. */
async function pairOf(options: object = {}) {
  const { kit, app, close } = await openBoth(options);
  /** Does the same on both pages, and returns the answer that they share. */
  const both = async (what: string, act: (page: Page) => Promise<unknown>) => {
    await act(kit);
    await act(app);
    const answer = await app.evaluate(answerOf);
    expect(answer, what).toEqual(await kit.evaluate(answerOf));
    return answer;
  };
  /** The places of the rows of a chart, which both pages now show. */
  const show = async (at: number) => {
    const places = await app.evaluate(placesOf, at);
    // A row with no bar has its place in the app only.
    await kit.evaluate(placesOf, at);
    return places;
  };
  return { kit, app, close, both, show };
}
const saidIn = (answer: unknown) => (answer as { said: string } | null)?.said;

for (const width of [390, 1360])
  test(`each row has the answer of the kit, ${width} px`, async () => {
    const { both, show, close } = await pairOf({ width });
    for (const at of [LINE, COLUMNS, RANKED]) {
      const places = await show(at);
      expect(places.length).toBeGreaterThan(2);
      for (const [i, { x, y }] of places.entries()) {
        const peek = await both(`chart ${at}, row ${i}, mouse`, (page) =>
          page.mouse.move(x, y),
        );
        expect(peek).toMatchObject({ at, said: "" });
      }
      await both("the mouse leaves", (page) =>
        page.mouse.move(OUTSIDE.x, OUTSIDE.y),
      );
      const focus = (page: Page) => page.locator(".chart-plot").nth(at).focus();
      expect(await both("a focus shows nothing", focus)).toBeNull();
      const [on, back] =
        at === RANKED ? ["ArrowDown", "ArrowUp"] : ["ArrowRight", "ArrowLeft"];
      // One more than the rows, in both directions.
      const keys = [
        ...Array<string>(15).fill(on!),
        ...Array<string>(15).fill(back!),
        ...["End", "Home", "Escape", back!, "Escape"],
      ];
      for (const [i, key] of keys.entries())
        await both(`chart ${at}, ${key}, ${i}`, (page) =>
          page.keyboard.press(key),
        );
    }
    await close();
  });

for (const width of [390, 1360])
  for (const theme of ["light", "dark"] as Theme[])
    test(`an answer has the picture of the kit, ${width} px, ${theme}`, async () => {
      const { kit, app, close } = await openBoth({ width, theme });
      for (const [at, keys] of [
        [LINE, ["Home", "ArrowRight"]],
        [LINE, ["Home", "ArrowRight", "ArrowRight"]],
        [COLUMNS, ["End"]],
      ] as const) {
        const pictures = [];
        for (const page of [kit, app]) {
          const plot = page.locator(".chart-plot").nth(at);
          await plot.focus();
          for (const key of keys) await page.keyboard.press(key);
          expect(await page.evaluate(answerOf)).toMatchObject({ at });
          // The ring of the focus is the same too. A picture of a page that is
          // higher than its window can take the answer away.
          pictures.push(await page.screenshot());
        }
        const name = `answer-${at}-${keys.length}-${width}-${theme}`;
        keep(`${name}-kit`, pictures[0]!);
        keep(`${name}-app`, pictures[1]!);
        expect(pictures[1]!.equals(pictures[0]!), `${name} differs`).toBe(true);
      }
      await close();
    });

test("a click holds, and four things release", async () => {
  const { both, show, close } = await pairOf({ width: 1360 });
  const places = await show(COLUMNS);
  const move = (i: number) => (page: Page) =>
    page.mouse.move(places[i]!.x, places[i]!.y);
  const click = (i: number) => (page: Page) =>
    page.mouse.click(places[i]!.x, places[i]!.y);
  const held = await both("a click", click(2));
  expect(saidIn(held)).toMatch(/^3 Dec · Requests for a place .* [\d,]+$/);
  expect(await both("another row", move(5))).toEqual(held);
  expect(await both("outside", (page) => page.mouse.move(1, 4))).toEqual(held);
  expect(await both("another click", click(5))).not.toEqual(held);
  expect(await both("the held row", click(5))).toBeNull();

  await both("a click", click(2));
  expect(await both("outside", (page) => page.mouse.click(1, 4))).toBeNull();
  await both("a click", click(2));
  const escape = (page: Page) => page.keyboard.press("Escape");
  expect(await both("Escape", escape)).toBeNull();

  // An answer of the keys leaves with the focus, and one of a click stays.
  await both("a key", (page) => page.keyboard.press("ArrowRight"));
  const blur = (page: Page) =>
    page.evaluate(() => (document.activeElement as HTMLElement).blur());
  expect(await both("the focus leaves", blur)).toBeNull();
  await both("a click", click(2));
  expect(await both("the focus leaves", blur)).toEqual(held);

  // A drag of the mouse goes on past the edge of the plot.
  await both("a press", move(1));
  await both("a press", (page) => page.mouse.down());
  await both("a drag", move(4));
  await both("a drag", (page) => page.mouse.move(1355, 300, { steps: 3 }));
  expect(saidIn(await both("the lift", (page) => page.mouse.up()))).toMatch(
    /^14 Dec/,
  );
  await close();
});

test("the page has one answer at a time", async () => {
  const { both, show, close } = await pairOf({ width: 1360 });
  const [, first] = await show(COLUMNS);
  await both("a click", (page) => page.mouse.click(first!.x, first!.y));
  const focus = (page: Page) => page.locator(".chart-plot").nth(LINE).focus();
  await both("the focus goes to another chart", focus);
  const answer = await both("a key", (page) => page.keyboard.press("Home"));
  expect(answer).toMatchObject({ at: LINE });
  await both("Escape", (page) => page.keyboard.press("Escape"));
  await close();
});

const ITEMS = unitItems(1367);
/** The square that the tests hold, and the ids that it names, in their order. */
const AT = 700;
const { id: OWN } = ITEMS[AT]!;
const NAMES = linksOf(ITEMS, AT, 3)
  .toSorted((a, b) => a - b)
  .map((i) => ITEMS[i]!.id);

/** Runs in a page: what the chart and the unit plot after it show. A part that
 * holds has words for a screen reader, and no other part has. */
function turnsOf() {
  const units = document.querySelector('.chart[data-type="units"]')!;
  const says = (all: Iterable<Element>) =>
    [...all].some((status) => status.textContent);
  const stateOf = (isShown: boolean, isHeld: boolean, speaks: boolean) =>
    isHeld !== speaks
      ? "words of another state"
      : isHeld
        ? "hold"
        : isShown
          ? "peek"
          : "rest";
  const spoken = says(document.querySelectorAll("body > .chart-status"));
  const isScrub = document.querySelector("[data-scrub]") !== null;
  return {
    chart: stateOf(isScrub, isScrub && spoken, spoken),
    square: stateOf(
      units.querySelector(".chart-front")!.childElementCount > 0,
      units.querySelector(".unit-clear") !== null,
      says(units.querySelectorAll(".chart-status")),
    ),
    id: units.querySelector(".unit-answer code")?.textContent ?? "",
    lines: units.querySelectorAll(".chart-lines:not([data-off]) > path").length,
  };
}
const REST = { chart: "rest", square: "rest", id: "", lines: 0 };
const COLUMN = { ...REST, chart: "hold" };
const SQUARE = { ...REST, square: "hold", id: OWN, lines: 3 };

/** One chart and a unit plot, in a window that has room for the two. */
async function sharedPage(width: number) {
  const kit = await openPage(
    pageOf(KIT.css + APP, answersMarkup([CHARTS[COLUMNS]!]), KIT.js),
    { width },
  );
  const [named] = await kit.evaluate(nameMarks);
  await kit.context().close();
  const page = await openPage(pageOf(LIVE.css + APP, "", LIVE.js), { width });
  await page.setViewportSize({ width, height: 2000 });
  const given: Parameters<Live["answers"]> = [
    [{ ...CHARTS[COLUMNS]!, ...named! }],
    undefined,
    { count: ITEMS.length, links: [[OWN, NAMES]] },
  ];
  await page.evaluate((all) => live.answers(...all), given);
  const columns = await page.evaluate(placesOf, 0);
  const box = await page.evaluate(() => {
    const units = document.querySelector('.chart[data-type="units"]')!;
    const { left, top } = units
      .querySelector(".chart-svg")!
      .getBoundingClientRect();
    const most = getComputedStyle(units).getPropertyValue("--unit-height");
    return { left, top, width: units.clientWidth, most: parseFloat(most) };
  });
  const { pitch, rows } = unitGrid(ITEMS.length, box.width, box.most);
  const squareAt = (i: number): Point => ({
    x: box.left + (Math.floor(i / rows) + 0.5) * pitch,
    y: box.top + ((i % rows) + 0.5) * pitch,
  });
  const turns = async (what: string, expected: object) =>
    expect(await page.evaluate(turnsOf), what).toEqual(expected);
  const plots = page.locator(".chart-plot");
  return {
    page,
    columns,
    squareAt,
    turns,
    chart: plots.first(),
    units: plots.last(),
  };
}

/** The place of a plot in the page of `sharedPage`. */
const [CHART, UNITS] = [0, 1];
interface Step extends Point {
  type: string;
  at: number;
  mouse?: boolean;
  key?: string;
}
/** Gives the plots of a page these events in one task, so React draws nothing
 * between them. */
const atOnce = (page: Page, ...steps: Step[]) =>
  page.evaluate(async (all) => {
    const plots = document.querySelectorAll<HTMLElement>(".chart-plot");
    for (const { type, at, x, y, mouse, key } of all) {
      const plot = plots[at]!;
      // The browser does not know this finger, so it cannot give it to the plot.
      plot.setPointerCapture = () => {};
      plot.dispatchEvent(
        key
          ? new KeyboardEvent(type, { key, bubbles: true, cancelable: true })
          : new PointerEvent(type, {
              ...{ bubbles: true, cancelable: true, clientX: x, clientY: y },
              ...{ pointerId: 7, isPrimary: true },
              pointerType: mouse ? "mouse" : "touch",
            }),
      );
    }
    for (let i = 0; i < 2; i += 1) await new Promise(requestAnimationFrame);
  }, steps);
/** A finger that lands on a plot and goes from place to place. */
const slide = (at: number, from: Point, ...to: Point[]): Step[] => [
  { type: "pointerdown", at, ...from },
  ...to.map((place) => ({ type: "pointermove", at, ...place })),
];

test("a chart and a unit plot share one answer: a mouse", async () => {
  const { page, columns, squareAt, turns } = await sharedPage(1360);
  const [, column] = columns;
  const square = squareAt(AT);
  const move = ({ x, y }: Point) => page.mouse.move(x, y);
  const click = ({ x, y }: Point) => page.mouse.click(x, y);
  await move(column!);
  await turns("a peek at a column", { ...COLUMN, chart: "peek" });
  await move(square);
  await turns("a peek at a square", { ...SQUARE, square: "peek" });
  await move(column!);
  await turns("back to the column", { ...COLUMN, chart: "peek" });

  await click(column!);
  await move(square);
  await turns("a held column, and no peek at a square", COLUMN);
  await click(square);
  await turns("a click on the square", SQUARE);
  await move(column!);
  await turns("a held square, and no peek at a column", SQUARE);
  await page.locator(".unit-links button").first().click();
  await turns("a button of the row", { ...SQUARE, id: NAMES[0], lines: 1 });
  await click(column!);
  await turns("a click on the column", COLUMN);
  expect(await page.evaluate(() => live.holds)).toEqual([
    OWN,
    NAMES[0],
    undefined,
  ]);
  await page.keyboard.press("Escape");
  await turns("Escape", REST);
  await page.context().close();
});

test("a chart and a unit plot share one answer: the keys", async () => {
  const { page, columns, squareAt, turns, chart, units } =
    await sharedPage(1360);
  const [, column] = columns;
  const square = squareAt(AT);
  // The hold of a pointer stays when the focus goes, so only the key ends it.
  await page.mouse.click(column!.x, column!.y);
  await units.focus();
  await turns("the focus on the unit plot", COLUMN);
  await page.keyboard.press("Home");
  const first = { ...REST, square: "hold", id: ITEMS[0]!.id };
  await turns("a key on the unit plot", first);
  await page.keyboard.press("ArrowDown");
  await turns("the next square", { ...first, id: ITEMS[1]!.id });

  await page.mouse.click(square.x, square.y);
  await turns("a click on a square", SQUARE);
  await chart.focus();
  await turns("the focus on the chart", SQUARE);
  await page.keyboard.press("ArrowRight");
  await turns("a key on the chart", COLUMN);
  await page.mouse.move(square.x + 1, square.y);
  await turns("no peek at a square", COLUMN);
  await units.focus();
  await turns("the focus leaves the chart", REST);

  await page.mouse.click(column!.x, column!.y);
  await units.focus();
  await turns("the focus on the unit plot", COLUMN);
  await page.keyboard.press("Escape");
  await turns("Escape on the unit plot", REST);
  await page.context().close();
});

test("a chart and a unit plot share one answer: a finger", async () => {
  const { page, columns, squareAt, turns } = await sharedPage(390);
  const square = squareAt(AT);
  const across = columns.slice(1, 4).map(({ x, y }, i) => ({ x, y: y + i }));
  await finger(page, across[0]!, null);
  await turns("a tap on a column", COLUMN);
  await finger(page, square, null);
  await turns("a tap on a square", SQUARE);
  await finger(page, ...across, "cancel");
  await turns("the browser takes a drag on the chart", SQUARE);
  await finger(page, ...across, null);
  await turns("a drag on the chart", COLUMN);
  const drag = [40, 20, 0].map((far) => ({ x: square.x - far, y: square.y }));
  await finger(page, ...drag, null);
  await turns("a drag on the unit plot", SQUARE);

  // The lift of a drag to another square would hold that one.
  const away = [0, 20, 40].map((far) => ({ x: square.x - far, y: square.y }));
  await finger(page, ...away, "cancel");
  await turns("the browser takes a drag from the held square", SQUARE);
  await finger(page, across[0]!, null);
  await turns("a tap on a column", COLUMN);
  await finger(page, ...away, "cancel");
  await turns("the browser takes a drag on the unit plot", COLUMN);
  await page.keyboard.press("Escape");
  await finger(page, ...away, "cancel");
  await turns("a drag with no answer before it", REST);
  await page.context().close();
});

test("a cancel gives the answer back before React shows the drag", async () => {
  const { page, columns, squareAt, turns } = await sharedPage(390);
  const square = squareAt(AT);
  const [, column, next] = columns;
  const across = slide(CHART, column!, next!);
  const away = slide(UNITS, square, { x: square.x - 40, y: square.y });
  const cancel = (at: number): Step => ({
    type: "pointercancel",
    at,
    x: 0,
    y: 0,
  });
  const move = ({ x, y }: Point) => page.mouse.move(x, y);

  await finger(page, square, null);
  await turns("a tap on a square", SQUARE);
  await atOnce(page, ...across, cancel(CHART));
  await turns("a drag on the chart", SQUARE);
  await move(column!);
  await turns("the square still holds, so no column peeks", SQUARE);
  await atOnce(page, ...away, cancel(UNITS));
  await turns("a drag on the unit plot", SQUARE);
  await move(next!);
  await turns("the square still holds", SQUARE);

  await finger(page, column!, null);
  await turns("a tap on a column", COLUMN);
  await atOnce(page, ...away, cancel(UNITS));
  await turns("a drag on the unit plot, with a held column", COLUMN);
  // Escape ends a drag, and nothing comes back.
  await atOnce(page, ...away);
  await turns("a drag peeks", {
    ...{ chart: "rest", square: "peek", lines: 0 },
    id: expect.any(String),
  });
  await page.keyboard.press("Escape");
  await turns("Escape", REST);
  await atOnce(page, away[1]!, { type: "pointerup", at: UNITS, ...square });
  await turns("the rest of the drag", REST);
  await page.context().close();
});

test("a late peek takes no hold", async () => {
  const { page, columns, squareAt, turns } = await sharedPage(1360);
  await atOnce(
    page,
    { type: "pointermove", at: UNITS, mouse: true, ...squareAt(AT) },
    { type: "keydown", at: CHART, key: "Home", ...columns[0]! },
  );
  await turns("a key on the chart after a move on the unit plot", COLUMN);
  await page.context().close();
});

test("a plot gets the name of a new claim", async () => {
  const { page, chart } = await sharedPage(390);
  expect(await chart.getAttribute("aria-label")).toBe(CHARTS[COLUMNS]!.claim);
  // The test page would draw the marks again too, so only the text changes here.
  await page.evaluate(() => {
    document.querySelector(".claim")!.textContent =
      "The requests came on two days";
  });
  expect(await chart.getAttribute("aria-label")).toBe(
    "The requests came on two days",
  );
  await page.context().close();
});

test("a finger taps, drags and scrolls", async () => {
  const { both, show, app, close } = await pairOf();
  const [first, second, , fourth] = await show(LINE);
  const move =
    (...places: (Point | null)[]) =>
    (page: Page) =>
      finger(page, ...places);
  const tap = move(second!, null);
  expect(saidIn(await both("a tap", tap))).toBe(
    "2 Dec · Now 1931 · A year ago 1914",
  );
  expect(await both("a tap on the row", tap)).toBeNull();
  const drag = [first!, second!, fourth!].map(({ x, y }, i) => ({
    x,
    y: y + 4 * i,
  }));
  const held = await both("a drag", move(...drag, null));
  expect(saidIn(held)).toMatch(/^4 Dec/);
  expect(await both("outside", move(OUTSIDE, null))).toBeNull();

  // A finger that goes up scrolls the page, and the held answer stays.
  await both("a tap", tap);
  const before = await app.evaluate(() => scrollY);
  const { x, y } = second!;
  const ways = [0, 20, 40, 60, 80].map((way) => ({ x, y: y - way }));
  expect(await both("a scroll", move(...ways, null))).not.toBeNull();
  expect(await app.evaluate(() => scrollY)).toBeGreaterThan(before);
  await close();
});

test("a plot has the name of its claim and one stop of the Tab key", async () => {
  const { kit, app, close } = await openBoth();
  const stops = (page: Page) =>
    page.evaluate(() =>
      [...document.querySelectorAll(".chart-plot")].map((plot) =>
        ["tabindex", "role", "aria-label"].map((name) =>
          plot.getAttribute(name),
        ),
      ),
    );
  expect(await stops(app)).toEqual(await stops(kit));
  expect(await stops(app)).toEqual(
    CHARTS.map(({ claim }) => ["0", "group", claim]),
  );
  const style = () => document.querySelectorAll("main [style]").length;
  await app.locator(".chart-plot").first().focus();
  await app.keyboard.press("End");
  expect(await app.evaluate(style)).toBe(0);
  await close();
});

/** Shows the charts of an app again, with a change of the first one. */
const change = (page: Page, from: string, to: string) =>
  page.evaluate(
    ([before, after]) => {
      const plots = [...document.querySelectorAll<HTMLElement>(".chart-plot")];
      const claims = [...document.querySelectorAll(".claim")];
      // The answer is no part of the markup of the app.
      const bare = plots.map((plot) => {
        const own = plot.firstElementChild!.cloneNode(true) as HTMLElement;
        for (const part of own.querySelectorAll(".hair, .ring, .scrub"))
          part.remove();
        for (const part of own.querySelectorAll("[data-own], [data-under]"))
          for (const name of ["data-own", "data-under"])
            part.removeAttribute(name);
        return own.innerHTML;
      });
      live.answers(
        bare.map((html, i) => ({
          claim: claims[i]!.textContent!,
          html: i ? html : html.replaceAll(before, after),
        })),
      );
    },
    [from, to] as const,
  );

test("a held answer stays at its row in new data, and leaves with it", async () => {
  const { app, close } = await openBoth();
  const words = async () => saidIn(await app.evaluate(answerOf));
  await app.locator(".chart-plot").first().focus();
  await app.keyboard.press("Home");
  expect(await words()).toBe("1 Dec · Now 2,012 · A year ago 1840");
  await change(app, "2,012", "2,013");
  expect(await words()).toBe("1 Dec · Now 2,013 · A year ago 1840");
  await change(app, "<th>1 Dec</th>", "<th>30 Nov</th>");
  expect(await app.evaluate(answerOf)).toBeNull();
  await close();
});

test("paper and a chart that leaves take the answer away", async () => {
  const { app, close } = await openBoth();
  const hold = async () => {
    await app.locator(".chart-plot").first().focus();
    await app.keyboard.press("End");
    expect(await app.evaluate(answerOf)).not.toBeNull();
  };
  await hold();
  await app.evaluate(() => dispatchEvent(new Event("beforeprint")));
  expect(await app.evaluate(answerOf)).toBeNull();
  await hold();
  await app.evaluate(() => live.clear());
  // The last chart takes the live region with it.
  expect(await app.locator(".chart-status, .scrub").count()).toBe(0);
  await close();
});

test("a press during the draw ends it, and then the chart answers", async () => {
  const { app, close } = await openBoth({ motion: true }, "plotted");
  const moving = () => app.evaluate(() => document.getAnimations().length);
  const presses = {
    click: ({ x, y }: Point) => app.mouse.click(x, y),
    tap: (place: Point) => finger(app, place, null),
    key: async () => {
      await app.locator(".chart-plot").nth(COLUMNS).focus();
      await app.keyboard.press("Home");
    },
  };
  for (const [at, press] of [
    [LINE, presses.click],
    [COLUMNS, presses.key],
    [RANKED, presses.tap],
  ] as const) {
    const [, place] = await app.evaluate(placesOf, at);
    // The draw would end by itself, so it stands still.
    await app.waitForFunction(() =>
      document.getAnimations().some((each) => each.playState === "running"),
    );
    await app.evaluate(() => {
      for (const each of document.getAnimations()) each.playbackRate = 0.001;
    });
    const before = await moving();
    await press(place!);
    expect(await moving()).toBeLessThan(before);
    expect(await app.evaluate(answerOf)).toMatchObject({ at });
  }
  await close();
});
