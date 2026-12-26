// The draw of a kit chart: the strokes of kit/src/script/plotted.js, read from
// the marks that stand in the page. A test compares the two, so change a time
// or a stroke in the kit first.

/** One animation of a draw. The times are in ms. */
export interface Stroke {
  mark: Element;
  /** Animate `transform`, `opacity`, `clip-path` or a dash. */
  frames: Keyframe[] | PropertyIndexedKeyframes;
  time: number;
  delay?: number;
  easing?: string;
}

/** What the kit gives a stroke. */
export interface Pace {
  /** The time in which a word fades in. */
  fast: number;
  /** The easing of a mark that grows: it slows down to its end. */
  out: string;
  /** The easing of a pen: near constant speed. */
  pen: string;
}

/** Gives the strokes for the marks that `part` has now. */
export type Strokes = (part: HTMLElement, pace: Pace) => Stroke[];

/** The most animations of one draw. */
export const MOST = 100;
/** The draw of one chart ends in this time. */
export const LONGEST = 1000;
/** The time of the pen, from the first point of a line to its last. */
export const LINE = 700;
export const POINT = 160;
const TARGET = 250;
/** The time between two rows, the time of one bar, and how much later the focal
 * column of a pair starts. */
export const BARS = {
  bars: { step: 30, time: 420, lag: 0 },
  paired: { step: 30, time: 420, lag: 50 },
  hbars: { step: 55, time: 480, lag: 0 },
};
/** How far a mark reaches out of its place. */
const CAP = 5;

/** The way of the pen at a share of its time. */
export const pen = (time: number) => time - Math.sin(2 * Math.PI * time) * 0.07;
export const PEN = `linear(${Array.from({ length: 21 }, (_, i) => pen(i / 20).toFixed(4))})`;
/** The time, in ms, at which the pen has a share of its way. */
export function penAt(way: number) {
  let [low, high] = [0, 1];
  for (let i = 0; i < 14; i += 1) {
    const middle = (low + high) / 2;
    if (pen(middle) < way) low = middle;
    else high = middle;
  }
  return high * LINE;
}

const all = (part: Element, selector: string) => [
  ...part.querySelectorAll(selector),
];
const numberOf = (mark: Element, name: string) =>
  Number(mark.getAttribute(name));

const fade = (mark: Element, time: number, delay = 0): Stroke => ({
  mark,
  frames: { opacity: [0, 1] },
  time,
  delay,
});

interface Place {
  x: number;
  /** The share of its way that the pen has there. */
  way: number;
}

/** Shows a mark from the left as the pen gets to each place. The negative sides
 * keep a mark whole that reaches out of the drawing. */
export const wipe = (
  mark: Element,
  wide: number,
  places: Place[],
  time = LINE,
): Stroke => ({
  mark,
  frames: places.map(({ x, way }) => ({
    offset: way,
    clipPath: `inset(-12px ${(wide - x + CAP).toFixed(2)}px -12px -12px) view-box`,
  })),
  time,
  easing: PEN,
});

/** The pen of a line, with the share of its way at each point. Over a gap it
 * goes straight. */
function penOf(line: Element) {
  const path = line.getAttribute("d") ?? "";
  let length = 0;
  const points = [...path.matchAll(/(-?[\d.]+) (-?[\d.]+)/g)].map(
    ([, x, y], i, { [i - 1]: last }) => {
      if (last)
        length += Math.hypot(
          Number(x) - Number(last[1]),
          Number(y) - Number(last[2]),
        );
      return { x: Number(x), y: Number(y), length };
    },
  );
  const places = points.map((point) => ({
    ...point,
    way: point.length / (length || 1),
  }));
  return { line, length, places, gap: /M.*M/.test(path) };
}
type Pen = ReturnType<typeof penOf>;

/** The share of its way at which a pen is at `x`. */
function wayTo({ places }: Pen, x: number) {
  const next = places.findIndex((place) => place.x > x - 0.01);
  const [from, to] = [places[next - 1], places[next]];
  if (!to) return 1;
  if (!from) return 0;
  const part = Math.min(1, (x - from.x) / (to.x - from.x));
  return from.way + part * (to.way - from.way);
}

