// The arithmetic of the unit plot. The numbers are those of the table in
// kit/README.md, "Unit plot".
import { expect, test } from "vitest";
import {
  gridOf,
  itemAt,
  lineOf,
  linkedTo,
  pathsOf,
  squareOf,
  stepOf,
  viewAt,
  viewWidth,
  viewWith,
} from "../src/units.ts";

/** The room of the plot in a window of this width, with its height. */
const ROOM = {
  390: { width: 350, most: 260 },
  360: { width: 320, most: 260 },
  1360: { width: 1120, most: 130 },
};
const DENSE = 130;
type Width = keyof typeof ROOM;

test.each([
  [390, false, { pitch: 8, rows: 32, columns: 43, scrolls: false }],
  [360, false, { pitch: 7, rows: 31, columns: 45, scrolls: false }],
  [1360, false, { pitch: 10, rows: 13, columns: 106, scrolls: false }],
  [390, true, { pitch: 7, rows: 18, columns: 76, scrolls: true }],
  [360, true, { pitch: 7, rows: 18, columns: 76, scrolls: true }],
  [1360, true, { pitch: 10, rows: 13, columns: 106, scrolls: false }],
] as [Width, boolean, object][])(
  "1,367 items at %i px, dense %s",
  (window, dense, wanted) => {
    const { width, most } = ROOM[window];
    const bound = dense ? DENSE : most;
    const grid = gridOf(1367, width, bound);
    expect(grid).toMatchObject(wanted);
    // The gap is 1 px, and it does not follow the last row.
    expect(grid.pitch - 1).toBeGreaterThanOrEqual(6);
    expect(grid.rows * grid.pitch - 1).toBeLessThanOrEqual(bound);
    if (!grid.scrolls)
      expect(grid.columns * grid.pitch - 1).toBeLessThanOrEqual(width);
  },
);

test.each([
  [390, 1850, 900],
  [360, 1665, 810],
  [1360, 2880, 2880],
] as [Width, number, number][])(
  "the most items that are whole at %i px",
  (window, whole, dense) => {
    const { width, most } = ROOM[window];
    for (const [count, bound] of [
      [whole, most],
      [dense, DENSE],
    ] as const) {
      expect(gridOf(count, width, bound).scrolls).toBe(false);
      expect(gridOf(count + 1, width, bound).scrolls).toBe(true);
    }
  },
);

test("a dense grid of 1,367 items has 881 or 809 of them in view", () => {
  for (const [window, inView] of [
    [390, 881],
    [360, 809],
  ] as [Width, number][]) {
    const grid = gridOf(1367, ROOM[window].width, DENSE);
    const { from, to } = viewAt(grid, Infinity);
    expect(to).toBe(grid.columns);
    expect(1367 - from * grid.rows).toBe(inView);
    expect(viewWidth(grid)).toBeLessThanOrEqual(ROOM[window].width);
  }
});

test("20,000 items scroll in the same height", () => {
  for (const { width, most } of Object.values(ROOM)) {
    const grid = gridOf(20000, width, most);
    expect(grid).toMatchObject({ pitch: 7, scrolls: true });
    expect(grid.rows).toBe(Math.floor((most + 1) / 7));
    expect(grid.rows * grid.columns).toBeGreaterThanOrEqual(20000);
  }
});

test("a short list, one item and a place with no room have a grid", () => {
  expect(gridOf(3, 350, 260)).toMatchObject({ pitch: 11, rows: 1, columns: 3 });
  expect(gridOf(1, 350, 260)).toMatchObject({ pitch: 11, rows: 1, columns: 1 });
  for (const [width, most] of [
    [0, 0],
    [3, 260],
    [350, 0],
  ] as const) {
    const { rows, columns, view } = gridOf(50, width, most);
    expect(rows * columns).toBeGreaterThanOrEqual(50);
    expect(view).toBeGreaterThan(0);
  }
});

test("each state has one path, with one square for each item", () => {
  const items = Array.from({ length: 1367 }, (_, i) => ({
    state: i % 3 ? "shipped" : "running",
  }));
  const grid = gridOf(items.length, 350, 260);
  const paths = pathsOf(grid, items);
  expect([...paths.keys()]).toEqual(["running", "shipped"]);
  const squares = [...paths.values()].map((path) => path.split("M").length - 1);
  expect(squares).toEqual([456, 911]);
  expect(squareOf(grid, 33)).toBe("M8.5 8.5h6v6h-6z");
});

test("a path of some items has their squares only", () => {
  const items = ["shipped", "running", "shipped", "review"].map((state) => ({
    state,
  }));
  const grid = gridOf(items.length, 350, 260);
  expect([...pathsOf(grid, items, [3, 0, 2])]).toEqual([
    ["review", squareOf(grid, 3)],
    ["shipped", squareOf(grid, 0) + squareOf(grid, 2)],
  ]);
});

test("a link counts for both items, once, and only when both are in the list", () => {
  const places = new Map(["a", "b", "c", "d"].map((id, i) => [id, i]));
  const links = new Map([
    ["a", ["b", "c", "a", "x", "b"]],
    ["b", ["a"]],
    ["x", ["d"]],
  ]);
  const of = (id: string) => linkedTo(places, links, id);
  expect(of("a")).toEqual({ count: 2, near: [1, 2] });
  expect(of("b")).toEqual({ count: 1, near: [0] });
  expect(of("c")).toEqual({ count: 1, near: [0] });
  expect(of("d")).toEqual({ count: 0, near: [] });
  expect(linkedTo(places, undefined, "a")).toEqual({ count: 0, near: [] });
});

