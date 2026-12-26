// The answer of a chart that an app draws: its table, the places of its named
// marks, and the hair, the rings and the box. The markup and the sizes are those
// of kit/src/script/scrub.js. Change one there first. answers.ts says when an
// answer shows.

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
const RING = [8, 4] as const;

/** The words of the kit for a cell that a row does not have. */
const NO_CELL = "no data";

const textOf = (element: Element) =>
  (element.textContent ?? "").replace(/\s+/g, " ").trim();
/** "1,234", "92%" and a minus sign give a number. Other words give none. */
const hasNumber = (text: string) =>
  Number.isFinite(parseFloat(text.replaceAll(",", "").replace("−", "-")));

export interface Box {
  x0: number;
  x1: number;
  y0: number;
  y1: number;
}
const meet = (a: Box, b: Box) =>
  a.x0 < b.x1 && b.x0 < a.x1 && a.y0 < b.y1 && b.y0 < a.y1;
const middleOf = ({ x0, x1, y0, y1 }: Box) => ({
  x: (x0 + x1) / 2,
  y: (y0 + y1) / 2,
});

/** The way from the space around a mark to the space of its whole drawing. */
function spaceOf(mark: SVGGraphicsElement, svg: SVGSVGElement) {
  const parent = mark.parentNode as SVGGraphicsElement;
  const own = parent.getScreenCTM();
  const all = svg.getScreenCTM();
  return own && all
    ? DOMMatrix.fromMatrix(all.inverse()).multiply(own)
    : new DOMMatrix();
}
/** The box of a mark in its drawing. */
function boxOf(mark: SVGGraphicsElement, svg: SVGSVGElement): Box {
  const { x, y, width, height } = mark.getBBox();
  const space = spaceOf(mark, svg);
  const from = space.transformPoint({ x, y });
  const to = space.transformPoint({ x: x + width, y: y + height });
  return { x0: from.x, x1: to.x, y0: from.y, y1: to.y };
}

/** One row of the table, and where it stands in the drawing. */
export interface Row {
  name: string;
  /** The date of the row, or NaN. */
  at: number;
  /** The texts of its cells. */
  texts: string[];
  /** The place that a pointer looks for: an `x`, or a `y` when the rows go
   * down. */
  place: number;
  /** Its columns, or its bar. */
  marks: SVGGraphicsElement[];
  /** Its points on the lines, and the places with no point. */
  points: SVGGraphicsElement[];
}
export interface Drawing {
  chart: HTMLElement;
  svg: SVGSVGElement;
  table: HTMLTableElement;
  /** The size of the drawing in its own units. */
  width: number;
  height: number;
  /** The foot of the hair. */
  floor: number;
  /** What the hair stands on: the axis, or nothing, under the first mark. */
  under: SVGGraphicsElement | null;
  first: SVGGraphicsElement;
  /** The rows are bars, one under the other. */
  down: boolean;
  /** The names of the series. */
  names: string[];
  /** The rows that have a place, in the order of the table. */
  rows: Row[];
}

/** The marks of a drawing that say their row. A table with bars is no drawing. */
const marksIn = (chart: HTMLElement) =>
  [
    ...chart.querySelectorAll<SVGGraphicsElement>(
      "svg [data-mark][data-index]",
    ),
  ].filter(
    (mark) => mark.dataset.mark !== "value" && !mark.closest("table, .scrub"),
  );
/** The table with the texts of a chart. A chart of Astryx also has one of its own,
 * which `aria-hidden` on the chart takes from each reader. */
const tableOf = (chart: HTMLElement) =>
  [...chart.querySelectorAll("table")].find(
    (table) => !table.closest('[aria-hidden="true"]'),
  );
/** What an answer needs and a chart does not have, or nothing. */
export function lackOf(chart: HTMLElement) {
  if (!marksIn(chart).length)
    return "no svg element with data-mark and data-index";
  if (!tableOf(chart)?.querySelector("tbody > tr"))
    return "no table with a row in its tbody";
  return undefined;
}
/** Whether a chart has what an answer needs: a table, and marks with a row. */
export const canAnswer = (chart: HTMLElement) => !lackOf(chart);

