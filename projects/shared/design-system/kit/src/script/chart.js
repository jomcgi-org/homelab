// Chart: draws a table with data-chart as SVG. pieces/chart.css has the markup.
// Text has its true size at each width, so a new width is a new drawing.
const NS = "http://www.w3.org/2000/svg";
/** The share of its slot that a column fills. */
const FILL = 0.72;
const POINT = 4;
/** The room under the plot for the names of the rows. */
const FOOT = 30;
/** The width of a drawing for paper: A4 with the margins of print.css. */
const PAPER = 640;

/** A part with no data to draw: part.js has the same three values. */
const NO_DATA = ["loading", "empty", "failed"]
  .map((load) => `[data-load="${load}"]`)
  .join();

/** The text of a cell that a row does not have. */
const NO_CELL = "no data";

const known = Number.isFinite;
const textOf = (element) => element.textContent.replace(/\s+/g, " ").trim();
/** "1,234", "92%" and a minus sign give a number. Other words give NaN. */
const numberOf = (text) =>
  parseFloat(text.replaceAll(",", "").replace("\u2212", "-"));
/** Whether two boxes meet, or stand closer than `room` side by side. */
const touch = (a, b, room = 0) =>
  a.x0 < b.x1 + room && b.x0 < a.x1 + room && a.y0 < b.y1 && b.y0 < a.y1;

function readTable(table, form) {
  const set = table.dataset;
  const heads = [...(table.tHead?.rows[0]?.cells ?? [])].slice(1);
  const names = heads.map(textOf);
  const range = set.range?.split(" ").map((name) => names.indexOf(name)) ?? [];
  const own = [...heads.keys()].filter((k) => !range.includes(k));
  const inRow = form?.focal === "row";
  const focal = set.focal && !inRow ? names.indexOf(set.focal) : own[0];
  const focalRow = inRow ? set.focal : set.focalAt;
  const rows = [...(table.tBodies[0]?.rows ?? [])].map((tr) => {
    const [name = "", ...cells] = [...tr.cells].map(textOf);
    const texts = heads.map((_, k) => cells[k] ?? NO_CELL);
    const values = texts.map(numberOf);
    return {
      name,
      at: Date.parse(tr.dataset.at ?? tr.querySelector("time")?.dateTime),
      text: texts[focal],
      values: own.map((k) => values[k]),
      texts: own.map((k) => texts[k]),
      ends: range.map((k) => values[k]),
      endTexts: range.map((k) => texts[k]),
    };
  });
  const row = (name) => rows.findIndex((each) => each.name === name);
  if (form?.dated) rows.sort((a, b) => a.at - b.at);
  return {
    type: set.chart,
    rows,
    range,
    names: own.map((k) => names[k]),
    labels: own.map((k) => heads[k].dataset.label),
    focal: own.indexOf(focal),
    named: Boolean(set.focal),
    focalRow: focalRow ? row(focalRow) : null,
    unit: set.unit,
    target: set.target && {
      value: +set.target,
      label: set.targetLabel ?? `target ${set.target}`,
    },
    note: set.note && { row: row(set.noteAt), text: set.note },
  };
}

/** Why a table has no drawing, or undefined. */
function faultOf(d, form) {
  const { type, rows, range, labels, focal, focalRow, note, target } = d;
  if (!form) return `data-chart="${type}" is no form of the kit`;
  const found = [
    [
      !labels.length || labels.length > (form.series ?? 1),
      "no series, or too many",
    ],
    [
      labels.some((_, k) => !rows.some((row) => known(row.values[k]))),
      "a series with no number",
    ],
    [
      labels.length > 1 && !labels.every(Boolean),
      "a series with no data-label",
    ],
    [
      [focal, focalRow, note?.row, ...range].includes(-1) ||
        ![0, 2].includes(range.length),
      "an attribute names a row or a column that is not there",
    ],
    [form.dated && !rows.every((row) => known(row.at)), "a row with no date"],
    [
      note && !known(rows[note.row]?.values[focal]),
      "a note on a row with no number",
    ],
    [target && !known(target.value), "a target that is no number"],
    [
      form.zero && rows.some((row) => row.values.some((value) => value < 0)),
      "a column under zero",
    ],
    ...(form.faults?.(d) ?? []),
  ];
  return found.find(([wrong]) => wrong)?.[1];
}

