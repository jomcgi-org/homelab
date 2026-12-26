(() => {
"use strict";
// The one global of the kit. A piece with behaviour gets a file of its own in
// this folder and registers here. The page reads in full without this script.
const ready =
  document.readyState === "loading"
    ? new Promise((done) =>
        document.addEventListener("DOMContentLoaded", done, { once: true }),
      )
    : Promise.resolve();

globalThis.Kit = Object.freeze({
  /** Calls `setup` once for each element of the selector, in page order. */
  piece(selector, setup) {
    ready.then(() => {
      for (const element of document.querySelectorAll(selector)) setup(element);
    });
  },
  /** The chart forms, by the name in data-chart. README.md, "Add a chart form". */
  charts: new Map(),
});
})();

(() => {
"use strict";
// The action bar of a decision page: a choice, the answer line and its copy.
// pieces/actionbar.css has the markup.

/**
 * The host of a page that has no server: the state is in memory, and an
 * action has its effect here. The bar talks only to this interface.
 */
class LocalHost {
  #values = new Map();
  #listeners = [];

  state = {
    get: (path) => this.#values.get(path),
    set: (path, value) => {
      this.#values.set(path, value);
      for (const [at, listener] of this.#listeners)
        if (at === path) listener(value);
    },
    subscribe: (path, listener) => this.#listeners.push([path, listener]),
  };

  dispatch({ type, payload }) {
    if (type === "decision.choose")
      this.state.set(`decision.${payload.decision}`, payload.option);
  }
}

const NOTES = {
  chosen: "To answer, paste this line in the chat.",
  copied: "Copied. Paste the line in the chat.",
  refused: "The line is selected. Copy it, then paste it in the chat.",
};

/** Selects the line and copies it. Returns whether the browser took it. */
async function copyLine(line) {
  getSelection().selectAllChildren(line);
  try {
    await navigator.clipboard.writeText(line.textContent);
    return true;
  } catch {
    // The sandbox of an artifact can refuse the clipboard, and a page without
    // https has none. This older way copies the selection.
    return document.execCommand("copy");
  }
}

Kit.piece(".actionbar[data-decision]", (bar) => {
  const host = new LocalHost();
  const { decision } = bar.dataset;
  const path = `decision.${decision}`;
  const find = (selector) => bar.querySelector(selector);
  const choices = [...bar.querySelectorAll("[data-option]")];
  const line = find(".readout");
  const copy = find(".actionbar-copy > .btn");
  const note = find(".copy-note");
  const more = document.querySelector(".answer");

  function write() {
    const option = host.state.get(path);
    if (!option) return;
    const { value } = choices.find((el) => el.dataset.option === option);
    const added = more?.querySelectorAll('[aria-pressed="true"], :checked');
    line.textContent = `Decision ${decision}: ${[
      `${option}, ${value}`,
      ...[...(added ?? [])].map((el) => el.value).filter(Boolean),
    ].join("; ")}`;
    note.textContent = NOTES.chosen;
  }

  host.state.subscribe(path, (option) => {
    for (const el of choices) {
      el.setAttribute("aria-pressed", String(el.dataset.option === option));
      // A page has one primary button. After the choice it is the copy.
      el.classList.remove("primary");
    }
    copy.classList.add("primary");
    copy.parentElement.hidden = false;
    for (const el of document.querySelectorAll(".option[data-option]"))
      el.toggleAttribute("data-chosen", el.dataset.option === option);
    write();
  });

  for (const el of choices) {
    el.setAttribute("aria-pressed", "false");
    el.addEventListener("click", () =>
      host.dispatch({
        type: "decision.choose",
        payload: { decision, option: el.dataset.option },
      }),
    );
  }
  more?.addEventListener("change", write);
  copy.addEventListener("click", async () => {
    note.textContent = NOTES[(await copyLine(line)) ? "copied" : "refused"];
  });

  find(".actionbar-how").hidden = true;
  find(".actions").hidden = false;
  if (more) more.hidden = false;
});
})();

(() => {
"use strict";
// Ranked bars: a bar from zero for each row, in the order of the author.
// pieces/chart.css has the markup, and the README has the form contract.

/** The height of a bar, of its row, and of one line of a name over a bar. */
const BAR = 20;
const ROW = 38;
const LINE = 20;
/** The least share of the width for the longest bar beside its name. */
const LEAST = 0.36;

/** The words of a name in lines of `room` px or less. */
function linesOf(p, name, room) {
  const lines = [];
  for (let rest = name; rest;) {
    let end = rest.length;
    while (end > 1 && p.width("bar-label", rest.slice(0, end)) > room) end -= 1;
    if (end < rest.length && rest[end] !== " ") {
      // A line ends at a space. A word that is too long for a line of its own
      // breaks after a slash, then after another mark of a path, then anywhere.
      const after = (...marks) =>
        Math.max(...marks.map((mark) => rest.lastIndexOf(mark, end - 1))) + 1;
      const space = rest.lastIndexOf(" ", end - 1);
      const marks = [after("/"), after(".", "-", "_", ":")];
      end = space > 0 ? space : (marks.find((at) => at > 1) ?? end);
    }
    lines.push(rest.slice(0, end));
    rest = rest.slice(end).trim();
  }
  return lines;
}

function drawRanked(p, { rows, focalRow, unit }, { known }) {
  const values = rows.map((row) => row.values[0]);
  const first = values.findIndex(known);
  const roles = rows.map((_, i) => ({
    "data-role": i === (focalRow ?? i) ? "focal" : "ink",
  }));
  const texts = rows.map(({ text }, i) =>
    unit && i === (focalRow ?? first) ? `${text} ${unit}` : text,
  );
  const widest = (name, all) =>
    Math.max(...all.map((text, i) => p.measure(name, text, roles[i]).w));
  const names = rows.map((row) => row.name);
  const room = widest("value", texts) + 10;
  const beside = Math.ceil(widest("bar-label", names)) + 12;
  // A long name stands over its bar, in one line or more.
  const over = p.W - beside - room < p.W * LEAST;
  const x0 = over ? 0 : beside;
  const longest = Math.max(...values.filter(known)) || 1;
  const x = (value) => (value / longest) * (p.W - x0 - room);

  let y = 2;
  const axis = (from, to) =>
    p.line(p.front, "baseline", x0 + 0.5, from, x0 + 0.5, to);
  const places = rows.map((row, i) => {
    const lines = over ? linesOf(p, row.name, p.W - 2) : [row.name];
    const top = over ? y + LINE * lines.length : y + (ROW - BAR) / 2;
    const base = top + BAR / 2 + 5;
    const labels = lines.map((text, n) => {
      // A first letter such as "j" can reach out of its place.
      const out = Math.max(0, -p.measure("bar-label", text, roles[i]).x0);
      return p.label(
        "bar-label",
        out,
        over ? y + LINE * n + 13 : base,
        text,
        roles[i],
      );
    });
    const width = known(values[i]) ? x(values[i]) : 0;
    const bar = p.add(p.marks, "rect", {
      class: "bar",
      ...roles[i],
      x: x0,
      y: top,
      width,
      height: BAR,
    });
    // A cell with no number has no bar, and its words stand at zero.
    const [name, role] = known(values[i]) ? ["value", roles[i]] : ["gap", {}];
    labels.push(p.label(name, x0 + width + 8, base, texts[i], role));
    if (over) axis(top - 3, top + BAR + 3);
    y = over ? top + BAR + 16 : y + ROW;
    const marks = [bar, ...labels.map(({ element }) => element)];
    return { at: top + BAR / 2, marks };
  });
  if (!over) axis(2, y);
  p.resize(y + 2 - (over ? 12 : 0));
  return { down: true, text: (i) => texts[i], rows: places };
}

Kit.charts.set("hbars", { zero: true, focal: "row", draw: drawRanked });
})();

(() => {
"use strict";
// Small multiples: a panel for each series, all on one scale from zero.
// pieces/chart.css has the markup, and the README has the form contract.

/** The least width of a panel, and the room between two panels. */
const LEAST = 148;
const GAP = 20;
/** One line of a head, and the room between the head and the plot. */
const LINE = 20;
const UNDER = 10;
/** The half width of the last point. */
const POINT = 5;
/** The most texts of a panel that it measures. */
const MOST = 24;

function drawPanels(p, d, { known, stepFor }) {
  const { rows, focal, unit } = d;
  const max = Math.max(...rows.flatMap((row) => row.values).filter(known));
  const step = stepFor(max);
  const hi = Math.ceil(max / step) * step || step;
  const tall = p.W < 480 ? 72 : 96;

  const panels = d.labels.map((name, k) => {
    const values = rows.map((row) => row.values[k]);
    const last = values.findLastIndex(known);
    const role = {
      "data-role": !d.named || k === focal ? "focal" : "ink",
    };
    const texts = values.map((v, i) => {
      const own = role["data-role"] === "focal" && unit && known(v);
      return rows[i].texts[k] + (own ? ` ${unit}` : "");
    });
    // The head has room for the text of each row: a touch puts it there. The
    // digits have one width, so of many texts the longest are the widest.
    const longest = [...new Set(texts)]
      .sort((a, b) => b.length - a.length)
      .slice(0, MOST);
    const widest = (kind, all) =>
      Math.max(...all.map((text) => p.measure(kind, text, role).w));
    const taken = widest("value", longest) + 10;
    const word = widest("series-label", name.split(" "));
    return {
      name,
      values,
      last,
      role,
      texts,
      taken,
      least: word + taken,
    };
  });

  // As many panels in a row as have room, and the rows as even as they can be.
  const least = Math.max(LEAST, ...panels.map((panel) => panel.least));
  const most = Math.max(1, Math.floor((p.W + GAP) / (least + GAP)));
  const lanes = Math.ceil(panels.length / most);
  const columns = Math.ceil(panels.length / lanes);
  // An error on the console is a fault of the page checks.
  if (least > p.W)
    console.error(`No place for the names ${d.labels.join(", ")}`);
  const wide = (p.W - GAP * (columns - 1)) / columns;
  for (const panel of panels)
    panel.lines = p.lines(
      "series-label",
      panel.name,
      wide - panel.taken,
      panel.role,
    );
  // The plots of one lane start on one line, under its longest name.
  let bottom = -GAP;
  const floors = Array.from({ length: lanes }, (_, lane) => {
    const own = panels.slice(lane * columns, (lane + 1) * columns);
    const head = LINE * Math.max(...own.map(({ lines }) => lines.length));
    return (bottom += GAP + head + UNDER + tall);
  });

  const pace = (wide - POINT - 2) / (rows.length - 1 || 1);
  const points = rows.map(() => []);
  const plots = panels.map(({ values, last, role, texts, lines }, k) => {
    const left = (k % columns) * (wide + GAP);
    const lane = Math.floor(k / columns);
    const top = lane ? floors[lane - 1] + GAP : 0;
    const floor = floors[lane] - 1;
    const x = (i) => left + 1 + pace * i;
    const y = (v) => floor - (v / hi) * (tall - 1);

    lines.forEach((line, n) =>
      p.label("series-label", left, top + 15 + LINE * n, line, role),
    );
    const value = p.label("value", left + wide, top + 15, texts[last], {
      ...role,
      "text-anchor": "end",
    });
    for (const [name, v] of Object.entries({ gridline: hi, baseline: 0 })) {
      const at = Math.round(y(v)) + 0.5;
      p.line(p.grid, name, left, at, left + wide, at);
    }

    // Each row with a number is a corner of the tint, over its place at zero.
    const runs = [[]];
    values.forEach((v, i) => {
      if (known(v)) runs.at(-1).push(i);
      else runs.push([]);
    });
    const at = (i, v) => `${x(i).toFixed(2)} ${y(v).toFixed(2)}`;
    const filled = runs.filter((run) => run.length);
    const paths = filled.map((run) =>
      run.map((i) => at(i, values[i])).join("L"),
    );
    p.add(p.grid, "path", {
      class: "range",
      ...role,
      d: filled
        .map((run, n) => `M${at(run[0], 0)}L${paths[n]}L${at(run.at(-1), 0)}z`)
        .join(""),
    });
    const line = p.add(p.marks, "path", {
      class: "series-line",
      ...role,
      d: paths.map((path) => `M${path}`).join(""),
    });
    // One row between two gaps has no line, so it keeps a point.
    for (const run of filled)
      for (const i of run) {
        const own = { role: role["data-role"], line };
        const point = { x: x(i), y: y(values[i]), ...own };
        points[i].push(point);
        if (i === run.at(-1) && (run.length === 1 || i === last))
          point.mark = p.add(p.marks, "circle", {
            class: "point",
            ...role,
            cx: point.x,
            cy: point.y,
            r: i === last ? POINT : POINT * 0.8,
          });
      }

    // The words of a gap stand in it, if they fit.
    values.forEach((v, i) => {
      if (known(v) || (i && !known(values[i - 1]))) return;
      const next = values.findIndex((each, n) => n > i && known(each));
      const from = i ? x(i - 1) + POINT : left;
      const to = next < 0 ? left + wide : x(next) - POINT;
      const near = [values[i - 1], values[next]].filter(known);
      const mean = near.reduce((a, b) => a + b, 0) / near.length;
      const base = Math.min(floor - 6, y(mean) + 4);
      const words = rows[i].texts[k];
      const gap = p.label("gap", (from + to) / 2, base, words, {
        "text-anchor": "middle",
      });
      if (!gap.w || gap.w > to - from - 8) gap.element.remove();
    });
    const plot = { x: left, width: wide, y0: y(hi), y1: floor };
    return { ...plot, top, value: value.element };
  });

  // The scale, once. A free place in the last row takes it.
  const free = panels.length % columns;
  const from = free * (wide + GAP);
  const names = [rows[0].name, rows.at(-1).name].join(" to ");
  const high = `0 to ${hi.toLocaleString("en")}${unit ? ` ${unit}` : ""}`;
  const said = p.lines(
    "scale",
    // The numbers of the scale stay on one line.
    `Each panel: ${names}, ${high.replaceAll(" ", "\u00a0")}`,
    p.W - from,
  );
  const end = free ? bottom - 6 : bottom + GAP + 6 + LINE * (said.length - 1);
  said.forEach((text, n) =>
    p.label("scale", from, end - LINE * (said.length - 1 - n), text),
  );
  p.resize(free ? bottom : end + 6);
  return {
    text: (i, k) => panels[k].texts[i],
    panels: plots,
    rows: points.map((own, i) => ({ at: 1 + pace * i, points: own })),
  };
}

Kit.charts.set("multiples", { series: 12, zero: true, draw: drawPanels });
})();

(() => {
"use strict";
// Paired columns: one series against another, such as this week and last week.
// pieces/chart.css has the markup, and the README has the form contract.

/** The share of a column that the two series print over each other. */
const OVERLAP = 0.42;
/** The room between a name or its leader and each other mark. */
const ROOM = 5;
/** How far a value may stand from its own column, in px. */
const NEAR = 8;
/** The columns start here, and lower if the names find no place over them. */
const TOPS = [22, 34, 46, 58, 70, 82];

function drawPaired(p, d, { FILL, known, touch, stepFor, keyRows }) {
  const { rows, focal, focalRow } = d;
  const values = rows.map((row) => row.values[focal]);
  const max = Math.max(...rows.flatMap((row) => row.values).filter(known));
  const step = stepFor(max);
  const hi = Math.ceil(max / step) * step || step;
  const scale = p.scale(0, hi, step);
  const slot = (p.W - scale.x0) / rows.length;
  const wide = (slot * FILL) / (2 - OVERLAP);
  const middle = (i) => scale.x0 + slot * (i + 0.5);
  const roleOf = (k) => (k === focal ? "focal" : "comparison");
  const names = d.labels.map((text, k) => {
    const role = { "data-role": roleOf(k) };
    return { text, role, ...p.measure("series-label", text, role) };
  });
  const widths = rows.map((row) =>
    p.measure("value", row.text, { "data-role": "focal" }),
  );

  /** The value of the focal series in row `i`, clear of a taller column. */
  const spotsOf = (i, columns) => {
    const own = columns.find((each) => each.i === i && each.k === focal);
    const other = columns.find((each) => each.i === i && each.k !== focal);
    const [x, over] = [(own.x0 + own.x1) / 2, own.y0 - 6];
    if (!other || other.y0 >= over + widths[i].y1) return [[x, over]];
    const half = widths[i].w / 2 + 2;
    const beside = focal
      ? Math.max(x, other.x1 + half)
      : Math.min(x, other.x0 - half);
    // Beside the other column, if the value stays near its own one. A value on
    // top of a much taller column would read as the value of that column.
    const near = Math.abs(beside - x) + half - wide / 2 <= NEAR;
    const equal = own.y0 - other.y0 <= NEAR;
    return [near && [beside, over], equal && [x, other.y0 - 6]].filter(Boolean);
  };

  /** Each free place of the name of series `k`, the best first. A leader goes
      from the name down to one column, or to the value over that column. */
  const placesOf = (k, columns, printed) => {
    const { w, y0, y1 } = names[k];
    const places = [];
    for (const column of columns.filter((each) => each.k === k))
      for (const share of [0.5, 0.3, 0.7]) {
        const x = column.x0 + wide * share;
        const value = printed.find(
          (each) =>
            k === focal &&
            each.i === column.i &&
            each.x0 < x + ROOM &&
            each.x1 > x - ROOM,
        );
        const foot = value ? value.y0 - 2 : column.y0 - 3;
        for (const from of [x - 4, x - w / 2, x - w + 4]) {
          const left = Math.max(scale.x0 + ROOM, Math.min(from, p.W - w - 1));
          if (left + w > p.W) continue;
          if (x < left + 2 || x > left + w - 2) continue;
          for (let base = foot - y1 - 14; base + y0 >= 1; base -= 4) {
            const box = {
              x0: left - 2 * ROOM,
              x1: left + w + 2 * ROOM,
              y0: base + y0 - 3,
              y1: base + y1 + 3,
            };
            const line = { x0: x - ROOM, x1: x + ROOM, y0: box.y1, y1: foot };
            const thin = { ...line, x0: x - 1, x1: x + 1 };
            const taken =
              printed.some(
                (each) =>
                  touch(box, each) || (each !== value && touch(line, each)),
              ) ||
              columns.some(
                (each) =>
                  touch(box, each) || (each !== column && touch(thin, each)),
              );
            if (taken) continue;
            const cost = foot - box.y1 + (value ? 40 : 0) + (share !== 0.5) * 2;
            places.push({ k, x, left, base, box, line, cost });
          }
        }
      }
    return places.sort((a, b) => a.cost - b.cost);
  };

  /** The two places with the shortest leaders that keep clear of each other. */
  const placeNames = (columns, printed) => {
    const [first, second] = names.map((_, k) => placesOf(k, columns, printed));
    let best;
    for (const a of first) {
      if (best && a.cost + second[0]?.cost >= best.cost) break;
      const b = second.find(
        ({ box, line }) =>
          !touch(a.box, box) && !touch(a.box, line) && !touch(a.line, box),
      );
      if (b && !(best?.cost <= a.cost + b.cost))
        best = { cost: a.cost + b.cost, places: [a, b] };
    }
    return best?.places;
  };

  const filled = [...values.keys()].filter((i) => known(values[i]));
  const key = keyRows(values, focalRow ?? -1);
  let y, columns, printed, places;
  search: for (const all of [filled, key])
    for (const top of TOPS) {
      y = (v) => p.floor - (v / hi) * (p.floor - top);
      columns = rows.flatMap((row, i) =>
        [...row.values.entries()]
          .filter(([, value]) => known(value))
          .map(([k, value]) => {
            const x0 = middle(i) - (slot * FILL) / 2 + k * wide * (1 - OVERLAP);
            return { i, k, x0, x1: x0 + wide, y0: y(value), y1: p.floor };
          }),
      );
      for (const { element } of printed ?? []) element.remove();
      printed = p.values(rows, {
        all,
        key,
        spots: (i) => spotsOf(i, columns),
        free: (label, i) =>
          label.x0 > scale.x0 - 5 &&
          label.x1 <= p.W &&
          !columns.some((each) => each.i !== i && touch(label, each)),
      });
      places = placeNames(columns, printed);
      if (places) break search;
    }
  // An error on the console is a fault of the page checks.
  if (!places) console.error(`No place for the names ${d.labels.join(", ")}`);

  scale.draw(y);
  p.names(rows, middle);
  const bar = (role, x0, x1, y0) =>
    p.add(p.marks, "rect", {
      class: "bar",
      "data-role": role,
      x: x0,
      y: y0,
      width: x1 - x0,
      height: p.floor - y0,
    });
  const marks = rows.map(() => []);
  for (const { i, k, x0, x1, y0 } of columns)
    marks[i].push(bar(roleOf(k), x0, x1, y0));
  for (const right of columns.filter((each) => each.k === 1)) {
    const left = columns.find((each) => each.i === right.i && each.k === 0);
    if (left)
      marks[right.i].push(
        bar("both", right.x0, left.x1, Math.max(left.y0, right.y0)),
      );
  }
  for (const { k, x, left, base, line } of places ?? []) {
    const leader = p.line(p.front, "leader", x, line.y0 - 2, x, line.y1);
    const name = p.label(
      "series-label",
      left,
      base,
      names[k].text,
      names[k].role,
    );
    p.leaders.set(name.element, leader);
  }
  return {
    role: (i, k) => roleOf(k),
    rows: marks.map((own, i) => ({ at: middle(i), marks: own })),
  };
}

Kit.charts.set("paired", {
  series: 2,
  zero: true,
  faults: (d) => [[d.labels.length < 2, "a pair needs two series"]],
  draw: drawPaired,
});
})();

(() => {
"use strict";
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
})();

(() => {
"use strict";
// A meter: a cell for each unit, or one bar. pieces/meter.css has the markup.
const NS = "http://www.w3.org/2000/svg";
/** The most units that a reader can count, and the cells of a row. */
const MOST = 40;
const ROW = 15;

Kit.piece(".meter", (meter) => {
  const { unit } = meter.dataset;
  const [value, max] = [meter.dataset.value, meter.dataset.max].map(Number);
  const words = meter.textContent.replaceAll(",", "");
  const numbers = (words.match(/\d+(?:\.\d+)?/g) ?? []).map(Number);
  // A hue never stands without its number.
  const fault = !(value >= 0 && value <= max && max > 0)
    ? "data-value is not between 0 and data-max"
    : !numbers.includes(value) || !words.includes(unit ?? "")
      ? "the words do not say the value and its unit"
      : "";
  // An error on the console is a fault of the page checks.
  if (fault) {
    console.error(`Meter "${meter.textContent.trim()}": ${fault}`);
    return;
  }

  const add = (parent, tag, attributes) => {
    const element = document.createElementNS(NS, tag);
    for (const [name, each] of Object.entries(attributes))
      element.setAttribute(name, each);
    parent.append(element);
    return element;
  };
  const svg = document.createElementNS(NS, "svg");
  svg.setAttribute("aria-hidden", "true");
  if (max <= MOST && [value, max].every(Number.isInteger)) {
    // A cell is one unit of the drawing, and the edge has room for a line.
    const rows = Math.ceil(max / ROW);
    svg.setAttribute("class", "meter-svg");
    svg.setAttribute("viewBox", `-0.05 -0.05 ${ROW + 0.1} ${rows + 0.1}`);
    for (let i = 0; i < max; i += 1) {
      const cell = add(svg, "rect", {
        class: "meter-cell",
        x: i % ROW,
        y: Math.floor(i / ROW),
        width: 1,
        height: 1,
      });
      cell.toggleAttribute("data-on", i < value);
    }
  } else {
    svg.setAttribute("class", "meter-svg whole");
    const all = { x: 0, y: 0, height: "100%" };
    add(svg, "rect", { ...all, class: "meter-track", width: "100%" });
    add(svg, "rect", {
      ...all,
      class: "bar",
      "data-role": "focal",
      width: `${(value / max) * 100}%`,
    });
  }
  meter.prepend(svg);
});
})();

(() => {
"use strict";
// Motion: a control and a row answer with a short move. README.md, "Motion",
// has the levels and the moves, and pieces/motion.css has the tokens.
//
// Each move is a set of Web Animations. The script sets no style, so the end
// of a move is the page without it.

/** At `plotted` the data draws too: plotted.js. */
const LEVELS = ["quiet", "plotted"];
/** The time of Wash. The tokens have each other time, in ms. */
const WASH = 600;
/** The watchdog ends a move this long after its time. */
const LATE = 600;
/** The most elements that move for one input. Each other one cuts to its end. */
const MOST = 100;

/** The words that wash. An age that only grows is not one of them: the state
    place of a part washes in `told`, and the age of a page never does. */
const WORDS = [
  ".state:not(.load, time + .state)",
  ".readout",
  "[data-part] :is(.value, .count)",
].join();
/** A part in one of these states does not show its words. */
const NO_DATA = ["loading", "empty", "failed"]
  .map((load) => `[data-load="${load}"]`)
  .join();

/** The times are numbers of ms. */
let tokens;
/** Returns whether the stylesheet has each token. An old one can have none. */
function readTokens(root) {
  const read = (name) => getComputedStyle(root).getPropertyValue(name).trim();
  tokens = {
    fast: parseFloat(read("--m-fast")),
    base: parseFloat(read("--m-base")),
    out: read("--e-out"),
    tint: read("--tint-focal"),
  };
  return Object.values(tokens).every(
    (token) => token !== "" && !Number.isNaN(token),
  );
}

/** The moves that run, and the last move of each element. */
const running = new Set();
const last = new WeakMap();

/** Runs a move of an element, and ends the one before it. `play` returns the
    animations. `after` takes away what the move added to the page. A move that
    `waits` stands at its first frame until `go`. */
function move(element, play, after, waits = false) {
  last.get(element)?.end();
  const animations = play();
  let watchdog;
  const own = {
    animations,
    go() {
      for (const animation of animations) animation.play();
      const ends = animations.map(
        (animation) => animation.effect.getComputedTiming().endTime,
      );
      watchdog = setTimeout(own.end, Math.max(0, ...ends) + LATE);
      Promise.all(animations.map((a) => a.finished)).then(own.end, () => {});
    },
    end() {
      if (!running.delete(own)) return;
      clearTimeout(watchdog);
      after?.();
      for (const animation of animations) animation.cancel();
    },
  };
  running.add(own);
  last.set(element, own);
  if (waits) for (const animation of animations) animation.pause();
  else own.go();
  return own;
}
const endAll = () => running.forEach((own) => own.end());

/** How far a box is from the middle of the window. A box that is more than the
    height of the window outside it is out of sight. */
const farOf = ({ top, bottom }) =>
  bottom < -innerHeight || top > 2 * innerHeight
    ? Infinity
    : Math.abs(top + bottom - innerHeight) / 2;
/** Of the pairs of an item and its distance, the items that move. */
const inSight = (pairs) =>
  pairs
    .filter(([, far]) => far < Infinity)
    .sort(([, a], [, b]) => a - b)
    .slice(0, MOST)
    .map(([item]) => item);

/** The heavy rule of an item: its place on the screen, and the scale that a
    press gives to the item. */
function ruleOf(item) {
  const box = item.getBoundingClientRect();
  const [width, left, right] = [
    "width",
    "border-left-width",
    "border-right-width",
  ].map((name) => parseFloat(getComputedStyle(item).getPropertyValue(name)));
  const scale = box.width / width;
  return {
    left: box.left + left * scale,
    width: (width - left - right) * scale,
    scale,
  };
}

/** Where the rule of each list started, for the item that has it. */
const starts = new WeakMap();
/** Slide: the rule goes from the old item to the new one. */
function slide(from, to) {
  const list = to.parentElement;
  const start = ruleOf(from);
  const before = last.get(list);
  if (running.has(before)) {
    // The rule is on its way to `from`, so it goes on from where it is now.
    const { x, k } = starts.get(list);
    const left = 1 - before.animations[0].effect.getComputedTiming().progress;
    start.left += x * left * start.scale;
    start.width *= 1 + (k - 1) * left;
  }
  const end = ruleOf(to);
  const x = (start.left - end.left) / end.scale;
  const k = start.width / end.width;
  starts.set(list, { x, k });
  const play = () => {
    to.dataset.slide = "";
    const panel = document.getElementById(to.getAttribute("aria-controls"));
    const rule = to.animate(
      { transform: [`translateX(${x}px) scaleX(${k})`, "none"] },
      { duration: tokens.base, easing: tokens.out, pseudoElement: "::after" },
    );
    const fade = { duration: tokens.fast, easing: "ease-out" };
    return panel ? [rule, panel.animate({ opacity: [0, 1] }, fade)] : [rule];
  };
  move(list, play, () => delete to.dataset.slide);
}

/** The turn of a mark by its animation, in degrees. */
function turnOf(mark) {
  const { a, b } = new DOMMatrix(getComputedStyle(mark).transform);
  return (Math.atan2(b, a) * 180) / Math.PI;
}

/** Unfold: a row goes from its height now to its new one. A press during the
    move turns it round. */
function unfold(details) {
  const [summary, body] = details.children;
  const mark = summary.querySelector(".chev");
  const up = details.open && details.dataset.fold !== "close";
  const height = details.getBoundingClientRect().height;
  const shown = details.open ? getComputedStyle(body).opacity : 0;
  const turn = (turnOf(mark) + (up ? 180 : 0) + 360) % 360;
  let size;
  // A chart or a host can fill the body late. The goal is wrong then, so the
  // row goes to its full height at once.
  const sizes = new ResizeObserver(() => {
    if (body.getBoundingClientRect().height !== size) last.get(details).end();
  });
  const play = () => {
    details.open = true;
    details.dataset.fold = up ? "close" : "open";
    // The computed height has no scale of a press in it.
    const goal = up
      ? getComputedStyle(summary).height
      : `${details.getBoundingClientRect().height}px`;
    size = body.getBoundingClientRect().height;
    if (!up) sizes.observe(body);
    const time = up ? tokens.base * 0.8 : tokens.base;
    // A row that closes keeps its last frame until it is really closed.
    const timing = { duration: time, easing: tokens.out, fill: "both" };
    return [
      details.animate({ height: [`${height}px`, goal] }, timing),
      body.animate(
        { opacity: [shown, up ? 0 : 1] },
        { ...timing, easing: "ease-out" },
      ),
      mark.animate(
        { transform: [`rotate(${turn - (up ? 0 : 180)}deg)`, "rotate(0deg)"] },
        timing,
      ),
    ];
  };
  move(details, play, () => {
    sizes.disconnect();
    delete details.dataset.fold;
    if (up) details.open = false;
  });
}

/** Swap: what a choice shows comes in. */
const enter = (element) =>
  move(element, () => [
    element.animate(
      { opacity: [0, 1], transform: ["translateY(6px)", "none"] },
      { duration: tokens.base, easing: tokens.out },
    ),
  ]);

/** Sort: the rows go to their new places from where they are now. The table
    moves them in the task of this event, after it. A row that leaves the window
    moves too, so the first frame is the page before the sort. */
function sorted({ target: table }) {
  const boxOf = (row) => row.getBoundingClientRect();
  const before = [...table.tBodies[0].rows].map((row) => [row, boxOf(row)]);
  const play = () => {
    const moved = before
      .map(([row, was]) => [row, was, boxOf(row)])
      .filter(([, was, now]) => was.top !== now.top)
      .map(([row, was, now]) => [
        [row, was.top - now.top],
        Math.min(farOf(was), farOf(now)),
      ]);
    return inSight(moved).map(([row, way]) =>
      row.animate(
        { transform: [`translateY(${way}px)`, "none"] },
        { duration: tokens.base, easing: tokens.out },
      ),
    );
  };
  queueMicrotask(() => move(table, play));
}

/** Wash: a tint on the words that fades. */
function tint(element) {
  const play = () => {
    element.dataset.wash = "";
    // With no last keyframe the tint fades to the ground that is there.
    return [
      element.animate([{ offset: 0, backgroundColor: tokens.tint }], {
        duration: WASH,
        easing: "ease-in-out",
      }),
    ];
  };
  move(element, play, () => delete element.dataset.wash);
}

/** The elements that changed in this task. All of them are read before the
    first one moves, so the browser computes the page once. */
const changes = new Set();
function toTint(element) {
  if (!changes.size)
    queueMicrotask(() => {
      const shown = [...changes].filter((each) =>
        each.checkVisibility({ visibilityProperty: true }),
      );
      changes.clear();
      inSight(
        shown.map((each) => [each, farOf(each.getBoundingClientRect())]),
      ).forEach(tint);
    });
  changes.add(element);
}

/** The last words of each element, but not the words of a part with no data.
    So the first data of a part finds no words before it. */
let known;
function wash(element) {
  if (element.closest(NO_DATA)) return;
  const now = element.textContent.replace(/\s+/g, " ").trim();
  const before = known.get(element);
  known.set(element, now);
  if (before && now && before !== now) toTint(element);
}
const wordsIn = (element) => element.querySelectorAll(WORDS);

/** A part changed its state (part.js). Its words can be there from before. */
function told({ target: part, detail: { from, to } }) {
  wordsIn(part).forEach(wash);
  if (from !== "fresh" || to !== "late") return;
  const home = part.matches(".section-body") ? part.parentElement : part;
  const place = home.querySelector(":scope > .load, :scope > * > .load");
  if (place) toTint(place);
}

/** Answers what the pieces and a host changed, before the page paints. */
function changed(records) {
  const before = new Map();
  const words = new Set();
  for (const { type, target, attributeName, oldValue, addedNodes } of records) {
    if (type === "attributes") {
      if (!before.has(target)) before.set(target, [attributeName, oldValue]);
      continue;
    }
    const element = target.nodeType === 1 ? target : target.parentElement;
    words.add(element?.closest(WORDS));
    for (const node of addedNodes)
      if (node.nodeType === 1)
        for (const each of [node.closest(WORDS), ...wordsIn(node)])
          words.add(each);
  }
  words.delete(null);
  words.delete(undefined);
  words.forEach(wash);

  for (const [element, [name, old]] of before) {
    if (name === "hidden") {
      if (
        old !== null &&
        element.closest(".actionbar") &&
        element.checkVisibility()
      )
        enter(element);
      continue;
    }
    const picked = (item) => item.getAttribute(name) === "true";
    const list = element.closest(".tabs, .seg");
    if (!list || old === "true" || !picked(element)) continue;
    const from = [...list.children].find(
      (item) => before.get(item)?.[1] === "true" && !picked(item),
    );
    if (from && element.checkVisibility()) slide(from, element);
  }
}

function pressed(event) {
  // A link in a summary has an action of its own.
  const control = event.target.closest("a, button, input, label, summary");
  if (event.defaultPrevented || !control?.matches(".row > details > summary"))
    return;
  // A row with no body or no mark opens without a move.
  if (!control.nextElementSibling || !control.querySelector(".chev")) return;
  event.preventDefault();
  unfold(control.parentElement);
}

/** Turns the moves on. Returns the function that ends them and turns them off.
    Without its tokens the page is Still. */
function start(root) {
  if (!readTokens(root)) return;
  const off = new AbortController();
  const on = (target, type, listener) =>
    target.addEventListener(type, listener, { signal: off.signal });
  on(document, "click", pressed);
  on(document, "kit:sort", sorted);
  on(document, "kit:state", told);
  on(window, "beforeprint", endAll);
  // Safari on a phone shows :active only on a page that listens for a touch.
  on(document, "touchstart", () => {});
  // The words that changed while the layer was off are not a change.
  known = new WeakMap();
  wordsIn(document).forEach(wash);
  const watch = new MutationObserver(changed);
  watch.observe(document.body, {
    subtree: true,
    childList: true,
    characterData: true,
    attributeOldValue: true,
    attributeFilter: ["aria-selected", "aria-pressed", "hidden"],
  });
  return () => {
    off.abort();
    watch.disconnect();
    endAll();
  };
}

Kit.piece(":root[data-motion]", (root) => {
  if (!LEVELS.includes(root.dataset.motion)) {
    console.error(
      `data-motion="${root.dataset.motion}" is not one of: ${LEVELS.join(", ")}`,
    );
    return;
  }
  const calm = matchMedia("(prefers-reduced-motion: reduce)");
  let stop;
  const follow = () => {
    stop?.();
    stop = calm.matches ? undefined : start(root);
    // plotted.js draws with these. With `null` the page is Still.
    const detail = stop ? { move, tokens, most: MOST, NO_DATA } : null;
    root.dispatchEvent(new CustomEvent("kit:motion", { detail }));
  };
  calm.addEventListener("change", follow);
  // Each piece sets up in this task. What it writes then is not a change.
  queueMicrotask(follow);
});
})();

(() => {
"use strict";
// The data state of a part, and the age of a page. pieces/part.css has the
// markup, and the README has the contract ("Data states").

/** A shorter load shows no word. */
const WAIT = 400;
const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;

/** The sentence of each cause. A host gives a key, and never its own words. */
const CAUSES = new Map([
  ["offline", "This device is offline."],
  ["timeout", "The source did not answer in time."],
  ["access", "You do not have access to this data."],
  ["missing", "The source does not have this data."],
  ["source", "The source has a fault."],
]);
const NO_CAUSE = "The cause is not known.";

const LOADS = ["loading", "empty", "failed"];
/** Each element with a state of its own. Another value of data-load is none. */
const OWNER = ["[data-part]", ...LOADS.map((l) => `[data-load="${l}"]`)].join();
/** The values that an attribute can have: how to read one, and their forms. */
const FORMS = {
  "data-load": [
    (text) => LOADS.find((load) => load === text),
    LOADS.join(", "),
  ],
  "data-cause": [(text) => CAUSES.get(text), [...CAUSES.keys()].join(", ")],
  "data-fresh": [spanOf, "a time span such as PT15M, PT1H or P7D"],
  "data-at": [timeOf, "a time such as 2026-12-22T09:08Z"],
  datetime: [dateOf, "a date such as 2026-12-22 or 2026-12-22T08:00Z"],
};

function spanOf(text) {
  const [, count, unit, days] = /^(?:PT(\d+)([MH])|P(\d+)D)$/.exec(text) ?? [];
  if (days) return days * DAY;
  return count && count * (unit === "H" ? HOUR : MINUTE);
}

/** The number of a day on the calendar. The browser reads 30 February as a day
    of March, and here it gives undefined. */
function dayOf(text) {
  const [, year, month, day] = /^(\d{4})-(\d\d)-(\d\d)$/.exec(text) ?? [];
  const date = new Date(Date.UTC(year, month - 1, day));
  if (date.getUTCMonth() !== month - 1 || date.getUTCDate() !== +day) return;
  return date / DAY;
}

/** A time with its zone. Each other text gives undefined. */
function timeOf(text) {
  const [, day] =
    /^(.{10})T\d\d:\d\d(?::\d\d(?:\.\d+)?)?(?:Z|[+-]\d\d:\d\d)$/.exec(text) ??
    [];
  const time = dayOf(day) === undefined ? NaN : Date.parse(text);
  return Number.isNaN(time) ? undefined : time;
}

/** A date with no time is a day, and not a moment. */
function dateOf(text) {
  const [day, at] = [dayOf(text), timeOf(text)];
  return (day ?? at) === undefined ? undefined : { day, at };
}

/** Gives a function that reads an attribute of the element. A value with no
    meaning gives undefined, and one error on the console. */
function readerOf(element, name) {
  const told = new Map();
  return (attribute) => {
    const text = element.getAttribute(attribute);
    if (text === null) return undefined;
    const [parse, forms] = FORMS[attribute];
    const value = parse(text);
    if (value === undefined && told.get(attribute) !== text)
      console.error(`${name}: ${attribute}="${text}" is not one of: ${forms}`);
    told.set(attribute, value === undefined ? text : null);
    return value;
  };
}

/** "12 min old". The words change where the smaller unit has no more use. */
function ageOf(ms) {
  const minutes = Math.floor(ms / MINUTE);
  const hours = Math.floor(ms / HOUR);
  const days = Math.floor(ms / DAY);
  const [month, year] = [365.25 / 12, 365.25];
  if (minutes < 1) return "<1 min old";
  if (minutes < 60) return `${minutes} min old`;
  if (hours < 48) return `${hours} h old`;
  if (days <= 60) return `${days} days old`;
  if (days < 2 * year) return `${Math.floor(days / month)} months old`;
  return `${Math.floor(days / year)} years old`;
}

/** The age of a day, on the calendar of the reader. */
function daysSince(day) {
  const now = new Date();
  const today = Date.UTC(now.getFullYear(), now.getMonth(), now.getDate());
  return today / DAY - day;
}

const two = (number) => String(number).padStart(2, "0");
/** The time on the clock of the reader, such as "09:08". */
function clockOf(ms) {
  const date = new Date(ms);
  return `${two(date.getHours())}:${two(date.getMinutes())}`;
}

/** Calls each function now, again each minute, and when the page shows again:
    the timers stand still while a device sleeps. */
const ticks = [];
function eachMinute(tell) {
  if (!ticks.length) {
    const all = () => ticks.forEach((tick) => tick());
    setInterval(all, MINUTE);
    document.addEventListener("visibilitychange", () => {
      if (!document.hidden) all();
    });
    addEventListener("pageshow", all);
  }
  ticks.push(tell);
  tell();
}

function placeOf(className) {
  const place = document.createElement("span");
  place.className = className;
  place.setAttribute("role", "status");
  return place;
}

/** The date of the age that a place shows. */
const dates = new WeakMap();
/** Writes a state and its words. `more` is for assistive technology only, and
    `date` is the date of an age. */
function say(place, state, words = "", more = "", date = undefined) {
  const same = (place.dataset.state ?? "") === state;
  const grows = same && date !== undefined && dates.get(place) === date;
  dates.set(place, date);
  if (same && place.textContent === words + more) return;
  // An age that only grows is not said again.
  place.setAttribute("aria-live", grows ? "off" : "polite");
  if (state) place.dataset.state = state;
  else delete place.dataset.state;
  place.textContent = words;
  if (!more) return;
  const rest = document.createElement("span");
  rest.textContent = more;
  place.append(rest);
}

const textOf = (element) =>
  element?.textContent.replace(/\s+/g, " ").trim() ?? "";

/** The parts of the page, each with the function that shows its state. */
const parts = new Map();
let watch;
/** One observer has all the parts. `update` gets each value that data-load had
    since the last call, so it can count two changes of one moment. */
function watchPart(part, update) {
  watch ??= new MutationObserver((records) => {
    const loads = new Map();
    for (const { target, attributeName, oldValue } of records) {
      if (!loads.has(target)) loads.set(target, []);
      if (attributeName === "data-load") loads.get(target).push(oldValue);
    }
    // The first old value is the one that the part knows.
    for (const [target, old] of loads) parts.get(target)(old.slice(1));
  });
  parts.set(part, update);
  watch.observe(part, {
    attributeFilter: "load at fresh cause retry"
      .split(" ")
      .map((name) => `data-${name}`),
    attributeOldValue: true,
  });
}

Kit.piece("[data-part]", (part) => {
  const read = readerOf(part, `Part "${part.dataset.part}"`);
  /** The elements of this part, and not of an element with a state in it. */
  const all = (selector) =>
    [...part.querySelectorAll(selector)].filter(
      (element) => element.closest(OWNER) === part,
    );
  const own = (selector) => all(selector)[0];
  /** A drawing that keeps its place. A tab and a row can be closed. */
  const frame = (selector) =>
    all(selector).find(
      (element) => !part.contains(element.closest(".board, .rows")),
    );
  /** Puts a message in a board where it shows with each tab. */
  const toBoard = (board, message) =>
    board.insertBefore(message, board.querySelector(":scope > section"));
  const place = placeOf("state load");
  const home = part.matches(".section-body") ? part.parentElement : part;
  const line = home.querySelector(
    ":scope > :is(.source, .readout, .section-head)",
  );
  // The script of the board writes the text of its readout.
  if (line?.matches(".readout")) line.after(place);
  else (line ?? part).append(place);

  const note = document.createElement("div");
  const why = document.createElement("p");
  const again = document.createElement("button");
  note.className = "fail";
  again.className = "btn";
  again.type = "button";
  again.textContent = "Try again";
  note.append(why);

  function focusPart() {
    if (!part.hasAttribute("tabindex")) part.tabIndex = -1;
    part.focus({ preventScroll: true });
  }
  again.addEventListener("click", () => {
    // The button goes when the host starts to load.
    focusPart();
    part.dispatchEvent(new CustomEvent("kit:retry", { bubbles: true }));
  });

  /** The caption, the title or the heading of the part. */
  function nameOf() {
    const title = part.matches(".figure") && [own("caption"), own(".claim")];
    const heading = part.closest(".section")?.querySelector("h2");
    return (
      [...(title || []), heading].map(textOf).find(Boolean) ?? part.dataset.part
    );
  }

  /** Puts the note where the data stood. */
  function open() {
    if (part.contains(note)) return;
    const drawn = frame(".chart") ?? frame(".stats");
    const board = part.matches(".board") ? part : own(".board");
    if (drawn) drawn.append(note);
    else if (board) toBoard(board, note);
    else if (line?.matches(".source")) line.before(note);
    else (part.querySelector(":scope > .section-body") ?? part).prepend(note);
  }
  /** Takes the note or its button away. The focus in it goes to the part. */
  function take(element) {
    if (element.contains(document.activeElement)) focusPart();
    element.remove();
  }

  /** The value of data-load before this one, and the failures in a row. */
  let before;
  let tries = 0;
  function count(load) {
    if (load === "failed") tries += before === "failed" ? 0 : 1;
    else if (load !== "loading") tries = 0;
    before = load;
  }

  /** What the page shows for each state. */
  const show = {
    loading(from) {
      if (from === "loading") return;
      say(place, "");
      timer = setTimeout(() => say(place, "loading", "Loading"), WAIT);
    },
    empty() {
      say(place, "");
      // An empty chart keeps its frame, and the sentence stands in it.
      const sentence = own(".why");
      const board = sentence?.closest(".board");
      if (!sentence) return;
      if (frame(".chart")) frame(".chart").append(sentence);
      else if (part.contains(board)) toBoard(board, sentence);
    },
    failed() {
      why.textContent = read("data-cause") ?? NO_CAUSE;
      again.setAttribute("aria-label", `Try again: ${nameOf()}`);
      if (!part.hasAttribute("data-retry")) take(again);
      else if (!again.isConnected) note.append(again);
      open();
      say(
        place,
        "failed",
        `Did not load${tries > 1 ? `, ${tries} tries` : ""}`,
      );
    },
    late: (from, at) =>
      say(
        place,
        "late",
        ageOf(Date.now() - at),
        `, last update ${clockOf(at)}`,
        at,
      ),
    fresh: () => say(place, ""),
  };

  let was;
  let timer;
  function update(between = []) {
    for (const each of [...between, part.dataset.load]) count(each);
    const load = read("data-load");
    const [at, fresh] = [read("data-at"), read("data-fresh")];
    const late = Date.now() - at > fresh;
    const state = load ?? (late ? "late" : "fresh");
    const from = was;
    was = state;
    if (state !== "loading") clearTimeout(timer);
    if (state !== "failed") take(note);
    show[state](from, at);
    if (from && from !== state)
      part.dispatchEvent(
        new CustomEvent("kit:state", {
          bubbles: true,
          detail: { from, to: state },
        }),
      );
  }
  watchPart(part, update);
  eachMinute(update);
});

// From one day on, the age of a page stands after its date.
Kit.piece("time[datetime][data-fresh]", (time) => {
  const read = readerOf(time, `Time "${textOf(time)}"`);
  const place = placeOf("state");
  time.after(" ", place);
  eachMinute(() => {
    const { day, at } = read("datetime") ?? {};
    const days = daysSince(day);
    const old = day === undefined ? Date.now() - at : days * DAY;
    const state = old > read("data-fresh") ? "late" : "";
    const words = days === 1 ? "1 day old" : ageOf(old);
    if (old >= DAY) say(place, state, words, "", day ?? at);
    else say(place, "");
  });
});
})();

(() => {
"use strict";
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
})();

(() => {
"use strict";
// Scrub: a chart answers a finger, a pointer and the arrow keys with the
// numbers of its table. README.md, "Touch", has the rules. pieces/scrub.css has
// the parts of an answer.

/** A press that moves farther than this is a drag. */
const DRAG = 6;
/** The room between the hair and the box, and between the parts of the box. */
const GAP = 10;
const SPACE = 12;
/** The height of a line of the box, and the room at its sides. */
const LINE = 18;
const PAD = 8;
/** The side of the mark of a series in the box. */
const MARK = 8;
/** The room between the box and a mark of its row. */
const NEAR = 4;
/** The radius of a ring around a point, and of one with no point in it. */
const RING = [8, 4];

const known = Number.isFinite;
const textOf = (element) => element.textContent.replace(/\s+/g, " ").trim();
const boxOf = (element) => {
  const { x, y, width, height } = element.getBBox();
  return { x0: x, x1: x + width, y0: y, y1: y + height };
};
const meet = (a, b) => a.x0 < b.x1 && b.x0 < a.x1 && a.y0 < b.y1 && b.y0 < a.y1;
const panelsOf = (places) => places.panels?.length ?? 1;
const nearest = (places, at) => {
  const far = places.map((place) => Math.abs(place - at));
  return far.indexOf(Math.min(...far));
};

/** The rows with the name and the date of `row`, by their index. */
const twinsOf = (rows, { name, at }) =>
  [...rows.keys()].filter(
    (i) => rows[i].name === name && Object.is(rows[i].at, at),
  );
/** What finds row `i` again in a new drawing: its name, its date, and its place
    among the rows that have both. */
const keyOf = (rows, i) => {
  const { name, at } = rows[i];
  return { name, at, nth: twinsOf(rows, rows[i]).indexOf(i) };
};

/** What an answer says after the name of its row, the focal series first. A
    part is a series: `name`, the text of its column head as the author wrote it,
    and `text`, the text of its cell. `more` is the range, which the focal series
    has. */
function partsOf({ data, places }, i) {
  const row = data.rows[i];
  const [low, high] = row.endTexts;
  return [...row.texts.keys()]
    .sort((a, b) => (b === data.focal) - (a === data.focal))
    .map((k) => {
      const gap = !known(row.values[k]);
      const bare = places.down || (gap && row.texts.length === 1);
      return {
        gap,
        name: bare ? "" : data.names[k],
        role: bare ? "" : places.role?.(i, k),
        text: places.text?.(i, k) ?? row.texts[k],
        more:
          k === data.focal && row.ends.some(known)
            ? `range ${low} to ${high}`
            : "",
      };
    });
}
const wordsOf = ({ name, text, more }) =>
  [[name, text].filter(Boolean).join(" "), more]
    .filter(Boolean)
    .join(" \u00b7 ");

/** Writes the lines of a box around its place (0, 0). */
function writeBox(plot, lines) {
  const group = plot.add(plot.svg, "g", { class: "scrub" });
  const frame = plot.add(group, "rect", { class: "scrub-box", x: 0, y: 0 });
  const write = (part, x, y) => {
    const { role, name, text, gap, more, inset, title } = part;
    if (role)
      plot.add(group, "rect", {
        class: "scrub-mark",
        "data-role": role,
        x,
        y: y - 9,
        width: MARK,
        height: MARK,
      });
    const from = role || inset ? x + MARK + 6 : x;
    const kind = { class: title ? "scrub-name" : "scrub-part", x: from, y };
    const words = plot.add(group, "text", kind, title ?? (name && `${name} `));
    if (text)
      plot.add(
        words,
        "tspan",
        { class: gap ? "scrub-gap" : "scrub-number" },
        text,
      );
    if (more) words.append(text ? ` \u00b7 ${more}` : more);
    return from + words.getBBox().width;
  };
  const ends = lines.map((line, n) =>
    line.reduce((x, part) => write(part, x, 18 + LINE * n) + SPACE, PAD),
  );
  const [w, h] = [Math.max(...ends) - SPACE + PAD, 8 + LINE * lines.length];
  frame.setAttribute("width", w.toFixed(2));
  frame.setAttribute("height", h);
  return { group, w, h };
}

/** The lines of a box in `room` px, with a break between two words. A number
    stays beside the last word of its name if it fits there. */
function wrap(plot, title, parts, room) {
  // One px is for the sum of the rounded widths.
  const inner = room - 2 * PAD - 1;
  const lines = plot
    .lines("scrub-name", title, inner)
    .map((words) => [{ title: words }]);
  for (const { role, gap, name, text, more } of parts) {
    const wide = inner - (role ? MARK + 6 : 0);
    const kind = gap ? "scrub-gap" : "scrub-number";
    const own = name
      ? plot.lines("scrub-part", name, wide).map((words) => ({ name: words }))
      : [];
    const last = own.at(-1);
    const beside =
      last &&
      plot.width("scrub-part", `${last.name}\u00a0`) + plot.width(kind, text) <=
        wide;
    if (beside) Object.assign(last, { text, gap });
    else
      for (const words of plot.lines(kind, text, wide))
        own.push({ text: words, gap });
    if (more)
      for (const words of plot.lines("scrub-part", more, wide))
        own.push({ more: words });
    // A later line starts under the first letter of the name.
    own.forEach((line, n) =>
      lines.push([{ ...line, [n ? "inset" : "role"]: role }]),
    );
  }
  return lines;
}

/** Puts a box beside the hair at `x`, in the room of the panel. It never covers
    `own`, the marks of its row. From the forms and the sides that stay in the
    drawing, it takes the first one that covers no other text, or the fewest.
    With no such form, the box moves into the drawing and can stand on the hair.
    Returns the box and the texts that it covers. */
function drawBox(plot, x, room, own, title, parts) {
  const texts = [...plot.text.children].map((element) => {
    // A line of text is higher than its letters.
    const box = boxOf(element);
    return { element, ...box, y0: box.y0 + 3, y1: box.y1 - 3 };
  });
  const head = { title };
  const apart = parts.flatMap(({ more, ...part }) =>
    more ? [[part], [{ more, inset: part.role }]] : [[part]],
  );
  const forms = [
    [[head, ...parts]],
    [[head], ...parts.map((part) => [part])],
    [[head], ...apart],
  ].slice(0, parts.length ? 3 : 1);
  /** The box with these lines at one side, and `from`, its edge at the hair. */
  const place = (side, lines) => {
    const { group, w, h } = writeBox(plot, lines);
    const low = Math.max(0, Math.floor(plot.H - h) - 1);
    const y0 = Math.min(Math.round(room.y0), low) + 0.5;
    const at = (from) => {
      const x0 = side > 0 ? from : from - w;
      return { x0, x1: x0 + w, y0, y1: y0 + h };
    };
    let from = x + side * GAP;
    // The far edge of each mark that it meets, and then again.
    for (let mark; (mark = own.find((each) => meet(at(from), each)));)
      from = side > 0 ? mark.x1 + NEAR : mark.x0 - NEAR;
    const box = at(from);
    const under = texts.filter((text) => meet(box, text));
    const cost =
      under.length + (box.x0 < room.x0 || box.x1 > room.x1 ? 100 : 0);
    const out = Math.max(0, -box.x0) + Math.max(0, box.x1 - plot.W);
    return { group, box, w, from, under, cost, out };
  };
  const tries = forms.flatMap((lines) =>
    [1, -1].map((side) => place(side, lines)),
  );
  // The last form has the room of the wider side. A mark of the row can take a
  // part of that room, and then the lines break again.
  const side = x > plot.W / 2 ? -1 : 1;
  for (let from = x + side * GAP; ;) {
    const wide = side > 0 ? plot.W - from : from;
    const last = place(side, wrap(plot, title, parts, wide));
    if (!last.out || side * (last.from - from) <= 0) {
      tries.push(last);
      break;
    }
    last.group.remove();
    from = last.from;
  }

  const inside = tries.filter(({ out }) => !out);
  const [best] = inside.length
    ? inside.sort((a, b) => a.cost - b.cost)
    : tries.sort((a, b) => a.out - b.out);
  for (const { group } of tries) if (group !== best.group) group.remove();
  const { box, w } = best;
  if (best.out) {
    box.x0 = Math.min(Math.max(box.x0, 0), plot.W - w);
    box.x1 = box.x0 + w;
    best.under = texts.filter((text) => meet(box, text));
  }
  best.group.setAttribute(
    "transform",
    `translate(${box.x0.toFixed(2)} ${box.y0})`,
  );
  return best.under;
}

/** Draws the answer of row `i`. Returns its words, and the function that takes
    it away. */
function drawAnswer(chart, drawn, i, panel) {
  const undo = [];
  const clear = () => undo.forEach((back) => back());
  try {
    return { words: putAnswer(chart, drawn, i, panel, undo), clear };
  } catch (error) {
    clear();
    throw error;
  }
}

/** Draws the answer of row `i` and returns its words. `undo` gets a function for
    each change. */
function putAnswer(chart, drawn, i, panel, undo) {
  const { plot, data, places } = drawn;
  const { at, marks = [], points = [] } = places.rows[i];
  const keep = (element) => undo.push(() => element.remove());
  const mark = (element, key) => {
    element.dataset[key] = "";
    undo.push(() => delete element.dataset[key]);
  };

  mark(chart, "scrub");
  for (const element of [...marks, ...points.map((point) => point.mark)])
    if (element) mark(element, "own");
  const own = marks.map(boxOf);
  for (const { x, y, role, mark: point } of points) {
    const r = RING[point ? 0 : 1];
    const ring = plot.add(plot.marks, "circle", {
      class: "ring",
      "data-role": role,
      cx: x,
      cy: y,
      r,
    });
    point?.before(ring);
    keep(ring);
    own.push({ x0: x - r - 1, x1: x + r + 1, y0: y - r - 1, y1: y + r + 1 });
  }

  const texts = [...plot.text.children].map((element) => ({
    element,
    ...boxOf(element),
  }));
  const panels = places.panels ?? [
    { x: 0, width: plot.W, y0: 0, y1: plot.floor },
  ];
  const hair = (left) => Math.round(left + at - 0.5) + 0.5;
  if (!places.down)
    for (const { x: left, y0, y1 } of panels) {
      const x = hair(left);
      // The hair stops at a text, so each text keeps the ground around it.
      const stops = texts
        .filter((box) => meet(box, { x0: x - 3, x1: x + 3, y0, y1 }))
        .sort((a, b) => a.y0 - b.y0);
      let path = "";
      let from = y0;
      for (const box of [...stops, { y0: y1, y1 }]) {
        if (box.element?.matches(".value")) own.push(box);
        if (box.y0 > from)
          path += `M${x} ${from.toFixed(2)}V${box.y0.toFixed(2)}`;
        from = Math.max(from, box.y1 + 3);
      }
      keep(plot.add(plot.grid, "path", { class: "hair", d: path }));
    }

  const parts = partsOf(drawn, i);
  const { name } = data.rows[i];
  panels.forEach(({ value }, k) => {
    if (!value) return;
    const was = [value.textContent, value.getAttribute("class")];
    const put = (text, kind) => {
      value.textContent = text;
      value.setAttribute("class", kind);
    };
    put(places.text(i, k), known(data.rows[i].values[k]) ? "value" : "gap");
    undo.push(() => put(...was));
  });
  if (!places.down) {
    const { x: left, width, y0 } = panels[panel];
    const room = { x0: left, x1: left + width, y0 };
    // The heads of the panels have the numbers.
    const shown = places.panels ? [] : parts;
    undo.push(() => {
      for (const box of plot.svg.querySelectorAll(".scrub")) box.remove();
    });
    const under = drawBox(plot, hair(left), room, own, name, shown);
    // A text that shows in part can be read as another number. Its leader has
    // nothing to point from then.
    for (const { element } of under)
      for (const hidden of [element, plot.leaders.get(element)])
        if (hidden) mark(hidden, "under");
  }

  return [name, ...parts.map(wordsOf)].join(" \u00b7 ");
}

// The page has one answer at a time, so one piece has the charts of the page.
Kit.piece("body", (body) => {
  /** The last drawing of each chart: the detail of its kit:draw. */
  const drawings = new WeakMap();
  /** The answer of the page: `{ chart, i, key, panel, held, clear }`. `held` is
      false for a peek, and else "pointer" or "keys". */
  let answer = null;
  /** The pointer that is down on a plot, from its `id` and `type` to its lift.
      `before` is the answer at its start. `drag` says that it changes the
      answer, and `ended` that it changes nothing more. */
  let press = null;
  const voice = document.createElement("p");
  voice.className = "chart-status";
  voice.setAttribute("role", "status");
  voice.setAttribute("aria-live", "polite");

  function release() {
    answer?.clear();
    answer = null;
    say("");
  }
  function say(words) {
    if (voice.textContent !== words) voice.textContent = words;
  }
  function show(chart, i, panel, held) {
    const same = answer?.chart === chart && answer.held === held;
    if (same && answer.i === i && answer.panel === panel) return;
    answer?.clear();
    answer = null;
    let words = "";
    try {
      const drawn = drawings.get(chart);
      const made = drawAnswer(chart, drawn, i, panel);
      const key = keyOf(drawn.data.rows, i);
      answer = { chart, i, key, panel, held, clear: made.clear };
      if (held) words = made.words;
    } finally {
      say(words);
    }
  }
  /** Shows an earlier answer in the last drawing of its chart, or none when that
      drawing does not have the row. */
  function showAgain(earlier) {
    const { chart, key, panel, held } = earlier ?? {};
    const { data, places, paper } = drawings.get(chart) ?? {};
    const rows = places && !paper ? data.rows : [];
    const i = twinsOf(rows, key ?? {})[key?.nth];
    if (i === undefined) release();
    // A new drawing can have fewer panels.
    else show(chart, i, Math.min(panel, panelsOf(places) - 1), held);
  }

  /** Ends the press with no tap. A drag gives back the answer before it. */
  function end() {
    const { drag, before } = press;
    Object.assign(press, { drag: false, ended: true });
    if (drag) showAgain(before);
  }

  /** The row at a pointer. A drag stays in the panel in which it started. */
  function placeOf(chart, event, from) {
    const { plot, places } = drawings.get(chart);
    const box = plot.svg.getBoundingClientRect();
    const [x, y] = [event.clientX - box.left, event.clientY - box.top].map(
      (px) => (px * plot.W) / box.width,
    );
    const ats = places.rows.map((row) => row.at);
    if (places.down) return { i: nearest(ats, y), panel: 0 };
    if (!places.panels) return { i: nearest(ats, x), panel: 0 };
    const off = (at, start, end) => Math.max(start - at, 0, at - end);
    const far = places.panels.map((each) =>
      Math.hypot(
        off(x, each.x, each.x + each.width),
        off(y, each.top, each.y1),
      ),
    );
    const near = from ?? far.indexOf(Math.min(...far));
    const panel = Math.min(near, far.length - 1);
    return { i: nearest(ats, x - places.panels[panel].x), panel };
  }

  function bind(chart, area) {
    area.tabIndex = 0;
    area.setAttribute("role", "group");
    const ready = () => Boolean(drawings.get(chart).places);
    const mine = () => answer?.chart === chart;
    const own = (event) =>
      press?.chart === chart && press.id === event.pointerId;

    area.addEventListener("pointerdown", (event) => {
      const { pointerId: id, pointerType: type, clientX, clientY } = event;
      if (press) {
        end();
        // Two fingers are a gesture of the browser. A new first pointer of the
        // same type shows that the page did not get the lift.
        if (!event.isPrimary || type !== press.type) return;
        press = null;
      }
      if (!ready() || !event.isPrimary || event.button) return;
      area.setPointerCapture(id);
      const { panel } = placeOf(chart, event);
      press = { chart, id, type, clientX, clientY, panel, before: answer };
    });
    area.addEventListener("pointermove", (event) => {
      const mouse = event.pointerType === "mouse";
      // The page did not get the lift of this mouse.
      if (press?.id === event.pointerId && mouse && !event.buttons)
        press = null;
      if (!ready()) return;
      if (!press) {
        // A held answer stays, in this chart and in each other one.
        if (event.pointerType === "touch" || answer?.held) return;
        const { i, panel } = placeOf(chart, event);
        show(chart, i, panel, false);
        return;
      }
      if (!own(event) || press.ended) return;
      if (!press.drag) {
        const [dx, dy] = ["clientX", "clientY"].map((key) =>
          Math.abs(event[key] - press[key]),
        );
        if (Math.max(dx, dy) <= DRAG) return;
        // The browser scrolls the page with a finger or a pen that goes up or
        // down.
        if (!mouse && dy >= dx) return end();
        press.drag = true;
      }
      const { i, panel } = placeOf(chart, event, press.panel);
      show(chart, i, panel, "pointer");
    });
    area.addEventListener("pointerup", (event) => {
      if (!own(event)) return;
      if (press.drag || press.ended || !ready()) return;
      const { i, panel } = placeOf(chart, event, press.panel);
      if (mine() && answer.held && answer.i === i) release();
      else show(chart, i, panel, "pointer");
    });
    area.addEventListener("pointerleave", () => {
      if (mine() && !answer.held) release();
    });

    area.addEventListener("keydown", (event) => {
      if (event.ctrlKey || event.metaKey || event.altKey || !ready()) return;
      const { places } = drawings.get(chart);
      const last = places.rows.length - 1;
      const at = mine() ? answer.i : null;
      const [on, back] = places.down
        ? ["ArrowDown", "ArrowUp"]
        : ["ArrowRight", "ArrowLeft"];
      const to = {
        [on]: at === null ? 0 : Math.min(last, at + 1),
        [back]: at === null ? last : Math.max(0, at - 1),
        Home: 0,
        End: last,
      }[event.key];
      if (to === undefined) return;
      // At an end, the arrow that goes on scrolls the page.
      const stays = event.key.startsWith("Arrow") && to === at;
      if (!stays) event.preventDefault();
      show(chart, to, mine() ? answer.panel : 0, "keys");
    });
    area.addEventListener("blur", () => {
      // A window that loses the focus keeps the plot as its active element.
      if (document.activeElement === area) return;
      const { before } = press ?? {};
      if (before?.chart === chart && before.held === "keys")
        press.before = null;
      if (mine() && answer.held === "keys") release();
    });
  }

  function drawn({ target: chart, detail }) {
    const { places, paper } = detail;
    const area = chart.querySelector(".chart-plot");
    const first = places && !area.hasAttribute("tabindex");
    drawings.set(chart, detail);
    if (first) {
      bind(chart, area);
      // An event of a chart that is out of the page does not reach the document.
      chart.addEventListener("kit:draw", (event) => {
        if (!chart.isConnected) drawn(event);
      });
    }
    if (places && !voice.isConnected) body.append(voice);
    // A plot with no touch has no role, so it takes no label.
    const claim = chart.closest(".figure")?.querySelector(".claim");
    if (area.hasAttribute("role"))
      area.setAttribute(
        "aria-label",
        textOf(claim ?? chart.querySelector("caption") ?? chart),
      );
    // With its rows gone, an answer does not come back.
    if ((!places || paper) && press?.before?.chart === chart)
      press.before = null;
    if (answer?.chart !== chart) return;
    const was = answer;
    answer.clear();
    answer = null;
    showAgain(was);
  }
  document.addEventListener("kit:draw", drawn);
  for (const type of ["pointercancel", "lostpointercapture"])
    document.addEventListener(type, (event) => {
      // After a lift, the press is gone.
      if (press?.id !== event.pointerId) return;
      end();
      press = null;
    });
  document.addEventListener("pointerup", (event) => {
    const { ended } = press ?? {};
    if (press?.id === event.pointerId) press = null;
    // The lift of a scroll or of a second finger is no tap outside.
    if (press || ended || !event.isPrimary || event.button) return;
    if (answer?.held && !answer.chart.contains(event.target)) release();
  });
  document.addEventListener("keydown", (event) => {
    if (event.key !== "Escape" || event.defaultPrevented || !answer?.held)
      return;
    event.preventDefault();
    if (press?.drag) {
      press.before = null;
      end();
    } else release();
  });
});
})();

(() => {
"use strict";
// Segmented: one button of the group is pressed.
Kit.piece(".seg", (group) => {
  group.addEventListener("click", ({ target }) => {
    const pressed = target.closest("button");
    if (!pressed || pressed.getAttribute("aria-pressed") === "true") return;
    for (const button of group.querySelectorAll("button"))
      button.setAttribute("aria-pressed", String(button === pressed));
    group.dispatchEvent(new Event("change", { bubbles: true }));
  });
});
})();

(() => {
"use strict";
// A table with a bar beside each number, and a table that sorts.
// pieces/table-bars.css has the markup.
const NS = "http://www.w3.org/2000/svg";

const textOf = (element) => element.textContent.replace(/\s+/g, " ").trim();
/** "1,234", "92%" and a minus sign give a number. Other words give NaN. */
const numberOf = (cell) =>
  parseFloat(textOf(cell).replaceAll(",", "").replace("−", "-"));
const known = Number.isFinite;
const headsOf = (table) => [...table.tHead.rows[0].cells];
const rowsOf = (table) => [...table.tBodies[0].rows];

Kit.piece("table[data-bars]", (table) => {
  const rows = rowsOf(table);
  const focal = rows.some((row) => "focal" in row.dataset);
  headsOf(table).forEach((head, k) => {
    if (!("bar" in head.dataset)) return;
    const values = rows.map((row) => numberOf(row.cells[k]));
    const max = Math.max(...values.filter(known));
    // An error on the console is a fault of the page checks.
    if (!known(max) || values.some((value) => value < 0)) {
      console.error(`Bars of "${textOf(head)}": no number, or one under zero`);
      return;
    }
    rows.forEach((row, i) => {
      if (!known(values[i])) {
        row.cells[k].classList.add("gap");
        return;
      }
      const svg = document.createElementNS(NS, "svg");
      const bar = document.createElementNS(NS, "rect");
      svg.setAttribute("class", "cell-bar");
      svg.setAttribute("aria-hidden", "true");
      bar.setAttribute("class", "bar");
      bar.setAttribute("width", `${(values[i] / (max || 1)) * 100}%`);
      bar.setAttribute("height", "100%");
      bar.dataset.role = !focal || "focal" in row.dataset ? "focal" : "ink";
      svg.append(bar);
      row.cells[k].append(svg);
    });
  });
});

Kit.piece("table[data-sort]", (table) => {
  if (table.classList.contains("stack")) {
    console.error("data-sort on a table.stack, which hides its head");
    return;
  }
  const heads = headsOf(table);
  // Each sort starts from the order of the author.
  const rows = rowsOf(table);
  // The mark of a head shows the order. A screen reader hears it from here.
  const status = document.createElement("p");
  status.className = "sort-status";
  status.setAttribute("role", "status");
  status.setAttribute("aria-live", "polite");
  (table.closest(".table-wrap") ?? table).after(status);
  heads.forEach((head, k) => {
    const name = textOf(head);
    const numeric = rows.some((row) => row.cells[k].classList.contains("num"));
    const button = document.createElement("button");
    button.type = "button";
    button.className = "sort";
    button.append(name);
    head.replaceChildren(button);
    button.addEventListener("click", () => {
      const was = head.getAttribute("aria-sort");
      const up = was ? was !== "ascending" : !numeric;
      const turn = up ? 1 : -1;
      const byNumber = (a, b) => {
        const [x, y] = [a, b].map((row) => numberOf(row.cells[k]));
        // A row with no number is last in both orders.
        return known(x) && known(y) ? turn * (x - y) : known(y) - known(x);
      };
      const byText = (a, b) =>
        turn *
        textOf(a.cells[k]).localeCompare(textOf(b.cells[k]), "en", {
          numeric: true,
        });
      // motion.js reads the places of the rows here, before they move.
      table.dispatchEvent(new Event("kit:sort", { bubbles: true }));
      table.tBodies[0].append(...rows.toSorted(numeric ? byNumber : byText));
      for (const each of heads) each.removeAttribute("aria-sort");
      head.setAttribute("aria-sort", up ? "ascending" : "descending");
      const order = numeric
        ? `${up ? "smallest" : "largest"} first`
        : up
          ? "A to Z"
          : "Z to A";
      status.textContent = `Sorted by ${name}, ${order}.`;
    });
  });
});
})();

(() => {
"use strict";
// A board: its tabs, and the filter of its rows. pieces/tabs.css has the markup.
// A board with no filter bar has its tabs only.

/** A section with no id gets one, so its tab can name it. */
let made = 0;

/** Text in one line and in small letters: a title can wrap in the source. */
const plain = (text) => text.replace(/\s+/g, " ").trim().toLowerCase();

/** What a control of the filter bar asks for. An empty text asks for nothing. */
function askOf(control) {
  if (control.matches(".seg"))
    return control.querySelector('[aria-pressed="true"]').value;
  if (control.type === "checkbox") return control.checked ? control.value : "";
  return plain(control.value);
}

function matches(row, key, value) {
  if (key !== "text") return row.dataset[key] === value;
  const [id, title] = [".row-id", ".row-title"].map(
    (part) => row.querySelector(part)?.textContent ?? "",
  );
  return plain(`${id} ${title}`).includes(value);
}

/** The rows of a section. An empty part can still have the rows of its frame. */
const rowsOf = (panel) =>
  panel.closest('[data-load="empty"]')
    ? []
    : [...panel.querySelectorAll(".row")];

/** The tab of one section, made from its heading. */
function tabOf(panel) {
  const heading = panel.querySelector("h3");
  if (!panel.id) panel.id = `board-panel-${(made += 1)}`;
  const tab = document.createElement("button");
  const count = document.createElement("span");
  tab.type = "button";
  tab.id = `${panel.id}-tab`;
  tab.setAttribute("role", "tab");
  tab.setAttribute("aria-controls", panel.id);
  count.className = "count";
  tab.append(heading.textContent.trim());
  // Only a panel with a list of rows has a count.
  if (panel.querySelector(".rows")) tab.append(" ", count);
  heading.hidden = true;
  panel.setAttribute("role", "tabpanel");
  panel.setAttribute("aria-labelledby", tab.id);
  const rows = rowsOf(panel);
  return { panel, tab, count, rows, empty: panel.querySelector(".empty") };
}

Kit.piece(".board", (board) => {
  const list = board.querySelector(".tabs");
  const bar = board.querySelector(".filterbar");
  const readout = board.querySelector(".readout");
  const controls = bar ? [...bar.querySelectorAll("[data-filter]")] : [];
  const parts = [...board.querySelectorAll(":scope > section")].map(tabOf);
  let selected = parts[0];

  function tell() {
    const total = selected.rows.length;
    const shown = selected.rows.filter((row) => !row.hidden).length;
    readout.textContent = controls.some(askOf)
      ? `${shown} of ${total} rows ${shown === 1 ? "matches" : "match"}.`
      : total === 1
        ? "The 1 row shows."
        : `All ${total} rows show.`;
  }

  function filter() {
    const asked = controls
      .map((control) => [control.dataset.filter, askOf(control)])
      .filter(([, value]) => value);
    for (const { rows, count, empty } of parts) {
      let shown = 0;
      for (const row of rows) {
        row.hidden = !asked.every(([key, value]) => matches(row, key, value));
        if (!row.hidden) shown += 1;
      }
      count.textContent = asked.length
        ? `${shown} of ${rows.length}`
        : rows.length;
      if (empty) empty.hidden = shown > 0 || !rows.length;
    }
    // The readout is empty until the reader sets a filter.
    if (readout && (asked.length || readout.textContent)) tell();
  }

  function select(part) {
    selected = part;
    for (const { panel, tab } of parts) {
      const on = tab === part.tab;
      tab.setAttribute("aria-selected", String(on));
      tab.tabIndex = on ? 0 : -1;
      panel.hidden = !on;
    }
    // Only the row scrolls, and the end of the tab before stays in view.
    list.scrollLeft = part.tab.offsetLeft - list.offsetLeft - 32;
    if (readout?.textContent) tell();
  }

  function clear() {
    for (const control of controls)
      if (control.matches(".seg"))
        control.querySelector('button[value=""]').click();
      else if (control.type === "checkbox") control.checked = false;
      else control.value = "";
    filter();
    // The button that had the focus is gone.
    selected.tab.focus({ preventScroll: true });
  }

  list.append(...parts.map(({ tab }) => tab));
  parts.forEach((part, i) => {
    part.tab.addEventListener("click", () => select(part));
    part.tab.addEventListener("keydown", (event) => {
      if (event.altKey || event.ctrlKey || event.metaKey || event.shiftKey)
        return;
      const to = {
        ArrowRight: (i + 1) % parts.length,
        ArrowLeft: i - 1,
        Home: 0,
        End: -1,
      }[event.key];
      if (to === undefined) return;
      event.preventDefault();
      select(parts.at(to));
      parts.at(to).tab.focus({ preventScroll: true });
    });
    part.empty?.querySelector("button")?.addEventListener("click", clear);
  });
  // A segmented control sends `change`. A field and a toggle send `input`.
  bar?.addEventListener("input", filter);
  for (const control of controls)
    if (control.matches(".seg")) control.addEventListener("change", filter);

  // A host can write other rows while the part of the board loads.
  document.addEventListener("kit:state", ({ target }) => {
    if (!target.contains(board)) return;
    for (const part of parts) part.rows = rowsOf(part.panel);
    filter();
  });

  list.hidden = false;
  if (bar) bar.hidden = false;
  select(selected);
  // A browser can keep what the reader typed when the page loads again.
  filter();
});
})();