/** Reads the table and the marks that a chart has now. */
export function readDrawing(chart: HTMLElement): Drawing | undefined {
  const marks = marksIn(chart);
  const svg = marks[0]?.ownerSVGElement;
  const table = tableOf(chart);
  // A drawing in a closed part of the page has no size.
  if (!svg || !table || !svg.getBoundingClientRect().width) return undefined;
  const names = [...(table.tHead?.rows[0]?.cells ?? [])].slice(1).map(textOf);
  const kind = (mark: SVGGraphicsElement) => mark.dataset.mark ?? "";
  const down = marks.some((mark) => kind(mark) === "row");
  const rows = [...(table.tBodies[0]?.rows ?? [])].flatMap((tr, i): Row[] => {
    const [name = "", ...cells] = [...tr.cells].map(textOf);
    const own = marks.filter((mark) => Number(mark.dataset.index) === i);
    if (!own.length) return [];
    const texts = names.map((_, k) => cells[k] ?? NO_CELL);
    const boxes = own.map((mark) => boxOf(mark, svg));
    const whole = {
      x0: Math.min(...boxes.map(({ x0 }) => x0)),
      x1: Math.max(...boxes.map(({ x1 }) => x1)),
      y0: Math.min(...boxes.map(({ y0 }) => y0)),
      y1: Math.max(...boxes.map(({ y1 }) => y1)),
    };
    return [
      {
        name,
        at: Date.parse(
          tr.dataset.at ?? tr.querySelector("time")?.dateTime ?? "",
        ),
        texts,
        place: middleOf(whole)[down ? "y" : "x"],
        marks: own.filter((mark) => ["column", "row"].includes(kind(mark))),
        // A gap has a place, and no ring.
        points: own.filter(
          (mark) =>
            kind(mark) === "point" ||
            (kind(mark) === "place" && hasNumber(texts[seriesOf(mark)] ?? "")),
        ),
      },
    ];
  });
  const { width, height } = svg.viewBox.baseVal ?? {};
  const floor = svg.querySelector<SVGGraphicsElement>('[data-mark="floor"]');
  const high = height || svg.clientHeight;
  const feet = marks
    .filter((mark) => kind(mark) === "column")
    .map((mark) => boxOf(mark, svg).y1);
  return {
    ...{ chart, svg, table, names, down, rows },
    width: width || svg.clientWidth,
    height: high,
    // A line of 1 px stands on a half px, and the hair ends at its upper edge.
    floor: floor
      ? Math.floor(boxOf(floor, svg).y0)
      : feet.length
        ? Math.max(...feet)
        : high,
    under: floor,
    first: marks[0]!,
  };
}
/** The place of a mark among the series. The first one needs no attribute. */
const seriesOf = (mark: SVGElement) => Number(mark.dataset.series ?? 0);

/** What an answer says after the name of its row: the name of a series, as the
 * head of its column has it, and the text of the cell. */
interface Part {
  name: string;
  role: string | undefined;
  text: string;
  gap: boolean;
}
function partsOf({ svg, names, down }: Drawing, row: Row): Part[] {
  return row.texts.map((text, k) => {
    const gap = !hasNumber(text);
    const bare = down || (gap && row.texts.length === 1);
    const own = [...row.marks, ...row.points].find(
      (mark) => seriesOf(mark) === k,
    );
    // The mark of a gap is not there, so another one of its series says it.
    const role =
      own ?? svg.querySelector<SVGElement>(`[data-mark][data-series="${k}"]`);
    return {
      gap,
      name: bare ? "" : names[k]!,
      role: bare ? undefined : (role?.dataset.role ?? "focal"),
      text,
    };
  });
}
const wordsOf = ({ name, text }: Part) =>
  [name, text].filter(Boolean).join(" ");

/** One piece of a line of the box. */
interface Piece extends Partial<Part> {
  /** The name of the row, or a line of it. */
  title?: string;
  /** A line under the first one of its series. */
  inset?: boolean;
}

/** The hand that writes an answer in a drawing. */
class Pen {
  /** The group of the box. It gives the look of a kit drawing to its texts. */
  readonly root: SVGGElement | SVGSVGElement;
  private readonly made: Element[] = [];
  constructor(svg: SVGSVGElement) {
    this.root = svg.matches(".chart-svg")
      ? svg
      : this.keep(
          this.add(svg, "g", { class: "chart-svg", "data-answer": "" }),
        );
  }
  keep<E extends Element>(element: E) {
    this.made.push(element);
    return element;
  }
  clear() {
    for (const element of this.made) element.remove();
  }
  make<K extends keyof SVGElementTagNameMap>(
    tag: K,
    attributes: Record<string, string | number | undefined>,
    text = "",
  ) {
    const element = document.createElementNS("http://www.w3.org/2000/svg", tag);
    for (const [name, value] of Object.entries(attributes))
      if (value !== undefined)
        element.setAttribute(
          name,
          String(typeof value === "number" ? +value.toFixed(2) : value),
        );
    element.append(text);
    return element;
  }
  add<K extends keyof SVGElementTagNameMap>(
    parent: Element,
    ...given: Parameters<typeof this.make<K>>
  ) {
    const element = this.make(...given);
    parent.append(element);
    return element;
  }
  width(kind: string, text: string) {
    const group = this.add(this.root, "g", { class: "scrub" });
    this.add(group, "text", { class: kind, x: 0, y: 0 }, text);
    const { width } = group.getBBox();
    group.remove();
    return width;
  }
  /** The words of a text in lines of `room` or less. A word that is wider has
   * its own line. */
  lines(kind: string, text: string, room: number) {
    const lines: string[] = [];
    for (const word of text.split(" ")) {
      const longer = lines.length ? `${lines.at(-1)} ${word}` : "";
      if (longer && this.width(kind, longer) <= room)
        lines[lines.length - 1] = longer;
      else lines.push(word);
    }
    return lines;
  }
}