/** The step of about four value lines in this span. */
function stepFor(span) {
  const raw = (span || 1) / 4;
  const power = 10 ** Math.floor(Math.log10(raw));
  return [1, 2, 2.5, 5, 10].find((m) => m * power >= raw) * power;
}

/** The rows whose value prints when not all fit, the most important first. */
function keyRows(values, focal = -1) {
  const rows = [...values.keys()].filter((i) => known(values[i]));
  const all = rows.map((i) => values[i]);
  const last = rows.at(-1);
  // One label can say two things: the last value can also be the lowest.
  const best = (goal) =>
    [last, rows[0], ...rows].find((i) => values[i] === goal);
  const [high, low] = [Math.max(...all), Math.min(...all)].map(best);
  return [...new Set([focal, high, last, rows[0], low])].filter((i) => i >= 0);
}

class Plot {
  constructor(box, width) {
    this.W = width;
    this.svg = this.add(box, "svg", {
      class: "chart-svg",
      width,
      "aria-hidden": "true",
    });
    this.resize(width < 480 ? 230 : 290);
    for (const name of ["grid", "marks", "front", "text"])
      this[name] = this.add(this.svg, "g", { class: `chart-${name}` });
    /** The leader of a text, by the element of the text. */
    this.leaders = new Map();
  }
  /** Sets the height of the drawing. */
  resize(height) {
    this.H = height;
    /** The y of the axis. */
    this.floor = height - FOOT;
    this.svg.setAttribute("height", height);
    this.svg.setAttribute("viewBox", `0 0 ${this.W} ${height}`);
  }
  add(parent, tag, attributes, text = "") {
    const element = document.createElementNS(NS, tag);
    for (const [name, value] of Object.entries(attributes))
      element.setAttribute(name, known(value) ? +value.toFixed(2) : value);
    element.append(text);
    parent.append(element);
    return element;
  }
  line(parent, name, x1, y1, x2, y2) {
    return this.add(parent, "line", { class: name, x1, y1, x2, y2 });
  }
  /** Writes a text and returns it with its box. */
  label(name, x, y, text, attributes = {}) {
    const all = { class: name, x, y, ...attributes };
    const element = this.add(this.text, "text", all, text);
    const b = element.getBBox();
    const box = { x0: b.x, x1: b.x + b.width, y0: b.y, y1: b.y + b.height };
    return { element, w: b.width, ...box };
  }
  /** The box of a text around the point (0, 0), and its width `w`. */
  measure(name, text, attributes) {
    const { element, ...box } = this.label(name, 0, 0, text, attributes);
    element.remove();
    return box;
  }
  width(name, text) {
    return this.measure(name, text).w;
  }
  /** The words of a text in lines of `room` px or less. A word that is wider
      has its own line. */
  lines(name, text, room, attributes) {
    const lines = [];
    for (const word of text.split(" ")) {
      const longer = lines.length && `${lines.at(-1)} ${word}`;
      if (longer && this.measure(name, longer, attributes).w <= room)
        lines[lines.length - 1] = longer;
      else lines.push(word);
    }
    return lines;
  }
  /** The value lines and the axis. `y` gives the place of a value. Returns
      the left edge of the plot. */
  scale(lo, hi, step) {
    const count = Math.round((hi - lo) / step);
    const ticks = Array.from({ length: count + 1 }, (_, i) =>
      Number((lo + i * step).toFixed(6)),
    );
    const digits = Math.max(
      ...ticks.map((tick) => String(tick).split(".")[1]?.length ?? 0),
    );
    const names = ticks.map((tick) =>
      tick
        .toLocaleString("en", { minimumFractionDigits: digits })
        .replace("-", "\u2212"),
    );
    const x0 = 10 + Math.max(...names.map((name) => this.width("tick", name)));
    const draw = (y) =>
      ticks.forEach((tick, i) => {
        const at = Math.round(y(tick)) + 0.5;
        this.line(this.grid, i ? "gridline" : "baseline", x0, at, this.W, at);
        this.label("tick", x0 - 8, at + 4, names[i], {
          "data-axis": "value",
          "text-anchor": "end",
        });
      });
    return { x0, draw };
  }
  /** The names of the rows, at an even step if all of them have no room. */
  names(rows, x) {
    const all = rows.map((row, i) => {
      // A name at a side stays in the drawing.
      const half = this.width("tick", row.name) / 2 + 1;
      const middle = Math.min(Math.max(x(i), half), this.W - half);
      return this.label("tick", middle, this.H - 9, row.name, {
        "data-axis": "category",
        "text-anchor": "middle",
      });
    });
    const last = rows.length - 1;
    // The first and the last name always stay.
    const pick = (step) => {
      const some = all.filter((_, i) => i % step === 0 && i !== last);
      while (some.length > 1 && touch(some.at(-1), all[last], 6)) some.pop();
      return [...some, all[last]];
    };
    const fits = (step) =>
      pick(step).every((name, i, some) => !i || !touch(some[i - 1], name, 6));
    let least = 1;
    while (least < last && !fits(least)) least += 1;
    // A step that ends on the last name is even. Take one that is near.
    let step = least;
    while (step <= 2 * least && last % step) step += 1;
    const shown = pick(step <= 2 * least && fits(step) ? step : least);
    for (const name of all) if (!shown.includes(name)) name.element.remove();
  }
  /** Prints the value of each row of `all` if each one has room, and else the
      values of `key`. `spots` gives the places of a value, the best first. */
  values(rows, { all, key, spots, free, role = () => "focal" }) {
    const print = (some) => {
      const made = [];
      for (const i of some)
        for (const [x, y] of spots(i)) {
          const label = this.label("value", x, y, rows[i].text, {
            "text-anchor": "middle",
            "data-role": role(i),
          });
          if (free(label, i) && !made.some((box) => touch(label, box, 3))) {
            made.push({ ...label, i });
            break;
          }
          label.element.remove();
        }
      return made;
    };
    const made = print(all);
    if (made.length === all.length) return made;
    for (const { element } of made) element.remove();
    return print(key);
  }
}