/** A line, or each line of small multiples. */
function lines(svg: SVGSVGElement, { fast, out }: Pace): Stroke[] {
  const wide = svg.viewBox.baseVal.width;
  const pens = all(svg, ".series-line").map(penOf);
  const circles = all(svg, ".point");
  const panels =
    svg.closest<HTMLElement>(".chart")?.dataset.type === "multiples"
      ? all(svg, ".baseline")
      : undefined;
  const focal = pens.find(({ line }) => line.matches('[data-role="focal"]'));
  /** The pen at a word: the one of its panel, or the one of the focal line. */
  const leadAt = (word: Element) => {
    // A word stands over the axis of its panel.
    const k = panels?.findIndex(
      (axis) =>
        numberOf(word, "x") > numberOf(axis, "x1") - 1 &&
        numberOf(word, "x") < numberOf(axis, "x2") + 1 &&
        numberOf(word, "y") < numberOf(axis, "y1"),
    );
    return (k === undefined ? focal : pens[k]) ?? pens[0];
  };

  const drawn = pens.flatMap(({ line, length, places, gap }) => {
    const dots = places.flatMap(({ x, y, way }) =>
      circles
        .filter(
          (mark) =>
            numberOf(mark, "cx") === x &&
            numberOf(mark, "cy") === y &&
            mark.getAttribute("data-role") === line.getAttribute("data-role"),
        )
        .map((mark) => ({
          mark,
          frames: { transform: ["scale(0)", "none"] },
          time: POINT,
          delay: penAt(way),
          easing: out,
        })),
    );
    if (!length) return dots;
    // A dash starts again after a gap, so a clip shows that line.
    if (gap) return [wipe(line, wide, places), ...dots];
    const dash = `${length}px ${length + 20}px`;
    const frames = {
      strokeDasharray: [dash, dash],
      strokeDashoffset: [`${length + CAP}px`, "0px"],
    };
    return [{ mark: line, frames, time: LINE, easing: PEN }, ...dots];
  });

  // The target runs ahead of the pen, and a word comes when the pen is at it.
  // The name of a panel is its head, and it is there.
  const whole = [
    { x: 0, way: 0 },
    { x: wide, way: 1 },
  ];
  const rest = [
    ...all(svg, ".target").map((line) => wipe(line, wide, whole, TARGET)),
    ...all(svg, ".target-label").map((label) => fade(label, TARGET)),
    ...all(svg, ".value, .gap").map((word) => {
      const lead = leadAt(word);
      return fade(word, fast, lead && penAt(wayTo(lead, numberOf(word, "x"))));
    }),
    ...all(
      svg,
      panels ? ".endpoint-label" : ".endpoint-label, .series-label",
    ).map((name) => fade(name, fast, LINE)),
    ...all(svg, ".note, .leader").map((note) => fade(note, fast, LINE + 60)),
    ...all(svg, ".range").map((band, k) => {
      const lead = panels ? pens[k] : (focal ?? pens[0]);
      return lead?.length ? wipe(band, wide, lead.places) : fade(band, fast);
    }),
  ];
  if (drawn.length + rest.length <= MOST) return [...drawn, ...rest];
  // One clip shows many marks.
  const way = panels ? whole : ((focal ?? pens[0])?.places ?? whole);
  return [
    ...all(svg, ".chart-marks").map((marks) => wipe(marks, wide, way)),
    ...rest,
  ];
}

