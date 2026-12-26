// Plotted: the data of a page draws once. README.md, "Motion", has the draws and
// their rules.
//
// A draw is one move of motion.js, which runs it, ends it and watches it. This
// file has the marks of each draw, and when a draw starts.

/** A draw starts when this share of its part is in the window. */
const SHARE = 0.35;
/** In a frame that is higher than the screen, this height of the part is enough,
    in px. */
const IN_FRAME = 160;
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
/** A number rolls in this time, and the next one starts a little later. */
const ROLL = { time: 700, step: 60, most: 5 };
/** A route ends in this time, and so does a meter. */
const ROUTE = 700;
const FILL = { time: 300, cell: 120, step: 12 };
/** The data of a part fades in, and then its charts draw. */
const SETTLE = 200;
/** A finger that moves farther than this, in px, drags or scrolls: scrub.js. */
const DRAG = 6;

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

// A stroke is one animation: [element, keyframes, time, delay, easing]. A sixth
// item names a pseudo-element of the element.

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

/** The numbers that roll: one of Stats, and one in text. */
const NUMBER = ".stat .value, [data-roll] > span";
/** The words that a number stands in. Its numbers start one after the other. */
const WORDS = ".stats, h1, .claim, p";

/** A number that rolls: each digit rolls to its value. The number stays in the
    page, for a screen reader and a copy, and does not show for this time. A
    helper in its place shows the roll. The helper has no text: motion.css writes
    its digits. */
function count(value, { tokens }, state) {
  const text = value.textContent.trim();
  if (value.childElementCount || !/\d/.test(text)) return [];
  const all = [
    ...(value.closest(WORDS)?.querySelectorAll(NUMBER) ?? [value]),
  ].filter((each) => !each.matches(".roll") && !each.childElementCount);
  const start = Math.min(all.indexOf(value), ROLL.most) * ROLL.step;
  const roll = document.createElement(value.localName);
  // The class of the number gives the helper its place and its type.
  roll.className = `${value.className} roll`.trim();
  roll.setAttribute("aria-hidden", "true");
  let turns = 0;
  const digits = text.match(/\d|\D+/g).flatMap((part) => {
    const strip = document.createElement("span");
    strip.dataset.text = part;
    roll.append(strip);
    if (!/\d/.test(part)) return [];
    // A later digit turns more often, as on a counter.
    const steps = +part + 10 * Math.min(2, turns);
    turns += 1;
    if (!steps) return [];
    strip.dataset.way = Array.from(Array(steps), (_, i) => i % 10).join("\n");
    const frames = { transform: [`translateY(${steps * 100}%)`, "none"] };
    return [[strip, frames, ROLL.time, start, tokens.out]];
  });
  value.after(roll);
  // A host can write another number before the end.
  const watch = new MutationObserver(() => state.own.end());
  watch.observe(value, { childList: true, characterData: true, subtree: true });
  state.clean = () => {
    watch.disconnect();
    roll.remove();
  };
  return [
    [value, { opacity: [0, 0] }, start + ROLL.time],
    fade(roll, tokens.fast, start),
    ...digits,
  ];
}

/** Steps and a timeline: the line runs from stop to stop, and the mark of a stop
    comes as the line gets to it. */
function route(list, { tokens, most }) {
  const stops = [...list.children].slice(0, most / 2);
  const [first, second] = stops.map((stop) => stop.getBoundingClientRect());
  const from = second?.left > first?.left ? "0 100% 0 0" : "0 0 100% 0";
  const leg = Math.min(POINT, (ROUTE - POINT) / Math.max(1, stops.length - 1));
  const mark = { opacity: [0, 1], transform: ["scale(0.4)", "none"] };
  const line = { clipPath: [`inset(${from})`, "inset(0)"] };
  return stops.flatMap((stop, i) => [
    [stop, mark, POINT, i * leg, tokens.out, "::before"],
    ...(stop.nextElementSibling
      ? [[stop, line, leg, i * leg, "linear", "::after"]]
      : []),
  ]);
}

/** A meter: its cells take their colour in order, or its one bar grows. */
function fill(meter, { tokens }) {
  const cells = [...meter.querySelectorAll(".meter-cell[data-on]")];
  const pace = Math.min(
    FILL.step,
    (FILL.time - FILL.cell) / Math.max(1, cells.length - 1),
  );
  // With no last keyframe the cell gets the colour that it has.
  const empty = [{ offset: 0, fill: "var(--surface)" }];
  return [
    ...cells.map((cell, i) => [cell, empty, FILL.cell, i * pace]),
    ...[...meter.querySelectorAll(".bar")].map((bar) =>
      grow(bar, "X", FILL.time, 0, tokens.out),
    ),
  ];
}

/** What a part with no data does not show (pieces/part.css), the rows that a
    host fills, and the names in a chart. */
const DATA = `.claim, .comment, .value, .count, .delta, .readout, .more, .table tbody, .key,
  .spec dd, .callout, .compare, .timeline, .steps, .code > *, .flow > *, .row > *,
  .section-body > :is(p, ul, ol):not(.why, .rows), .chart-text`;
/** Settle: the data of a part fades in. */
const settle = (part, { NO_DATA }) =>
  [...part.querySelectorAll(DATA)]
    .filter(
      (element) =>
        !element.closest(NO_DATA) &&
        !element.parentElement.closest(DATA) &&
        inWindow(element),
    )
    .map((element) => fade(element, SETTLE));