/** The indexes of the rows with a number in `of`, in runs with no gap. */
function runsOf(rows, of) {
  const runs = [[]];
  rows.forEach((row, i) => {
    if (of(row).every(known)) runs.at(-1).push(i);
    else runs.push([]);
  });
  return runs.filter((run) => run.length);
}

/** Closer than this, a last label moves off the target line or another label. */
const NEAR = 22;

function drawLine(p, d) {
  const { rows, focal, target, note } = d;
  const { W, floor } = p;
  const numbers = rows.flatMap((row) => [...row.values, ...row.ends]);
  if (target) numbers.push(target.value);
  const min = Math.min(...numbers.filter(known));
  const max = Math.max(...numbers.filter(known));
  const step = stepFor((max - min) * 1.35);
  const under = Math.floor((min - step * 0.35) / step) * step;
  // No value line under zero for a number that is never under zero.
  const lo = min < 0 ? under : Math.max(0, under);
  const hi = Math.ceil(max / step) * step || step;
  const scale = p.scale(lo, hi, step);

  const values = rows.map((row) => row.values[focal]);
  const filled = [...values.keys()].filter((i) => known(values[i]));
  const [start, end] = [filled[0], filled.at(-1)];
  const other = d.labels.findIndex((_, k) => k !== focal);
  const endText =
    d.labels[focal] ?? rows[end].text + (d.unit ? ` ${d.unit}` : "");

  // Room at the right side for the last labels.
  const from = scale.x0 + 14;
  const right = [16, p.width("endpoint-label", endText) + 18];
  if (other >= 0) right.push(p.width("series-label", d.labels[other]) + 18);
  const days = rows.at(-1).at - rows[0].at || 1;
  const wide = (W - Math.max(...right) - from) / days;
  const x = (i) => from + (rows[i].at - rows[0].at) * wide;
  let top = 24;
  const y = (v) => top + ((hi - v) / (hi - lo)) * (floor - top);
  const at = (i, v) => `${x(i).toFixed(2)} ${y(v).toFixed(2)}`;

  // A note stands over the line, clear of the points beside it.
  const words = note && p.width("note", note.text);
  const noteX = note && Math.min(x(note.row), W - words - 2);
  const noteY = () => {
    const near = filled.filter(
      (i) => x(i) >= noteX - 8 && x(i) <= noteX + words + 8,
    );
    return y(Math.max(...[note.row, ...near].map((i) => values[i]))) - 40;
  };
  if (note && noteY() < 16) top = 56;

  scale.draw(y);
  p.names(rows, x);
  if (d.range.length)
    for (const run of runsOf(rows, (row) => row.ends)) {
      const [low, high] = [0, 1].map((k) =>
        run.map((i) => at(i, rows[i].ends[k])),
      );
      // One day between two gaps still has a width.
      const path =
        run.length > 1
          ? `M${high.join("L")}L${low.reverse().join("L")}z`
          : `M${low}m-3 0h6L${high}m3 0h-6z`;
      p.add(p.grid, "path", { class: "range", "data-role": "focal", d: path });
    }

  // The boxes that no value may touch.
  const taken = [];
  if (target) {
    const line = Math.round(y(target.value)) + 0.5;
    p.line(p.grid, "target", scale.x0, line, W, line);
    taken.push({ x0: scale.x0, x1: W, y0: line - 1, y1: line + 1 });
    // The label goes to the end where the data is farther from the target.
    const far = (i) => Math.abs(values[i] - target.value);
    const left = far(start) > far(end);
    const place = left ? scale.x0 + 14 : W - 2;
    const anchor = { "text-anchor": left ? "start" : "end" };
    taken.push(p.label("target-label", place, line - 7, target.label, anchor));
  }

  // More points and values than this hide the line.
  const many = rows.length > 20;
  const roleOf = (k) => (k === focal ? "focal" : "comparison");
  const points = rows.map(() => []);
  for (const k of other < 0 ? [focal] : [other, focal]) {
    const role = { "data-role": roleOf(k) };
    const runs = runsOf(rows, (row) => [row.values[k]]);
    const last = runs.at(-1).at(-1);
    const path = runs
      .map((run) => `M${run.map((i) => at(i, rows[i].values[k])).join("L")}`)
      .join("");
    const line = p.add(p.marks, "path", {
      class: "series-line",
      ...role,
      d: path,
    });
    // One day between two gaps has no line, so it keeps its point.
    for (const run of runs)
      for (const i of run) {
        const [left, top] = [x(i), y(rows[i].values[k])];
        const point = { x: left, y: top, role: roleOf(k), line };
        points[i].push(point);
        if (!many || i === last || run.length === 1)
          point.mark = p.add(p.marks, "circle", {
            class: "point",
            ...role,
            cx: point.x,
            cy: point.y,
            r: i === last ? POINT * 1.25 : POINT,
          });
      }
  }

  // The words of a gap stand on the way of the line, if they fit.
  filled.slice(1).forEach((next, n) => {
    const last = filled[n];
    if (next === last + 1) return;
    const middle = (x(last) + x(next)) / 2;
    const height = (y(values[last]) + y(values[next])) / 2 + 4;
    const anchor = { "text-anchor": "middle" };
    const gap = p.label("gap", middle, height, rows[last + 1].text, anchor);
    const room = x(next) - x(last) - 2 * POINT - 12;
    if (!gap.w || gap.w > room) gap.element.remove();
    else taken.push(gap);
  });

  // The last value stands beside its point, and off the target line.
  const off = target ? y(values[end]) - y(target.value) : NEAR;
  const push = Math.abs(off) < NEAR ? (off < 0 ? -9 : 9) : 0;
  const endY = y(values[end]) + push;
  taken.push(p.label("endpoint-label", x(end) + 12, endY + 5, endText));
  const others = rows.map((row) => row.values[other]);
  if (other >= 0) {
    const last = others.findLastIndex(known);
    const own = y(others[last]);
    // Two ends that meet: the other name moves away.
    const away = endY + (own < endY ? -NEAR : NEAR);
    const base = 5 + (Math.abs(own - endY) < NEAR ? away : own);
    taken.push(p.label("series-label", x(last) + 12, base, d.labels[other]));
  }
  let leader;
  if (note) {
    const base = Math.max(16, noteY());
    const dot = x(note.row);
    const said = p.label("note", noteX, base, note.text);
    taken.push(said);
    const foot = y(values[note.row]) - POINT - 4;
    leader = p.line(p.front, "leader", dot, base + 7, dot, foot);
    p.leaders.set(said.element, leader);
  }

  /** Whether the other line goes through a box. */
  const crossed = (box) =>
    others.some((v, i) => {
      if (!known(v) || !known(others[i - 1])) return false;
      const [xa, xb, ya, yb] = [x(i - 1), x(i), y(others[i - 1]), y(v)];
      const from = Math.max(box.x0, xa);
      const to = Math.min(box.x1, xb);
      const ends = [from, to].map(
        (e) => ya + ((yb - ya) * (e - xa)) / (xb - xa),
      );
      return (
        from < to && Math.min(...ends) < box.y1 && Math.max(...ends) > box.y0
      );
    });
  const key = keyRows(values).filter((i) => i !== end);
  const printed = p.values(rows, {
    all: many ? key : filled.slice(0, -1),
    key,
    spots: (i) => {
      const spots = [-12, 21].map((off) => [x(i), y(values[i]) + off]);
      // In a dip the line comes down from both sides: the value goes under it.
      const dip = values[i - 1] > values[i] && values[i + 1] > values[i];
      return dip ? spots.reverse() : spots;
    },
    free: (label) =>
      label.x0 > scale.x0 - 5 &&
      label.y1 < floor &&
      !crossed(label) &&
      !taken.some((box) => touch(label, box, 3)),
  });
  // The leader of a note ends over the value of its point.
  const over = printed.find(
    ({ i, y1 }) => i === note?.row && y1 < y(values[i]),
  );
  if (over) leader.setAttribute("y2", (over.y0 - 1).toFixed(2));
  return {
    role: (i, k) => roleOf(k),
    rows: points.map((own, i) => ({ at: x(i), points: own })),
  };
}