test("a plot draws the 12 nearest links, in the order of the list", () => {
  const ids = Array.from({ length: 100 }, (_, i) => `JOB-${i}`);
  const places = new Map(ids.map((id, i) => [id, i]));
  const { count, near } = linkedTo(
    places,
    new Map([["JOB-50", ids.filter((_, i) => i % 2)]]),
    "JOB-50",
  );
  expect(count).toBe(50);
  expect(near).toEqual([39, 41, 43, 45, 47, 49, 51, 53, 55, 57, 59, 61]);
});

test("a line goes from the middle of a square to the middle of another", () => {
  // A square of 7 px at a pitch of 8.
  const grid = gridOf(1367, 350, 260);
  expect(lineOf(grid, 0, 33)).toBe("M3.5 3.5L11.5 11.5");
});

/** The square that is nearest to a place, by the distance to each one. */
function nearest(
  grid: ReturnType<typeof gridOf>,
  count: number,
  x: number,
  y: number,
) {
  const side = grid.pitch - 1;
  const far = Array.from({ length: count }, (_, i) => {
    const left = Math.floor(i / grid.rows) * grid.pitch;
    const top = (i % grid.rows) * grid.pitch;
    return Math.hypot(
      Math.max(left - x, 0, x - left - side),
      Math.max(top - y, 0, y - top - side),
    );
  });
  return { far, least: Math.min(...far) };
}

test.each([
  ["whole", 1367, 350, 260],
  ["whole, wide", 1367, 1120, 130],
  ["whole, with full columns", 32 * 43, 350, 260],
  ["one column", 5, 11, 260],
  ["that scrolls", 1367, 350, 130],
  ["that scrolls, with one item in the last column", 18 * 60 + 1, 350, 130],
] as const)(
  "a place gets its square or the nearest one, in a grid that is %s",
  (_, count, width, most) => {
    const grid = gridOf(count, width, most);
    const { pitch, rows, columns } = grid;
    const at = (x: number, y: number) => itemAt(grid, count, x, y);
    // The middle and the two far corners of each square.
    for (let i = 0; i < count; i += 1) {
      const [x, y] = [Math.floor(i / rows) * pitch, (i % rows) * pitch];
      expect(at(x + pitch / 2, y + pitch / 2)).toBe(i);
      expect(at(x + 0.1, y + 0.1)).toBe(i);
      expect(at(x + pitch - 1.1, y + pitch - 1.1)).toBe(i);
    }
    // Around the grid and in the short last column: no other square is closer
    // by more than the gap.
    const [wide, high] = [columns * pitch, rows * pitch];
    for (let x = -30; x <= wide + 30; x += 3.7)
      for (let y = -30; y <= high + 30; y += 3.7) {
        if (x > 12 && x < wide - 3 * pitch && y > 12 && y < high - 12) continue;
        const { far, least } = nearest(grid, count, x, y);
        expect(far[at(x, y)]! - least, `${x}, ${y}`).toBeLessThanOrEqual(1.5);
      }
  },
);

test("the arrow keys go by one item and by one column", () => {
  // Two full columns of 13, and a last one of 4.
  const grid = { pitch: 10, rows: 13, columns: 3, view: 3, scrolls: false };
  const step = (key: string, at?: number) => stepOf(grid, 30, key, at);
  expect(step("ArrowRight")).toBe(0);
  expect(step("ArrowDown")).toBe(0);
  expect(step("ArrowLeft")).toBe(29);
  expect(step("ArrowUp")).toBe(29);
  expect(step("Home", 20)).toBe(0);
  expect(step("End", 0)).toBe(29);
  expect(step("ArrowRight", 2)).toBe(15);
  expect(step("ArrowLeft", 15)).toBe(2);
  expect(step("ArrowDown", 12)).toBe(13);
  expect(step("ArrowUp", 13)).toBe(12);
  // The ends stay.
  expect(step("ArrowLeft", 2)).toBe(2);
  expect(step("ArrowUp", 0)).toBe(0);
  expect(step("ArrowDown", 29)).toBe(29);
  expect(step("ArrowRight", 28)).toBe(28);
  // From under the short last column to its last square.
  expect(step("ArrowRight", 24)).toBe(29);
  for (const key of ["Enter", "Tab", "a", "PageDown"])
    expect(step(key, 3)).toBeUndefined();
});

test("a view that moves keeps an item with its ring", () => {
  const grid = gridOf(20000, 350, 260);
  const wide = viewWidth(grid);
  for (const [i, left] of [
    [0, 900],
    [19999, 0],
    [5000, 0],
    [5000, 7000],
    [5000, 940],
  ] as const) {
    const to = viewWith(grid, i, left);
    // The drawing starts 5 px after the start of the view.
    const x = 5 + Math.floor(i / grid.rows) * grid.pitch - to;
    expect(x).toBeGreaterThanOrEqual(5);
    expect(x + grid.pitch - 1 + 5).toBeLessThanOrEqual(wide);
  }
  // It does not move for an item that is in view.
  expect(viewWith(grid, 5000, 940)).toBe(940);
});