/** Writes the lines of a box around its place (0, 0). */
function writeBox(pen: Pen, lines: Piece[][]) {
  const group = pen.keep(pen.add(pen.root, "g", { class: "scrub" }));
  const frame = pen.add(group, "rect", { class: "scrub-box", x: 0, y: 0 });
  const write = (piece: Piece, x: number, y: number) => {
    const { role, name, text, gap, inset, title } = piece;
    if (role)
      pen.add(group, "rect", {
        class: "scrub-mark",
        "data-role": role,
        x,
        y: y - 9,
        width: MARK,
        height: MARK,
      });
    const from = role || inset ? x + MARK + 6 : x;
    const kind = title === undefined ? "scrub-part" : "scrub-name";
    const words = pen.add(
      group,
      "text",
      { class: kind, x: from, y },
      title ?? (name && `${name} `),
    );
    if (text)
      pen.add(
        words,
        "tspan",
        { class: gap ? "scrub-gap" : "scrub-number" },
        text,
      );
    return from + words.getBBox().width;
  };
  const ends = lines.map((line, n) =>
    line.reduce((x, piece) => write(piece, x, 18 + LINE * n) + SPACE, PAD),
  );
  const [w, h] = [Math.max(...ends) - SPACE + PAD, 8 + LINE * lines.length];
  frame.setAttribute("width", w.toFixed(2));
  frame.setAttribute("height", String(h));
  return { group, w, h };
}

/** The lines of a box in `room`, with a break between two words. A number stays
 * beside the last word of its name if it fits there. */
function wrap(pen: Pen, title: string, parts: Part[], room: number) {
  // One px is for the sum of the rounded widths.
  const inner = room - 2 * PAD - 1;
  const lines: Piece[][] = pen
    .lines("scrub-name", title, inner)
    .map((words) => [{ title: words }]);
  for (const { role, gap, name, text } of parts) {
    const wide = inner - (role ? MARK + 6 : 0);
    const kind = gap ? "scrub-gap" : "scrub-number";
    const own: Piece[] = name
      ? pen.lines("scrub-part", name, wide).map((words) => ({ name: words }))
      : [];
    const last = own.at(-1);
    if (
      last &&
      pen.width("scrub-part", `${last.name} `) + pen.width(kind, text) <= wide
    )
      Object.assign(last, { text, gap });
    else
      for (const words of pen.lines(kind, text, wide))
        own.push({ text: words, gap });
    // A later line starts under the first letter of the name.
    own.forEach((line, n) =>
      lines.push([{ ...line, ...(n ? { inset: Boolean(role) } : { role }) }]),
    );
  }
  return lines;
}

interface Text extends Box {
  element: SVGTextElement;
}

/** Puts a box beside the hair at `x`. It never covers `own`, the marks of its
 * row. From the forms and the sides that stay in the drawing, it takes the first
 * one that covers no other text, or the fewest. With no such form, the box moves
 * into the drawing and can stand on the hair. Returns the texts that it
 * covers. */