function drawColumns(p, { rows, focalRow }) {
  const values = rows.map((row) => row.values[0]);
  const max = Math.max(...values.filter(known));
  const step = stepFor(max);
  const hi = Math.ceil(max / step) * step || step;
  const scale = p.scale(0, hi, step);
  const slot = (p.W - scale.x0) / rows.length;
  const x = (i) => scale.x0 + slot * (i + 0.5);
  const y = (v) => p.floor - (v / hi) * (p.floor - 22);
  const role = (i) => (i === (focalRow ?? i) ? "focal" : "ink");
  scale.draw(y);
  p.names(rows, x);

  const filled = [...values.keys()].filter((i) => known(values[i]));
  const bars = filled.map((i) => {
    const width = slot * FILL;
    const left = x(i) - width / 2;
    const over = y(values[i]);
    const mark = p.add(p.marks, "rect", {
      class: "bar",
      "data-role": role(i),
      x: left,
      y: over,
      width,
      height: p.floor - over,
    });
    return { i, mark, x0: left, x1: left + width, y0: over, y1: p.floor };
  });
  p.values(rows, {
    all: filled,
    key: keyRows(values, focalRow ?? -1),
    spots: (i) => [[x(i), y(values[i]) - 6]],
    free: (label, i) =>
      label.x0 > scale.x0 - 5 &&
      label.x1 <= p.W &&
      !bars.some((bar) => bar.i !== i && touch(label, bar)),
    role,
  });
  const marks = (i) => bars.filter((bar) => bar.i === i).map((bar) => bar.mark);
  return { role, rows: rows.map((_, i) => ({ at: x(i), marks: marks(i) })) };
}

