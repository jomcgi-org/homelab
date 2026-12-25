// Plotted: the data of a page draws once. README.md, "Motion", has the draws and
// their rules.
//
// A draw is one move of motion.js, which runs it, ends it and watches it. This
// file has the marks of each draw, and when a draw starts.

/** A draw starts when this share of its part is in the window. */
const SHARE = 0.35;
/** The draw of one chart ends in this time. This and each other time is in ms. */
const LONGEST = 1000;
/** The time of the pen, from the first point of a line to its last. */
const LINE = 700;
const POINT = 160;
const TARGET = 250;
/** For the bars of each form: the time between two rows, the time of one bar,
    and how much later the focal column of a pair starts. */
const BARS = {
  bars: { step: 30, time: 420 },
  paired: { step: 30, time: 420, lag: 50 },
  hbars: { step: 55, time: 480 },
  table: { step: 45, time: 420 },
};

/** The way of the pen at a share of its time: near constant speed, with a soft
    start and end. */
const pen = (time) => time - Math.sin(2 * Math.PI * time) * 0.07;
const PEN = `linear(${Array.from({ length: 21 }, (_, i) => pen(i / 20).toFixed(4))})`;
/** The time, in ms, at which the pen has a share of its way. */
function penAt(way) {
  let [low, high] = [0, 1];
  for (let i = 0; i < 14; i += 1) {
    const middle = (low + high) / 2;
    if (pen(middle) < way) low = middle;
    else high = middle;
  }
  return high * LINE;
}

// A stroke is one animation: [element, keyframes, time, delay, easing].

const fade = (element, time, delay = 0) => [
  element,
  { opacity: [0, 1] },
  time,
  delay,
];

/** How far a mark reaches out of its place. The pen starts that much before the
    first point, so its first frame shows nothing. */
const CAP = 5;
/** The part of a drawing that is left of the pen at `x`. The negative sides keep
    a mark whole that reaches out of the drawing. */
const leftOf = (plot, x) =>
  `inset(-12px ${(plot.W - x + CAP).toFixed(2)}px -12px -12px) view-box`;
/** Shows a mark from the left as the pen gets to each `{ x, way }`. */
const wipe = (plot, element, places, time = LINE, delay = 0) => [
  element,
  places.map(({ x, way }) => ({ offset: way, clipPath: leftOf(plot, x) })),
  time,
  delay,
  PEN,
];

/** The pen of a line: its points, with the share of its way at each one. Over a
    gap the pen goes straight. */
function penOf([line, points]) {
  let length = 0;
  const lengths = points.map(({ x, y }, i) => {
    if (i) length += Math.hypot(x - points[i - 1].x, y - points[i - 1].y);
    return length;
  });
  const places = points.map((point, i) => ({
    ...point,
    way: lengths[i] / (length || 1),
  }));
  return { line, length, places };
}
/** The share of its way at which a pen is at `x`. */
function wayTo({ places }, x) {
  const next = places.findIndex((place) => place.x > x - 0.01);
  if (next < 1) return next ? 1 : 0;
  const [from, to] = [places[next - 1], places[next]];
  const part = Math.min(1, (x - from.x) / (to.x - from.x));
  return from.way + part * (to.way - from.way);
}

