// The draw of an SVG chart that an app draws: the strokes and the times of a
// kit chart (strokes.ts), for marks that the app names with `data-mark`.
import type { RefCallback } from "react";
import { useDraw } from "./draw.ts";
import {
  BARS,
  LINE,
  LONGEST,
  MOST,
  type Pace,
  PEN,
  pen,
  penAt,
  POINT,
  type Stroke,
  type Strokes,
} from "./strokes.ts";

const all = <E extends SVGGraphicsElement>(part: Element, name: string) => [
  ...part.querySelectorAll<E>(`[data-mark="${name}"]`),
];

interface Spot {
  x: number;
  y: number;
}
/** A place of a mark in its drawing. A mark that waits is small, so its own
 * transform does not count. */
const spotOf = (mark: SVGGraphicsElement, { x, y }: Spot): Spot =>
  new DOMPoint(x, y).matrixTransform(
    (mark.parentNode as SVGGraphicsElement).getCTM?.() ?? undefined,
  );
const middleOf = (mark: SVGGraphicsElement) => {
  const { x, y, width, height } = mark.getBBox();
  return spotOf(mark, { x: x + width / 2, y: y + height / 2 });
};
/** The place in a list with the least distance. */
function nearest<T>(list: readonly T[], farOf: (each: T) => number) {
  const far = list.map(farOf);
  return far.indexOf(Math.min(...far));
}

const fade = (mark: Element, time: number, delay: number): Stroke => ({
  mark,
  frames: { opacity: [0, 1] },
  time,
  delay,
});

/** Columns grow one after the other, from the left, and so do rows, from the
 * top. Marks at one place are one row. A value is there when its mark is. */
function grown(
  marks: SVGGraphicsElement[],
  values: SVGGraphicsElement[],
  form: "bars" | "hbars",
  { fast, out }: Pace,
): Stroke[] {
  const { step, time } = BARS[form];
  const isDown = form === "hbars";
  // Rows can stand in drawings of their own, and then each is at one place.
  const isOne = new Set(marks.map((mark) => mark.ownerSVGElement)).size === 1;
  const placeOf = (mark: SVGGraphicsElement) => {
    const { x, y } = middleOf(mark);
    return isDown ? y : x;
  };
  const at = marks.map((mark, i) => (isOne ? placeOf(mark) : i));
  const places = [...new Set(at.map(Math.round))].sort((a, b) => a - b);
  const pace = Math.min(
    step,
    (LONGEST - time) / Math.max(1, places.length - 1),
  );
  const delayOf = (place: number) =>
    pace * nearest(places, (each) => Math.abs(each - place));
  return [
    ...marks.map((mark, i) => ({
      mark,
      frames: {
        transform: isDown
          ? ["scaleX(0)", "scaleX(1)"]
          : ["scaleY(0)", "scaleY(1)"],
      },
      time,
      delay: delayOf(at[i]!),
      easing: out,
    })),
    ...values.map((value) =>
      fade(value, fast, delayOf(isOne ? placeOf(value) : 0) + time - fast),
    ),
  ];
}

/** The part of the pen that goes from one share of its way to another. */
function penFrom(from: number, to: number) {
  const [start, end] = [penAt(from), penAt(to)];
  const stops = Array.from({ length: 11 }, (_, i) => {
    const way = pen((start + ((end - start) * i) / 10) / LINE);
    return Math.max(0, Math.min(1, (way - from) / (to - from))).toFixed(4);
  });
  return { start, end, easing: `linear(${stops.join()})` };
}

/** The parts of one line, with the way of the pen before each. */
interface Way {
  parts: { mark: SVGGeometryElement; before: number; length: number }[];
  end: Spot;
  length: number;
}
/** The lines of a chart. A part that starts where the last one ended, or after
 * it, goes on with the same line: a gap, or a stretch with another look. */