Kit.charts.set("line", { series: 2, dated: true, draw: drawLine });
Kit.charts.set("bars", { zero: true, draw: drawColumns });

/** What a form in a file of its own gets beside the plot and the data. */
const TOOLS = { FILL, known, touch, stepFor, keyRows };

Kit.piece("table[data-chart]", (table) => {
  // The file of a form can come before or after this one, so read the map now.
  const form = Kit.charts.get(table.dataset.chart);
  const [box, plot, keep] = ["chart", "chart-plot", "chart-table"].map(
    (name) => {
      const div = document.createElement("div");
      div.className = name;
      return div;
    },
  );
  box.dataset.type = table.dataset.chart;
  box.append(plot, keep);

  /** What to draw, or null for the frame alone: its part has no data. */
  let data;
  let fault;
  /** Reads the table, and puts the drawing in its place or takes it away. */
  const read = () => {
    data = table.closest(NO_DATA) ? null : readTable(table, form);
    const found = data ? faultOf(data, form) : undefined;
    // An error on the console is a fault of the page checks.
    if (found && found !== fault)
      console.error(`Chart "${textOf(table.caption ?? table)}": ${found}`);
    fault = found;
    if (fault) {
      if (keep.contains(table)) {
        // The box takes its drawing away while the page still hears of it.
        draw(0);
        box.replaceWith(table);
      }
    } else if (!keep.contains(table)) {
      table.before(box);
      keep.append(table);
    }
  };

  /** The width of the box at its last drawing. */
  let seen = 0;
  /** The width and the height of the last drawing with data. */
  let last = [];
  const send = (detail) =>
    box.dispatchEvent(new CustomEvent("kit:draw", { bubbles: true, detail }));
  const draw = (width, paper = false) => {
    const drawn = plot.firstChild;
    plot.replaceChildren();
    // A box in a closed part of the page has no width yet.
    if (!width) {
      if (drawn) send({ plot: null, data: null, places: undefined, paper });
      return;
    }
    const p = new Plot(plot, width);
    let places;
    if (data) {
      places = form.draw(p, data, TOOLS);
      last = [width, p.H];
    } else {
      if (last[0] === width) p.resize(last[1]);
      p.line(p.grid, "baseline", 0, p.floor + 0.5, width, p.floor + 0.5);
    }
    const detail = { plot: p, data, places, paper };
    // The pieces that come after this one also hear of the first drawing.
    queueMicrotask(() => send(detail));
  };
  const fit = () => draw((seen = box.clientWidth));
  const size = new ResizeObserver(() => {
    if (!seen) change();
    // A drawing for paper can change the height of the box, and it stays.
    else if (box.clientWidth !== seen) fit();
  });
  /** What has a new observation, until it has a width again. */
  let asked;
  const change = () => {
    // A host can take the figure out, write in it and put it back.
    if (table.isConnected) {
      read();
      fit();
    } else seen = 0;
    // What has no width now is read again when it gets one. Only a new
    // observation reports a width that is the same as before. One is enough:
    // a box with a height and no width gets a report for each new one.
    const shown = keep.contains(table) ? box : table;
    if (shown.clientWidth) asked = undefined;
    else if (asked !== shown) {
      asked = shown;
      size.unobserve(shown);
      size.observe(shown);
    }
  };
  size.observe(box);
  change();
  // The first drawing can have the sizes of a system font.
  document.fonts.addEventListener("loadingdone", change);
  addEventListener("beforeprint", () => seen && draw(PAPER, true));
  addEventListener("afterprint", fit);

  // A host can write the table later, and change the state of the part.
  const watch = new MutationObserver(change);
  watch.observe(table, {
    attributes: true,
    characterData: true,
    childList: true,
    subtree: true,
  });
  const partOf = (element) => element?.closest("[data-part]");
  for (let part = partOf(table); part; part = partOf(part.parentElement))
    watch.observe(part, { attributeFilter: ["data-load"] });
});
