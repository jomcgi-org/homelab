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