function waysOf(marks: SVGGeometryElement[]): Way[] {
  const ways: Way[] = [];
  for (const mark of marks) {
    const length = mark.getTotalLength();
    if (!length) continue;
    const [start, end] = [0, length].map((at) =>
      spotOf(mark, mark.getPointAtLength(at)),
    ) as [Spot, Spot];
    let way = ways.at(-1);
    if (!way || start.x < way.end.x - 0.5)
      ways.push((way = { parts: [], end: start, length: 0 }));
    // Over a gap the pen goes straight.
    const before =
      way.length + Math.hypot(start.x - way.end.x, start.y - way.end.y);
    way.parts.push({ mark, before, length });
    Object.assign(way, { end, length: before + length });
  }
  return ways;
}
/** Where a line is at `x`, and the share of its way there. */
function lineAt({ parts, length }: Way, x: number) {
  const part =
    parts.find(
      ({ mark, length: own }) =>
        spotOf(mark, mark.getPointAtLength(own)).x >= x - 0.5,
    ) ?? parts.at(-1)!;
  let [low, high] = [0, part.length];
  for (let i = 0; i < 14; i += 1) {
    const middle = (low + high) / 2;
    if (spotOf(part.mark, part.mark.getPointAtLength(middle)).x < x)
      low = middle;
    else high = middle;
  }
  const { y } = spotOf(part.mark, part.mark.getPointAtLength(high));
  return { y, share: (part.before + high) / length };
}

/** The pen draws each line, and a point and a value come when it is there. */
function drawn(
  marks: SVGGeometryElement[],
  points: SVGGraphicsElement[],
  values: SVGGraphicsElement[],
  { fast, out }: Pace,
): Stroke[] {
  const ways = waysOf(marks);
  /** When the pen of the nearest line is over or under a mark. */
  const delayOf = (mark: SVGGraphicsElement) => {
    const { x, y } = middleOf(mark);
    const there = ways.map((way) => lineAt(way, x));
    const i = nearest(there, (each) => Math.abs(each.y - y));
    return there[i] ? penAt(there[i].share) : 0;
  };
  return [
    ...ways.flatMap(({ parts, length: whole }) =>
      parts.map(({ mark, before, length }): Stroke => {
        const { start, end, easing } = penFrom(
          before / whole,
          (before + length) / whole,
        );
        const dash = `${length}px ${length + 20}px`;
        return {
          mark,
          frames: {
            strokeDasharray: [dash, dash],
            strokeDashoffset: [`${length + 5}px`, "0px"],
          },
          time: end - start,
          delay: start,
          easing: parts.length > 1 ? easing : PEN,
        };
      }),
    ),
    ...points.map((mark) => ({
      mark,
      frames: { transform: ["scale(0)", "none"] },
      time: POINT,
      delay: delayOf(mark),
      easing: out,
    })),
    ...values.map((value) => fade(value, fast, delayOf(value))),
  ];
}

/** The strokes for the marks that a chart has now. */
export const markStrokes: Strokes = (part, pace) => {
  const values = all(part, "value");
  const columns = all(part, "column");
  const rows = all(part, "row");
  const lines = all<SVGGeometryElement>(part, "line");
  const points = all(part, "point");
  const strokes = columns.length
    ? grown(columns, values, "bars", pace)
    : rows.length
      ? grown(rows, values, "hbars", pace)
      : drawn(lines, points, values, pace);
  if (strokes.length <= MOST) return strokes;
  // One clip shows many marks.
  return [...new Set(strokes.map(({ mark }) => mark.parentElement!))].map(
    (mark) => ({
      mark,
      frames: {
        clipPath: ["inset(-12px 100% -12px -12px)", "inset(-12px)"],
      },
      time: LINE,
      easing: PEN,
    }),
  );
};

/**
 * Draws an SVG chart of the app once, with the times of the kit, when it comes
 * into view. Give the ref that it returns to an element around the chart, and
 * give each mark `data-mark`: "column", "row", "line", "point" or "value".
 */
export const useMarks = <E extends HTMLElement>(): RefCallback<E> =>
  useDraw<E>(markStrokes);