/** A line, or each line of small multiples. */
function lines({ plot, places }, { tokens, most }) {
  const { grid, marks, front, text } = plot;
  const all = (group, selector) => [...group.querySelectorAll(selector)];
  const points = places.rows.flatMap((row) => row.points);
  const pens = [...Map.groupBy(points, (point) => point.line)].map(penOf);
  // The pen of each panel, or the pen of the focal line.
  const inPanel = ({ x, y }) =>
    places.panels?.findIndex(
      (panel) =>
        x > panel.x - 1 &&
        x < panel.x + panel.width + 1 &&
        y > panel.top - 1 &&
        y < panel.y1 + 1,
    ) ?? 0;
  const lead = [];
  for (const each of pens) {
    const [first] = each.places;
    const k = inPanel(first);
    if (!lead[k] || first.role === "focal") lead[k] = each;
  }

  const drawn = pens.flatMap(({ line, length, places: way }) => {
    const dots = way
      .filter(({ mark }) => mark)
      .map(({ mark, way: share }) => [
        mark,
        { transform: ["scale(0)", "none"] },
        POINT,
        penAt(share),
        tokens.out,
      ]);
    if (!length) return dots;
    // A dash starts again after a gap, so a clip shows that line.
    if (/M.*M/.test(line.getAttribute("d")))
      return [wipe(plot, line, way), ...dots];
    const dash = `${length}px ${length + 20}px`;
    const frames = {
      strokeDasharray: [dash, dash],
      strokeDashoffset: [`${length + CAP}px`, "0px"],
    };
    return [[line, frames, LINE, 0, PEN], ...dots];
  });
  const bands = all(grid, ".range").map((band, k) => {
    const { length, places: way } = lead[places.panels ? k : 0];
    return length ? wipe(plot, band, way) : fade(band, tokens.fast);
  });

  // Its words come when the pen is at them.
  const words = all(text, ".value, .gap").map((element) => {
    const [x, y] = ["x", "y"].map((name) => +element.getAttribute(name));
    return fade(
      element,
      tokens.fast,
      penAt(wayTo(lead[inPanel({ x, y })] ?? lead[0], x)),
    );
  });
  // The name of a panel is its head, and it is there.
  const names = places.panels ? "" : ", .series-label";
  for (const name of all(text, `.endpoint-label${names}`))
    words.push(fade(name, tokens.fast, LINE));
  for (const note of [...all(text, ".note"), ...all(front, ".leader")])
    words.push(fade(note, tokens.fast, LINE + 60));

  // The target runs ahead of the pen.
  const whole = [
    { x: 0, way: 0 },
    { x: plot.W, way: 1 },
  ];
  const targets = [
    ...all(grid, ".target").map((line) => wipe(plot, line, whole, TARGET)),
    ...all(text, ".target-label").map((label) => fade(label, TARGET)),
  ];
  const rest = [...targets, ...words, ...bands];
  if (drawn.length + rest.length <= most) return [...drawn, ...rest];
  // One clip shows many marks.
  const way = places.panels ? whole : lead[0].places;
  return [wipe(plot, marks, way), ...rest];
}

/** The time between two of `count` rows, so that all of them end in time. */
const paceOf = (count, step, time) =>
  Math.min(step, (LONGEST - time) / Math.max(1, count - 1));

const grow = (bar, across, time, delay, easing) => [
  bar,
  { transform: [`scale${across}(0)`, `scale${across}(1)`] },
  time,
  delay,
  easing,
];

/** Columns, pairs and ranked bars. */
function bars({ plot, places, type }, { tokens, most }) {
  const { step, time, lag = 0 } = BARS[type];
  const { rows, down } = places;
  const texts = [...plot.text.querySelectorAll(".value, .gap")];
  // The names of a pair stand on leaders, so they come after the columns.
  const names = plot.svg.querySelectorAll(".series-label, .leader");
  const marks = rows.map((row) =>
    row.marks.filter((mark) => mark.matches(".bar")),
  );
  const count = marks.flat().length + texts.length + names.length;
  const tail = names.length ? tokens.fast : 0;
  // Many bars grow as one.
  const one = count > most;
  const pace = one ? 0 : paceOf(rows.length, step, time + lag + tail);
  const across = down ? "X" : "Y";
  const grown = one
    ? [grow(plot.marks, across, time, 0, tokens.out)]
    : marks.flatMap((own, i) =>
        own.map((bar) => {
          // The strip that two columns share comes with the later one.
          const late = bar.dataset.role === "comparison" ? 0 : lag;
          return grow(bar, across, time, i * pace + late, tokens.out);
        }),
      );
  const rowOf = (element) => {
    if (down) return rows.findIndex((row) => row.marks.includes(element));
    const far = rows.map(({ at }) => Math.abs(at - element.getAttribute("x")));
    return far.indexOf(Math.min(...far));
  };
  // A value is there when its bar is.
  const said = texts.map((element) =>
    fade(
      element,
      tokens.fast,
      rowOf(element) * pace + lag + time - tokens.fast,
    ),
  );
  const end = (rows.length - 1) * pace + lag + time;
  return [
    ...grown,
    ...[...names].map((name) => fade(name, tokens.fast, end)),
    ...said,
  ];
}

/** The bars in the cells of a table. */
function cells(table, { tokens, most }) {
  const { step, time } = BARS.table;
  const own = [...table.querySelectorAll("tbody .cell-bar > .bar")]
    .slice(0, most)
    .map((bar) => [bar, bar.closest("tr").sectionRowIndex]);
  const pace = paceOf((own.at(-1)?.[1] ?? 0) + 1, step, time);
  return own.map(([bar, row]) => grow(bar, "X", time, row * pace, tokens.out));
}