/** Whether the element has a place in the window. */
function inWindow(element) {
  const { top, bottom } = element.getBoundingClientRect();
  return element.checkVisibility() && bottom > 0 && top < innerHeight;
}

/** The height of a part that must be in the window before its draw starts. The
    page can stand in a frame that is as high as its content. Then nothing says
    how high the window of the reader is, but it is not higher than the screen. */
function enoughOf({ height }) {
  const most = screen.availHeight;
  const enough = SHARE * Math.min(height, innerHeight, most);
  return innerHeight > most ? Math.min(enough, IN_FRAME) : enough;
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
      gives its strokes, if it has data, and `own` is its move. `clean` takes a
      helper away, and `late` is the time before the first stroke. */
  const draws = new Map();

  /** The animations of the strokes. The most important ones come first, and each
      mark after the last one is there. */
  const run = (strokes, late = 0) =>
    strokes
      .slice(0, motion.most)
      .map(
        ([
          mark,
          frames,
          duration,
          delay = 0,
          easing = "ease-out",
          pseudoElement = null,
        ]) =>
          mark.animate(frames, {
            duration,
            delay: delay + late,
            easing,
            pseudoElement,
            fill: "backwards",
          }),
      );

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
    const play = () => run(strokes(motion, state), state.late);
    const after = () => {
      state.stage = "done";
      state.clean?.();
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
      if (state.stage !== "waits" || !entry.isIntersecting) continue;
      if (intersectionRect.height < enoughOf(boundingClientRect)) continue;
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
    const { places } = detail;
    if (!form) return;
    // A drawing for paper goes on too, and then motion.js ends each move.
    put(chart, places && ((layer) => form({ ...detail, type }, layer)));
  });
  // The script makes the bars of a table and the drawing of a meter too, so the
  // reader did not see them. The number and the route are in the page before it.
  const painted =
    performance.getEntriesByName("first-contentful-paint").length > 0;
  for (const [selector, draw, there] of [
    ["table[data-bars]", cells],
    [".meter", fill],
    [NUMBER, count, true],
    [".steps, .timeline", route, true],
  ])
    for (const element of document.querySelectorAll(selector)) {
      if (there && painted && inWindow(element)) continue;
      put(element, (layer, state) =>
        // With no data now, Settle shows it later.
        there && element.closest(layer.NO_DATA)
          ? []
          : draw(element, layer, state),
      );
    }

  // The one draw that comes again: a part that loaded has its data.
  document.addEventListener("kit:state", ({ target: part, detail }) => {
    if (!motion || detail.from !== "loading") return;
    if (!["fresh", "late"].includes(detail.to)) return;
    const seen = inWindow(part);
    if (seen) motion.move(part, () => run(settle(part, motion)));
    for (const chart of part.querySelectorAll(".chart")) {
      const state = draws.get(chart);
      if (!state) continue;
      state.own?.end();
      Object.assign(state, { stage: "waits", late: seen ? SETTLE : 0 });
      arm(chart, state);
    }
  });

  root.addEventListener("kit:motion", ({ detail }) => {
    motion = detail;
    for (const [element, state] of draws) arm(element, state);
  });

  // Arrive is the first paint only. When the blocks of the load are there, or if
  // none of them moves now, its rule goes off for each later block.
  const arrivals = document
    .getAnimations()
    .filter(({ animationName }) => animationName === "arrive");
  Promise.allSettled(arrivals.map(({ finished }) => finished)).then(() => {
    const off = new CSSStyleSheet();
    off.replaceSync(':root[data-motion="plotted"] { --arrive: none; }');
    document.adoptedStyleSheets.push(off);
  });

  /** The draw of the plot under an event, if it is not done. */
  const drawAt = ({ target }) => {
    const state = draws.get(target.closest?.(".chart-plot")?.parentElement);
    return state && state.stage !== "done" ? state.own : undefined;
  };
  // A press ends the draw before scrub.js answers it. A finger or a pen that
  // lands is no press yet, because it can scroll the page: its lift or its
  // sideways drag is the press.
  let finger = null;
  const listen = (type, listener) =>
    document.addEventListener(type, listener, { capture: true });
  listen("keydown", (event) => drawAt(event)?.end());
  listen("pointerdown", (event) => {
    if (event.pointerType === "mouse") drawAt(event)?.end();
    // Two fingers are a gesture of the browser.
    else finger = event.isPrimary && drawAt(event) ? event : null;
  });
  listen("pointermove", (event) => {
    if (!drawAt(event)) return;
    if (finger?.pointerId === event.pointerId) {
      const [across, along] = ["clientX", "clientY"].map((key) =>
        Math.abs(event[key] - finger[key]),
      );
      if (Math.max(across, along) <= DRAG) return;
      if (across > along) drawAt(event).end();
      finger = null;
    } else if (event.pointerType === "mouse" || !event.buttons)
      // A mouse that only moves does not end it, and the peek waits for the
      // end: a ring would stand around a point that is not there yet.
      event.stopPropagation();
  });
  listen("pointerup", (event) => {
    if (finger?.pointerId !== event.pointerId) return;
    drawAt(event)?.end();
    finger = null;
  });
  listen("pointercancel", () => {
    finger = null;
  });
});