function drawBox(
  pen: Pen,
  { width, height }: Drawing,
  x: number,
  own: Box[],
  all: Text[],
  title: string,
  parts: Part[],
) {
  // A line of text is higher than its letters.
  const texts = all.map((text) => ({
    ...text,
    y0: text.y0 + 3,
    y1: text.y1 - 3,
  }));
  const forms: Piece[][][] = [
    [[{ title }, ...parts]],
    [[{ title }], ...parts.map((part) => [part])],
  ].slice(0, parts.length ? 2 : 1);
  /** The box with these lines at one side, and `from`, its edge at the hair. */
  const place = (side: number, lines: Piece[][]) => {
    const { group, w, h } = writeBox(pen, lines);
    const y0 = Math.min(0, Math.max(0, Math.floor(height - h) - 1)) + 0.5;
    const at = (from: number) => {
      const x0 = side > 0 ? from : from - w;
      return { x0, x1: x0 + w, y0, y1: y0 + h };
    };
    let from = x + side * GAP;
    // The far edge of each mark that it meets, and then again.
    for (let mark; (mark = own.find((each) => meet(at(from), each)));)
      from = side > 0 ? mark.x1 + NEAR : mark.x0 - NEAR;
    const box = at(from);
    const under = texts.filter((text) => meet(box, text));
    const out = Math.max(0, -box.x0) + Math.max(0, box.x1 - width);
    return { group, box, w, from, under, out };
  };
  const tries = forms.flatMap((lines) =>
    [1, -1].map((side) => place(side, lines)),
  );
  // The last form has the room of the wider side. A mark of the row can take a
  // part of that room, and then the lines break again.
  const side = x > width / 2 ? -1 : 1;
  for (let from = x + side * GAP; ;) {
    const wide = side > 0 ? width - from : from;
    const last = place(side, wrap(pen, title, parts, wide));
    if (!last.out || side * (last.from - from) <= 0) {
      tries.push(last);
      break;
    }
    last.group.remove();
    from = last.from;
  }

  const inside = tries.filter(({ out }) => !out);
  const best = (
    inside.length
      ? inside.sort((a, b) => a.under.length - b.under.length)
      : tries.sort((a, b) => a.out - b.out)
  )[0]!;
  for (const { group } of tries) if (group !== best.group) group.remove();
  const { box, w } = best;
  if (best.out) {
    box.x0 = Math.min(Math.max(box.x0, 0), width - w);
    box.x1 = box.x0 + w;
    best.under = texts.filter((text) => meet(box, text));
  }
  best.group.setAttribute(
    "transform",
    `translate(${box.x0.toFixed(2)} ${box.y0})`,
  );
  return best.under;
}

/** The hair at `x`, from the top to the floor. It stops at a text, so each text
 * keeps the ground around it. */
function drawHair(pen: Pen, drawing: Drawing, x: number, texts: Text[]) {
  const { svg, floor, under, first } = drawing;
  const stops = texts
    .filter((box) => meet(box, { x0: x - 3, x1: x + 3, y0: 0, y1: floor }))
    .sort((a, b) => a.y0 - b.y0);
  let path = "";
  let from = 0;
  for (const { y0, y1 } of [...stops, { y0: floor, y1: floor }]) {
    if (y0 > from) path += `M${x} ${from.toFixed(2)}V${y0.toFixed(2)}`;
    from = Math.max(from, y1 + 3);
  }
  // The hair stands in the space of another part of the drawing.
  const space = spaceOf(under ?? first, svg).inverse();
  const hair = pen.make("path", {
    class: "hair",
    d: path,
    transform: space.isIdentity ? undefined : space.toString(),
  });
  if (under) under.after(pen.keep(hair));
  else first.before(pen.keep(hair));
  return stops.filter(({ element }) => element.dataset.mark === "value");
}

/** Draws the answer of a row. Returns its words, and the function that takes it
 * away. */
export function drawAnswer(drawing: Drawing, row: Row) {
  const { chart, svg, table, down } = drawing;
  const pen = new Pen(svg);
  const undo = [() => pen.clear()];
  const clear = () => undo.forEach((back) => back());
  const mark = (
    element: HTMLElement | SVGElement,
    key: "scrub" | "own" | "under",
  ) => {
    element.dataset[key] = "";
    undo.push(() => delete element.dataset[key]);
  };
  const parts = partsOf(drawing, row);
  try {
    mark(chart, "scrub");
    for (const own of [...row.marks, ...row.points]) mark(own, "own");
    if (down) {
      // The words of a bar can stand in the table.
      const i = Number(row.marks[0]?.dataset.index);
      const words = table.tBodies[0]?.rows[i];
      if (words) mark(words, "own");
    } else {
      const own = row.marks.map((each) => boxOf(each, svg));
      for (const point of row.points) {
        const r = RING[point.dataset.mark === "point" ? 0 : 1];
        const { x, y, width, height } = point.getBBox();
        const ring = pen.make("circle", {
          class: "ring",
          "data-role": point.dataset.role,
          cx: x + width / 2,
          cy: y + height / 2,
          r,
        });
        point.before(pen.keep(ring));
        const at = middleOf(boxOf(point, svg));
        own.push({
          ...{ x0: at.x - r - 1, x1: at.x + r + 1 },
          ...{ y0: at.y - r - 1, y1: at.y + r + 1 },
        });
      }
      const texts = [...svg.querySelectorAll<SVGTextElement>("text")].map(
        (element) => ({ element, ...boxOf(element, svg) }),
      );
      const x = Math.round(row.place - 0.5) + 0.5;
      own.push(...drawHair(pen, drawing, x, texts));
      // A text that shows in part can be read as another number.
      for (const { element } of drawBox(
        ...([pen, drawing, x, own, texts, row.name, parts] as const),
      ))
        mark(element, "under");
    }
  } catch (error) {
    clear();
    throw error;
  }
  return { words: [row.name, ...parts.map(wordsOf)].join(" · "), clear };
}
