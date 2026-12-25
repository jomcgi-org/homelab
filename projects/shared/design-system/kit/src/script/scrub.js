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
const nearest = (places, at) => {
  const far = places.map((place) => Math.abs(place - at));
  return far.indexOf(Math.min(...far));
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

/** Puts a box beside the hair at `x`, in the room of the panel. It never covers
    `own`, the marks of its row. From the forms and the sides that have room, it
    takes the first one that covers no other text, or the fewest. Returns the box
    and the texts that it covers. */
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
  const tries = forms.flatMap((lines) =>
    [1, -1].map((side) => {
      const { group, w, h } = writeBox(plot, lines);
      const y0 = Math.round(room.y0) + 0.5;
      const at = (from) => {
        const x0 = side > 0 ? from : from - w;
        return { x0, x1: x0 + w, y0, y1: y0 + h };
      };
      let box = at(x + side * GAP);
      // The far edge of each mark that it meets, and then again.
      for (let mark; (mark = own.find((each) => meet(box, each)));)
        box = at(side > 0 ? mark.x1 + NEAR : mark.x0 - NEAR);
      const under = texts.filter((text) => meet(box, text));
      const out = (x0, x1) => box.x0 < x0 || box.x1 > x1;
      const cost =
        under.length +
        (out(room.x0, room.x1) ? 100 : 0) +
        (out(0, plot.W) ? 1000 : 0);
      return { group, box, under, cost };
    }),
  );
  const [best, ...rest] = tries.sort((a, b) => a.cost - b.cost);
  for (const { group } of rest) group.remove();
  const { x0, y0 } = best.box;
  best.group.setAttribute("transform", `translate(${x0.toFixed(2)} ${y0})`);
  return { group: best.group, under: best.under };
}

/** Draws the answer of row `i`, and returns the function that takes it away. */
function drawAnswer(chart, drawn, i, panel) {
  const { plot, data, places } = drawn;
  const { at, marks = [], points = [] } = places.rows[i];
  const undo = [];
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
    const box = drawBox(plot, hair(left), room, own, name, shown);
    keep(box.group);
    // A text that shows in part can be read as another number.
    for (const { element } of box.under) mark(element, "under");
  }

  return {
    words: [name, ...parts.map(wordsOf)].join(" \u00b7 "),
    clear: () => undo.forEach((back) => back()),
  };
}

// The page has one answer at a time, so one piece has the charts of the page.
Kit.piece("body", (body) => {
  /** The last drawing of each chart: the detail of its kit:draw. */
  const drawings = new WeakMap();
  /** `held` is false for a peek, and else "pointer" or "keys". */
  let answer = null;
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
    const drawn = drawings.get(chart);
    const { name } = drawn.data.rows[i];
    const made = drawAnswer(chart, drawn, i, panel);
    answer = { chart, i, name, panel, held, clear: made.clear };
    say(held ? made.words : "");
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
    const panel = from ?? far.indexOf(Math.min(...far));
    return { i: nearest(ats, x - places.panels[panel].x), panel };
  }

  function bind(chart, area) {
    area.tabIndex = 0;
    area.setAttribute("role", "group");
    const ready = () => Boolean(drawings.get(chart).places);
    const mine = () => answer?.chart === chart;
    const finger = (event) => event.pointerType === "touch";
    const peek = (event) => {
      const { i, panel } = placeOf(chart, event);
      show(chart, i, panel, false);
    };

    area.addEventListener("pointerdown", (event) => {
      if (!ready() || !event.isPrimary || event.button) return;
      area.setPointerCapture(event.pointerId);
      const { clientX, clientY } = event;
      press = { chart, clientX, clientY, ...placeOf(chart, event) };
    });
    area.addEventListener("pointermove", (event) => {
      if (!ready() || !event.isPrimary) return;
      if (press?.chart !== chart) {
        // A held answer stays, in this chart and in each other one.
        if (!finger(event) && !answer?.held) peek(event);
        return;
      }
      const [dx, dy] = ["clientX", "clientY"].map((key) =>
        Math.abs(event[key] - press[key]),
      );
      if (!press.drag) {
        if (Math.max(dx, dy) <= DRAG) return;
        // The browser scrolls the page with a finger that goes up or down.
        if (finger(event) && dy >= dx) press = null;
        else press.drag = true;
      }
      if (!press) return;
      const { i, panel } = placeOf(chart, event, press.panel);
      show(chart, i, panel, "pointer");
    });
    area.addEventListener("pointerup", () => {
      if (press?.chart !== chart) return;
      const { drag, i, panel } = press;
      press = null;
      if (drag || !ready()) return;
      if (mine() && answer.held && answer.i === i) release();
      else show(chart, i, panel, "pointer");
    });
    area.addEventListener("pointercancel", () => (press = null));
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
      event.preventDefault();
      show(chart, to, mine() ? answer.panel : 0, "keys");
    });
    area.addEventListener("blur", () => {
      // A window that loses the focus keeps the plot as its active element.
      if (mine() && answer.held === "keys" && document.activeElement !== area)
        release();
    });
  }

  document.addEventListener("kit:draw", (event) => {
    const [chart, { data, places, paper }] = [event.target, event.detail];
    const area = chart.querySelector(".chart-plot");
    const first = places && !area.hasAttribute("tabindex");
    drawings.set(chart, event.detail);
    if (first) bind(chart, area);
    if (places && !voice.isConnected) body.append(voice);
    // A plot with no touch has no role, so it takes no label.
    const claim = chart.closest(".figure")?.querySelector(".claim");
    if (area.hasAttribute("role"))
      area.setAttribute(
        "aria-label",
        textOf(claim ?? chart.querySelector("caption") ?? chart),
      );
    if (answer?.chart !== chart) return;
    const { i, name, panel, held } = answer;
    const rows = places && !paper ? data.rows : [];
    const to =
      rows[i]?.name === name ? i : rows.findIndex((row) => row.name === name);
    if (to < 0) release();
    else {
      answer.clear();
      answer = null;
      show(chart, to, panel, held);
    }
  });
  document.addEventListener("pointerup", (event) => {
    if (answer?.held && !event.button && !answer.chart.contains(event.target))
      release();
  });
  document.addEventListener("keydown", (event) => {
    if (event.key !== "Escape" || !answer) return;
    event.preventDefault();
    release();
  });
});