/** Columns, pairs and ranked bars. */
function bars(
  svg: SVGSVGElement,
  { fast, out }: Pace,
  form: keyof typeof BARS,
): Stroke[] {
  const { step, time, lag } = BARS[form];
  // Ranked bars go down the drawing, and each other form goes across it.
  const [at, size, across] =
    form === "hbars" ? ["y", "height", "X"] : ["x", "width", "Y"];
  // The two columns of a pair stand over each other, so they are one row.
  const rows: { from: number; to: number; marks: Element[] }[] = [];
  const inOrder = all(svg, ".bar").map((mark) => {
    const from = numberOf(mark, at);
    return { from, to: from + numberOf(mark, size), marks: [mark] };
  });
  for (const bar of inOrder.sort((a, b) => a.from - b.from)) {
    const last = rows.at(-1);
    if (last && bar.from < last.to) {
      last.to = Math.max(last.to, bar.to);
      last.marks.push(...bar.marks);
    } else rows.push(bar);
  }

  const texts = all(svg, ".value, .gap");
  // The names of a pair stand on leaders, so they come after the columns.
  const names = all(svg, ".series-label, .leader");
  const count = inOrder.length + texts.length + names.length;
  // Many bars grow as one.
  const one = count > MOST;
  const tail = names.length ? fast : 0;
  const pace = one
    ? 0
    : Math.min(
        step,
        (LONGEST - time - lag - tail) / Math.max(1, rows.length - 1),
      );
  const grow = (mark: Element, delay: number): Stroke => ({
    mark,
    frames: { transform: [`scale${across}(0)`, `scale${across}(1)`] },
    time,
    delay,
    easing: out,
  });
  const grown = one
    ? all(svg, ".chart-marks").map((marks) => grow(marks, 0))
    : rows.flatMap(({ marks }, i) =>
        marks.map((mark) =>
          // The strip that two columns share comes with the later one.
          grow(
            mark,
            i * pace + (mark.matches('[data-role="comparison"]') ? 0 : lag),
          ),
        ),
      );
  const rowOf = (text: Element) => {
    const far = rows.map(({ from, to }) =>
      Math.abs((from + to) / 2 - numberOf(text, at)),
    );
    return far.indexOf(Math.min(...far));
  };
  const end = (rows.length - 1) * pace + lag + time;
  return [
    ...grown,
    ...names.map((name) => fade(name, fast, end)),
    // A value is there when its bar is.
    ...texts.map((text) =>
      fade(text, fast, rowOf(text) * pace + lag + time - fast),
    ),
  ];
}

/** The time of a meter, of one of its cells, and between two cells. */
const FILL = { time: 300, cell: 120, step: 12 };
/** A meter: its cells take their colour in order, or its one bar grows. */
export const meterStrokes: Strokes = (part, { out }) => {
  const cells = all(part, ".meter-cell[data-on]");
  const pace = Math.min(
    FILL.step,
    (FILL.time - FILL.cell) / Math.max(1, cells.length - 1),
  );
  return [
    ...cells.map((mark, i) => ({
      mark,
      // With no last keyframe the cell gets the colour that it has.
      frames: [{ offset: 0, fill: "var(--surface)" }],
      time: FILL.cell,
      delay: i * pace,
    })),
    ...all(part, ".bar").map((mark) => ({
      mark,
      frames: { transform: ["scaleX(0)", "scaleX(1)"] },
      time: FILL.time,
      easing: out,
    })),
  ];
};

/** The time between two rows of a table, and the time of one bar. */
const CELLS = { step: 45, time: 420 };
/** The bars in the cells of a table, from the top row down. The cells have no
 * group, so each bar after the most animations is there. */
export const cellStrokes: Strokes = (part, { out }) => {
  const own = all(part, "tbody .cell-bar > .bar")
    .slice(0, MOST)
    .map((mark) => ({ mark, row: mark.closest("tr")?.sectionRowIndex ?? 0 }));
  const pace = Math.min(
    CELLS.step,
    (LONGEST - CELLS.time) / Math.max(1, own.at(-1)?.row ?? 0),
  );
  return own.map(({ mark, row }) => ({
    mark,
    frames: { transform: ["scaleX(0)", "scaleX(1)"] },
    time: CELLS.time,
    delay: row * pace,
    easing: out,
  }));
};

/** The strokes of each kit chart in a part. */
export const chartStrokes: Strokes = (part, pace) =>
  all(part, ".chart[data-type]").flatMap((chart) => {
    const svg = chart.querySelector<SVGSVGElement>(".chart-plot > .chart-svg");
    const type = (chart as HTMLElement).dataset.type ?? "";
    if (!svg) return [];
    if (type === "line" || type === "multiples") return lines(svg, pace);
    return Object.hasOwn(BARS, type)
      ? bars(svg, pace, type as keyof typeof BARS)
      : [];
  });
