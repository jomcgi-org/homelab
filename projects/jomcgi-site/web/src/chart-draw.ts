// The draw of an Astryx plot, once, with the strokes and the times of the house
// kit (projects/shared/design-system/kit, "Motion"). useDraw of the React
// package starts it and ends it.
import type { Stroke, Strokes } from "@homelab/design-system-react";

/** The longest draw of a chart, in ms. */
const LONGEST = 1000;
const COLUMN = { time: 420, step: 30 };
const ROW = { time: 480, step: 55 };
const LINE = 700;
const POINT = 160;

const all = <E extends Element = Element>(part: Element, selector: string) => [
  ...part.querySelectorAll<E>(selector),
];
const place = (mark: Element, name: string) =>
  Number(mark.getAttribute(name) ?? 0);
const fade = (mark: Element, time: number, delay: number): Stroke => ({
  mark,
  frames: { opacity: [0, 1] },
  time,
  delay,
});

/** Marks that grow one after the other, each with its words at its end. */
function grown(
  marks: Element[],
  words: Element[],
  axis: "X" | "Y",
  { time, step }: typeof COLUMN,
  { fast, out }: { fast: number; out: string },
): Stroke[] {
  const count = Math.max(marks.length, words.length);
  const pace = Math.min(step, (LONGEST - time) / Math.max(1, count - 1));
  const at = (mark: Element, order: number) =>
    pace * Number(mark.getAttribute("data-index") ?? order);
  return [
    ...marks.map((mark, order) => ({
      mark,
      frames: { transform: [`scale${axis}(0)`, `scale${axis}(1)`] },
      time,
      delay: at(mark, order),
      easing: out,
    })),
    ...words.map((word, order) =>
      fade(word, fast, at(word, order) + time - fast),
    ),
  ];
}

/** The strokes for the marks that a plot has now. */
export const plotStrokes: Strokes = (part, pace) => {
  const words = all(part, ".dashboard-chart-values text");
  const columns = all(part, '[data-mark="column"]');
  if (columns.length) return grown(columns, words, "Y", COLUMN, pace);
  const rows = all(part, '[data-mark="row"]');
  if (rows.length) return grown(rows, [], "X", ROW, pace);

  // The pen goes along the line, and each point comes when the pen is there.
  const points = all(part, '[data-mark="point"]');
  if (!points.length) return [];
  const from = place(points[0]!, "cx");
  const wide = place(points.at(-1)!, "cx") - from || 1;
  const reach = (x: number) => (LINE * (x - from)) / wide;
  const lines = all<SVGPathElement>(part, '[data-mark="line"]').map((mark) => {
    const length = mark.getTotalLength();
    const start = reach(mark.getPointAtLength(0).x);
    const end = reach(mark.getPointAtLength(length).x);
    const dash = `${length}px ${length + 20}px`;
    return {
      mark,
      frames: {
        strokeDasharray: [dash, dash],
        strokeDashoffset: [`${length + 5}px`, "0px"],
      },
      time: end - start,
      delay: start,
      // The pen of the whole line has one speed from its start to its end.
      easing: "linear",
    };
  });
  return [
    ...lines,
    ...points.map((mark) => ({
      mark,
      frames: { transform: ["scale(0)", "none"] },
      time: POINT,
      delay: reach(place(mark, "cx")),
      easing: pace.out,
    })),
    ...words.map((word) => fade(word, pace.fast, reach(place(word, "x")))),
  ];
};