/** The draw of each chart form, by its name in data-chart. */
const FORMS = {
  line: lines,
  multiples: lines,
  bars,
  paired: bars,
  hbars: bars,
};

Kit.piece(':root[data-motion="plotted"]', (root) => {
  /** What motion.js gives. It is undefined before the layer starts, and null
      while the page is Still. */
  let motion;
  /** The draw of each element: `stage` is "waits", "runs" or "done". `strokes`
      gives its strokes, if it has data, and `own` is its move. */
  const draws = new Map();

  /** Puts the draw on the marks that are there now. */
  function arm(element, state) {
    const { stage, own, strokes } = state;
    if (stage === "done") return;
    if (!motion) {
      state.stage = "done";
      return;
    }
    const times = own?.animations.map((animation) => animation.currentTime);
    if (!strokes) {
      own?.end();
      // The reader did not see the data of a draw that still waits.
      state.stage = stage === "waits" ? "waits" : "done";
      return;
    }
    const play = () =>
      strokes(motion)
        // The most important strokes come first. Each other mark is there.
        .slice(0, motion.most)
        .map(([mark, frames, duration, delay = 0, easing = "ease-out"]) =>
          mark.animate(frames, { duration, delay, easing, fill: "backwards" }),
        );
    const after = () => {
      state.stage = "done";
      eye.unobserve(element);
    };
    // This ends the draw on the marks before.
    state.own = motion.move(element, play, after, true);
    state.stage = stage;
    if (stage === "waits") {
      eye.observe(element);
      return;
    }
    // A new drawing during the draw, such as the one of a font that comes late,
    // goes on from the same time.
    state.own.go();
    for (const animation of state.own.animations)
      animation.currentTime = Math.max(0, ...times);
  }
  function put(element, strokes) {
    if (!draws.has(element)) draws.set(element, { stage: "waits" });
    const state = Object.assign(draws.get(element), { strokes });
    if (motion !== undefined) arm(element, state);
  }

  function look(entries) {
    // A page in a hidden tab waits.
    if (document.hidden) return;
    for (const entry of entries) {
      const { target, intersectionRect, boundingClientRect } = entry;
      const state = draws.get(target);
      const enough = SHARE * Math.min(boundingClientRect.height, innerHeight);
      if (state.stage !== "waits" || !entry.isIntersecting) continue;
      if (intersectionRect.height < enough) continue;
      state.stage = "runs";
      eye.unobserve(target);
      state.own.go();
    }
  }
  const eye = new IntersectionObserver(look, {
    threshold: Array.from({ length: 101 }, (_, i) => i / 100),
  });
  document.addEventListener("visibilitychange", () => {
    if (document.hidden) return;
    // A new observation reports each element again.
    for (const [element, { stage, own }] of draws)
      if (stage === "waits" && own) {
        eye.unobserve(element);
        eye.observe(element);
      }
  });

  document.addEventListener("kit:draw", ({ target: chart, detail }) => {
    const { type } = chart.dataset;
    const form = FORMS[type];
    const { places, paper } = detail;
    if (!form) return;
    put(chart, places && ((layer) => form({ ...detail, type }, layer)));
    // Paper shows the end.
    if (places && paper) {
      draws.get(chart).own?.end();
      draws.get(chart).stage = "done";
    }
  });
  for (const table of document.querySelectorAll("table[data-bars]"))
    put(table, (layer) => cells(table, layer));

  root.addEventListener("kit:motion", ({ detail }) => {
    motion = detail;
    for (const [element, state] of draws) arm(element, state);
  });

  /** The draw of the plot under an event, if it is not done. */
  const drawAt = ({ target }) => {
    const state = draws.get(target.closest?.(".chart-plot")?.parentElement);
    return state && state.stage !== "done" ? state.own : undefined;
  };
  // A touch ends the draw before scrub.js answers it.
  for (const type of ["pointerdown", "keydown"])
    document.addEventListener(type, (event) => drawAt(event)?.end(), {
      capture: true,
    });
  // A mouse that only moves does not end it, and the peek waits for the end: a
  // ring would stand around a point that is not there yet.
  document.addEventListener(
    "pointermove",
    (event) => {
      if (drawAt(event)) event.stopPropagation();
    },
    { capture: true },
  );
});
