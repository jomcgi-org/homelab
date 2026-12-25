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
