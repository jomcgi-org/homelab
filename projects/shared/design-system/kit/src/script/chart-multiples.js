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

/** The words of a text in lines of `room` px or less. */
function linesOf(text, room, width) {
  const lines = [];
  for (const word of text.split(" ")) {
    const longer = lines.length && `${lines.at(-1)} ${word}`;
    if (longer && width(longer) <= room) lines[lines.length - 1] = longer;
    else lines.push(word);
  }
  return lines;
}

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
    const width = (words) => p.measure("series-label", words, role).w;
    // The head has room for the text of each row: a touch puts it there.
    const taken =
      Math.max(...texts.map((text) => p.measure("value", text, role).w)) + 10;
    const word = Math.max(...name.split(" ").map(width));
    return {
      name,
      values,
      last,
      role,
      texts,
      width,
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
    panel.lines = linesOf(panel.name, wide - panel.taken, panel.width);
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
    p.add(p.marks, "path", {
      class: "series-line",
      ...role,
      d: paths.map((path) => `M${path}`).join(""),
    });
    // One row between two gaps has no line, so it keeps a point.
    for (const run of filled)
      for (const i of run) {
        const point = { x: x(i), y: y(values[i]), role: role["data-role"] };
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
  const said = linesOf(
    // The numbers of the scale stay on one line.
    `Each panel: ${names}, ${high.replaceAll(" ", "\u00a0")}`,
    p.W - from,
    (words) => p.width("scale", words),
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
