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
