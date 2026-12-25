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
