// The arithmetic of a unit plot: kit/README.md, "Unit plot". A square has no
// element, so its place and the item under a pointer are numbers.
import { type Strokes, wipe } from "./strokes.ts";

/** The largest and the smallest pitch, in px. The pitch is the side of a square
 * and its gap of 1 px. */
const PITCH = { most: 11, least: 7 };
/** The room of the ring at the two ends of a grid that scrolls, in px. */
export const RING = 5;

export interface Grid {
  pitch: number;
  /** The squares of a full column. */
  rows: number;
  columns: number;
  /** The columns that show whole. In a whole grid these are all of them. */
  view: number;
  scrolls: boolean;
}

/** The grid of a list in a plot that is `width` px wide and `most` px high at
 * most: whole at the largest pitch that fits, or else one that scrolls. */
export function gridOf(count: number, width: number, most: number): Grid {
  const columnsOf = (rows: number) => Math.ceil(count / rows);
  for (let pitch = PITCH.most; pitch >= PITCH.least; pitch -= 1) {
    const rows = Math.ceil(count / Math.max(1, Math.floor(width / pitch)));
    if (rows * pitch - 1 > most) continue;
    const columns = columnsOf(rows);
    return { pitch, rows, columns, view: columns, scrolls: false };
  }
  const pitch = PITCH.least;
  const rows = Math.max(1, Math.floor((most + 1) / pitch));
  // The ring of a square at an edge needs 4 px more than the columns.
  const view = Math.max(1, Math.floor((width - RING + 1) / pitch));
  return { pitch, rows, columns: columnsOf(rows), view, scrolls: true };
}

/** The path of the square of an item. `from` moves its corner, in px, and
 * `side` is the length of its line. */
export function squareOf(
  { pitch, rows }: Grid,
  i: number,
  from = 0.5,
  side = pitch - 2,
) {
  const x = Math.floor(i / rows) * pitch + from;
  const y = (i % rows) * pitch + from;
  return `M${x} ${y}h${side}v${side}h${-side}z`;
}

/** One path for each state, of all the items or of those in `places`. */
export function pathsOf<S extends string>(
  grid: Grid,
  items: readonly { state: S }[],
  places: Iterable<number> = items.keys(),
) {
  const paths = new Map<S, string[]>();
  for (const i of places) {
    const { state } = items[i]!;
    const path = paths.get(state) ?? [];
    if (!path.length) paths.set(state, path);
    path.push(squareOf(grid, i));
  }
  return new Map([...paths].map(([state, path]) => [state, path.join("")]));
}

/** The ids that each item names. */
export type Links = ReadonlyMap<string, readonly string[]>;

/** The most lines that a plot draws from one item. */
const LINES = 12;

/** The items that an item is linked with, in either direction: how many, and the
 * places of the nearest ones in the order of the list. `places` has the place of
 * each id, so an id that is not in the list has none. */
export function linkedTo(
  places: ReadonlyMap<string, number>,
  links: Links | undefined,
  id: string,
) {
  const linked = new Set<number>();
  const add = (other: string) => {
    const i = places.get(other);
    if (i !== undefined && other !== id) linked.add(i);
  };
  links?.get(id)?.forEach(add);
  links?.forEach((names, from) => names.includes(id) && add(from));
  const at = places.get(id) ?? 0;
  const near = [...linked]
    .sort((a, b) => Math.abs(a - at) - Math.abs(b - at) || a - b)
    .slice(0, LINES)
    .sort((a, b) => a - b);
  return { count: linked.size, near };
}

/** The line between the middles of two squares. */
export function lineOf({ pitch, rows }: Grid, from: number, to: number) {
  const middle = (i: number) =>
    [Math.floor(i / rows), i % rows]
      .map((step) => step * pitch + (pitch - 1) / 2)
      .join(" ");
  return `M${middle(from)}L${middle(to)}`;
}

const within = (value: number, most: number) =>
  Math.max(0, Math.min(most, Math.floor(value)));

/** The item at a place of the drawing, in px, or the nearest one. */
export function itemAt(
  { pitch, rows, columns }: Grid,
  count: number,
  x: number,
  y: number,
) {
  const last = count - 1;
  const end = columns - 1;
  const row = within(y / pitch, rows - 1);
  const i = within(x / pitch, end) * rows + row;
  if (i <= last) return i;
  if (!end) return last;
  // Under a short last column: its last square, or the one in the full column
  // before it.
  const farFrom = (column: number, down: number) =>
    Math.hypot(
      Math.max(0, x - (column + 1) * pitch + 1),
      Math.max(0, y - (down + 1) * pitch + 1),
    );
  return farFrom(end - 1, row) < farFrom(end, last % rows) ? i - rows : last;
}

/** The item that a key goes to from item `at`, or from none. Nothing for a key
 * that the plot does not have. */
export function stepOf(
  { rows }: Grid,
  count: number,
  key: string,
  at: number | undefined,
) {
  const last = count - 1;
  if (key === "Home") return 0;
  if (key === "End") return last;
  const by = { ArrowRight: rows, ArrowLeft: -rows, ArrowDown: 1, ArrowUp: -1 }[
    key
  ];
  if (!by) return undefined;
  if (at === undefined) return by > 0 ? 0 : last;
  const to = at + by;
  if (to < 0) return at;
  if (to <= last) return to;
  // From under the short last column, Right goes to the last square.
  return Math.floor(at / rows) < Math.floor(last / rows) ? last : at;
}

/** Where a view that is moved `left` px stands: the first column that shows
 * whole, and the column after the last one. */
export function viewAt({ pitch, columns, view }: Grid, left: number) {
  const from = Math.ceil((left - RING - 1) / pitch);
  return {
    from: Math.max(0, Math.min(columns - view, from)),
    to: Math.min(columns, Math.floor((left + 1) / pitch) + view),
  };
}

/** The width of a view, in px: whole columns, and the ring at one side. */
export const viewWidth = ({ pitch, view }: Grid) => view * pitch + RING - 1;

/** The place of a view that has an item in it with its ring: `left`, or the
 * nearest one. */
export function viewWith(grid: Grid, i: number, left: number) {
  const { pitch, rows } = grid;
  const x = Math.floor(i / rows) * pitch;
  return Math.max(
    x + pitch + 2 * RING - 1 - viewWidth(grid),
    Math.min(x, left),
  );
}

/** The draw: one clip from the oldest square to the newest. In a grid that
 * scrolls it draws the part in view. */
export const unitStrokes: Strokes = (part) => {
  const svg = part.querySelector<SVGSVGElement>(
    '.chart[data-type="units"] .chart-svg',
  );
  const marks = svg?.querySelector(".chart-marks");
  if (!svg || !marks) return [];
  const view = svg.closest(".unit-view");
  const wide = svg.viewBox.baseVal.width;
  const from = view ? view.scrollLeft - RING : 0;
  const to = view ? Math.min(wide, from + view.clientWidth) : wide;
  return [
    wipe(marks, wide, [
      { x: from, way: 0 },
      { x: to, way: 1 },
    ]),
  ];
};
