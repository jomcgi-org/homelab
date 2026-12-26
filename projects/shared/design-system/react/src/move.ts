// The moves of a sheet: the contract is in the kit README, "Sheet".
//
// A sheet has two poses, its row and its place. A move takes each part from
// where it is now to one of them, so an input can turn it round at any time. A
// copy of the row, the ghost, goes up to the head of the sheet and hands over
// there. The text of the sheet stands still, so both ends of a move are plain
// text at rest.

/** A share of the time of a move: its start and its end. `null` is at once. */
type Span = [from: number, to: number] | null;

/** One thing that moves, its value at the row and its value at rest. */
interface Track {
  of: Element;
  prop: "clipPath" | "opacity" | "transform";
  row: string;
  rest: string;
  /** The part of the time that it takes. The default is all of it. */
  out?: Span;
  back?: Span;
  pseudo?: "::backdrop";
}

/** What the sheet asks of its component. */
export interface Asks {
  /** The reader wants to close. */
  close: () => void;
  /** The sheet is back in its row. */
  gone: () => void;
}

const WHOLE = [0, 1] as const;
/** The watchdog ends a move this long after its time, in ms. */
const LATE = 600;
/** A drag starts after some px. Then a share of the window or a speed, in px
 * for each ms, closes the sheet. */
const SLOP = 6;
const FAR = 0.3;
const FAST = 0.5;
/** A finger that rests this long at the end of a drag has no speed, in ms. */
const REST = 80;
/** From this width the sheet stands at the side, as in sheet.css. */
const WIDE = "(min-width: 760px)";

const boxOf = (element: Element) => element.getBoundingClientRect();
const inset = (...sides: number[]) =>
  `inset(${sides.map((side) => `${side}px`).join(" ")})`;
const down = (px: number) => `translateY(${px}px)`;

const inWindow = (element: Element) => {
  const { top, bottom } = boxOf(element);
  return bottom >= 8 && top <= innerHeight - 8;
};

/** The part of a row that opens it and takes the focus. */
const headOf = (row: Element) =>
  row.querySelector<HTMLElement>(":scope > a, :scope > details > summary") ??
  (row as HTMLElement);

/** The time and the curve of a move, or nothing when each change is a cut. The
 * motion level is on the page around the sheet or on the root. */
function timeOf(sheet: Element, opening: boolean) {
  const tokens = getComputedStyle(sheet);
  const read = (name: string) => tokens.getPropertyValue(name).trim();
  const token = read(opening ? "--m-sheet" : "--m-sheet-back");
  // A build tool can write 240ms as .24s.
  const time = parseFloat(token) * (token.endsWith("ms") ? 1 : 1000);
  return time > 0 ? { time, curve: read("--e-sheet") } : undefined;
}

function layer(name: string, ...children: Node[]) {
  const element = document.createElement("div");
  element.className = name;
  element.setAttribute("aria-hidden", "true");
  element.append(...children);
  return element;
}

/** The parts of a row that give a wide list its columns: rows.css. */
const COLUMNS = ["state", "row-tag", "row-id", "row-number"];

/** The copy of a row stands outside its list, and the list says its columns and
 * the ink of its bars. So a hidden row says each thing that only another row of
 * the list has. */
function formOf(row: Element) {
  const add = (has: string, fill: (hidden: HTMLElement) => void) => {
    if (
      row.matches(has) ||
      !row.parentElement?.querySelector(`:scope > ${has}`)
    )
      return [];
    const hidden = document.createElement("li");
    hidden.className = "row";
    hidden.hidden = true;
    fill(hidden);
    return [hidden];
  };
  return [
    ...COLUMNS.flatMap((name) =>
      add(`.row:has(> * > .${name}, > * > summary > .${name})`, (hidden) => {
        const part = document.createElement("span");
        part.className = name;
        hidden.append(document.createElement("div"));
        hidden.firstElementChild!.append(part);
      }),
    ),
    ...add(".row[data-focal]", (hidden) =>
      hidden.toggleAttribute("data-focal", true),
    ),
  ];
}

/** A copy of the row that nothing can press, read or find by its id. */
function copyOf(row: Element) {
  const copy = row.cloneNode() as Element;
  copy.append(headOf(row).cloneNode(true));
  for (const element of [copy, ...copy.querySelectorAll("[id]")])
    element.removeAttribute("id");
  const ghost = layer("sheet-ghost", copy, ...formOf(row));
  ghost.inert = true;
  return ghost;
}

export class Move {
  /** The row that the sheet came from, and the list around it. */
  private row: Element | null = null;
  private list: HTMLElement | null = null;
  private tracks: Track[] = [];
  private running: Animation[] = [];
  private extra: Element[] = [];
  private watchdog?: ReturnType<typeof setTimeout>;
  private waits = 0;
  private hold: { from: number; at: { time: number; y: number }[] } | null =
    null;
  private readonly off = new AbortController();
  private readonly sheet: HTMLDialogElement;
  private readonly asks: Asks;

  /** The sheet is open, or on its way there. */
  opening = false;
  /** A finger pulls the sheet, or let go of it in this task. */
  pulled = false;

  constructor(sheet: HTMLDialogElement, asks: Asks) {
    this.sheet = sheet;
    this.asks = asks;
    const { signal } = this.off;
    addEventListener("resize", () => this.finish(), { signal });
    addEventListener("beforeprint", () => this.finish(), { signal });
    this.hearTouch(signal);
  }

  get moves() {
    return this.running.length > 0;
  }

  /** Opens or closes the sheet, from where it is now. */
  go(opening: boolean, origin: Element | null) {
    const { sheet } = this;
    if (origin !== this.row) {
      // A move belongs to its row. The next one goes to the new row.
      if (!this.opening) {
        if (opening) this.clear();
      } else if (this.row) this.finish();
      if (origin) this.list = origin.parentElement;
      this.row = origin;
    }
    if (opening === this.opening) return;
    this.opening = opening;
    if (opening) {
      if (!sheet.open) {
        const { clientWidth } = document.documentElement;
        sheet.toggleAttribute("data-gutter", innerWidth > clientWidth);
        sheet.showModal();
      }
      this.focus();
    }
    // The browser can close a dialog by itself.
    if (!sheet.open) return this.end();
    this.move();
  }

  /** Puts the focus on the back control. */
  focus() {
    this.part(".sheet-back")?.focus({ preventScroll: true });
  }

  /** Ends the running move at its end. */
  finish() {
    if (this.moves) this.end();
  }

  /** The component leaves the page. */
  stop() {
    this.off.abort();
    this.clear();
    this.sheet.close();
    this.opening = false;
  }

  /** The sheet is on its way back. Its row opens it again. */
  reopen() {
    if (this.row?.isConnected) headOf(this.row).click();
  }

  /** Whether a point lies on the row. */
  onRow(x: number, y: number) {
    if (!this.row) return false;
    const { left, right, top, bottom } = boxOf(this.row);
    return x >= left && x <= right && y >= top && y <= bottom;
  }

  private part(selector: string) {
    return this.sheet.querySelector<HTMLElement>(selector);
  }

  /* The move */

  private move(looks = true) {
    const { opening, row } = this;
    const turns = this.moves;
    const dragged = this.dragged() > 0;
    if (this.waits) {
      // The sheet did not leave its place yet.
      cancelAnimationFrame(this.waits);
      this.waits = 0;
      if (opening) return;
    }
    if (!opening && !turns && looks && row?.isConnected && !inWindow(row)) {
      // The row of another item can be out of the window. The browser puts the
      // list back where it was after `popstate`, so the scroll comes after it.
      this.waits = requestAnimationFrame(() => {
        this.waits = 0;
        row.scrollIntoView({ block: "center", behavior: "instant" });
        this.move(false);
      });
      return;
    }
    const timing = timeOf(this.sheet, opening);
    if (!timing) return this.end();
    if (!turns) this.tracks = this.stage();
    this.play(
      timing,
      (track) => {
        const { prop, pseudo, of } = track;
        const pulls = dragged && (pseudo || prop === "transform");
        return turns || pulls
          ? getComputedStyle(of, pseudo)[prop]
          : opening
            ? track.row
            : track.rest;
      },
      opening,
    );
  }

  /** Lets go of a sheet that stays open: it goes back up. */
  settle() {
    if (!this.dragged() || this.moves || !this.opening) return;
    const timing = timeOf(this.sheet, true);
    if (!timing) return this.setDrag(0);
    this.tracks = this.whole();
    this.play(
      timing,
      ({ of, pseudo, prop }) => getComputedStyle(of, pseudo)[prop],
      true,
    );
  }

  private play(
    { time, curve }: { time: number; curve: string },
    fromOf: (track: Track) => string,
    opening: boolean,
  ) {
    const before = this.running;
    // Read all, then write.
    const from = this.tracks.map(fromOf);
    this.running = this.tracks.flatMap((track, i) => {
      const { of, prop, pseudo } = track;
      const to = opening ? track.rest : track.row;
      const span = opening ? track.out : track.back;
      const [start, end] = span ?? WHOLE;
      try {
        return of.animate(
          { [prop]: [span === null ? to : from[i]!, to] },
          {
            delay: start * time,
            duration: (end - start) * time,
            // A fade has no way to go, so it needs no curve.
            easing: prop === "opacity" && !pseudo ? "linear" : curve,
            fill: "both",
            pseudoElement: pseudo,
          },
        );
      } catch (error) {
        // A browser that cannot animate the backdrop cuts it.
        if (pseudo) return [];
        throw error;
      }
    });
    for (const animation of before) animation.cancel();
    this.setDrag(0);
    const now = this.running;
    const end = () => {
      if (this.running === now) this.end();
    };
    clearTimeout(this.watchdog);
    this.watchdog = setTimeout(end, time + LATE);
    Promise.all(now.map(({ finished }) => finished)).then(end, () => {});
  }

  /** The sheet and its backdrop as one, with no way between two places. */
  private whole(): Track[] {
    const { sheet } = this;
    return [
      { of: sheet, prop: "transform", row: "none", rest: "none" },
      { of: sheet, prop: "opacity", row: "0", rest: "1", pseudo: "::backdrop" },
    ];
  }

  /** What moves between the row and the place of the sheet. */
  private stage(): Track[] {
    const { sheet, row } = this;
    // With no row the sheet fades.
    if (!row?.isConnected)
      return [
        ...this.whole(),
        { of: sheet, prop: "opacity", row: "0", rest: "1" },
      ];
    const box = boxOf(row);
    const {
      offsetLeft: x,
      offsetTop: y,
      offsetWidth: width,
      offsetHeight: height,
    } = sheet;
    // Whole pixels, and the line under the row stays in view.
    const line = parseFloat(getComputedStyle(row).borderBottomWidth);
    const end = Math.floor(box.bottom - line);
    const top = Math.ceil(box.top) - y;
    const bottom = y + height - end;
    const sides = [
      Math.max(0, x + width - box.right),
      Math.max(0, box.left - x),
    ] as const;

    // A line rides the upper and the lower edge of the sheet while it grows.
    const lines = [top, -bottom].map((by) => ({
      by,
      line: document.createElement("i"),
    }));
    const edge = layer("sheet-edge", ...lines.map(({ line }) => line));
    this.extra = [edge];

    const words = [
      ".sheet-head > .state",
      ".sheet-bar > .row-id",
      ".sheet-title",
      ".sheet-head > .row-facts",
    ].flatMap((selector) => this.part(selector) ?? []);
    const late = [
      ".sheet-bar",
      ".sheet-frame",
      ".sheet-route",
      ".sheet-body",
    ].flatMap((selector) => this.part(selector) ?? []);

    // A side sheet stands beside the words of its row: the ghost stays there.
    const beside = box.left < x;
    const quick: Span = [0, 0.1];
    const last: Span = [0.85, 1];
    const swap: Span = beside ? [0, 0.25] : [0.45, 0.7];
    const tracks: Track[] = [
      ...this.whole(),
      {
        of: sheet,
        prop: "clipPath",
        row: inset(top, sides[0], bottom, sides[1]),
        rest: inset(0, 0, 0, 0),
      },
      // Last, the sheet dissolves into its row.
      {
        of: sheet,
        prop: "opacity",
        row: "0",
        rest: "1",
        out: null,
        back: last,
      },
      {
        of: edge,
        prop: "opacity",
        row: "1",
        rest: "0",
        out: [0.6, 0.9],
        back: null,
      },
      ...lines.flatMap(({ line, by }): Track[] => [
        { of: line, prop: "transform", row: down(by), rest: down(0) },
        {
          of: line,
          prop: "opacity",
          row: "0",
          rest: "1",
          out: quick,
          back: last,
        },
      ]),
      // The rest stands still. It comes while the sheet grows.
      ...late.map((of): Track => ({
        of,
        prop: "opacity",
        row: "0",
        rest: "1",
        out: [0.05, 0.35],
        back: last,
      })),
    ];

    if (row.matches(".row")) {
      const ghost = copyOf(row);
      this.extra.push(ghost);
      const place = {
        left: box.left - x,
        top: box.top - y,
        width: box.width,
        height: end - box.top,
      };
      for (const [name, value] of Object.entries(place))
        sheet.style.setProperty(`--sheet-${name}`, `${value}px`);
      sheet.append(ghost, edge);
      const [state] = words;
      const copy = ghost.querySelector(".state");
      const lift =
        beside || !state || !copy ? 0 : boxOf(state).top - boxOf(copy).top;
      tracks.push(
        // The row goes up to the head of the sheet. There its words hand over.
        { of: ghost, prop: "transform", row: down(0), rest: down(lift) },
        {
          of: ghost,
          prop: "opacity",
          row: "1",
          rest: "0",
          out: swap,
          back: beside ? [0, 0.3] : quick,
        },
      );
    } else sheet.append(edge);
    tracks.push(
      ...words.map((of): Track => ({
        of,
        prop: "opacity",
        row: "0",
        rest: "1",
        out: swap,
        back: quick,
      })),
    );
    return tracks;
  }

  /** Takes away what a move added. */
  private clear() {
    clearTimeout(this.watchdog);
    cancelAnimationFrame(this.waits);
    this.waits = 0;
    for (const element of this.extra) element.remove();
    this.extra = [];
    this.setDrag(0);
    const { running } = this;
    this.running = [];
    for (const animation of running) animation.cancel();
  }

  /** The end of a move, or a cut. */
  private end() {
    if (this.opening) return this.clear();
    // The dialog leaves first, so no frame shows it at rest again.
    this.sheet.close();
    this.clear();
    this.hold = null;
    this.pulled = false;
    this.giveFocus();
    this.asks.gone();
  }

  /** The focus goes back to the row, or to the list of a row that is gone. */
  private giveFocus() {
    const { row, list } = this;
    if (row?.isConnected) headOf(row).focus({ preventScroll: true });
    else if (list?.isConnected) {
      list.tabIndex = -1;
      list.focus({ preventScroll: true });
    }
  }

  /* The drag, on a phone */

  private dragged() {
    return +this.sheet.style.getPropertyValue("--sheet-drag");
  }
  private setDrag(share: number) {
    if (share) this.sheet.style.setProperty("--sheet-drag", `${share}`);
    else this.sheet.style.removeProperty("--sheet-drag");
  }

  /** A finger goes down at `y`. */
  grab(y: number) {
    if (this.opening && !this.moves && !matchMedia(WIDE).matches)
      this.hold = { from: y, at: [] };
  }

  /** The finger moves. Returns whether the sheet follows it. */
  pull(y: number, time: number) {
    const { hold } = this;
    if (!hold || this.moves) return false;
    if (!this.pulled) {
      if (y - hold.from < SLOP) return false;
      this.pulled = true;
      hold.from = y;
    }
    const way = Math.max(0, y - hold.from);
    hold.at.push({ time, y: way });
    this.setDrag(way / this.sheet.offsetHeight);
    return true;
  }

  /** The finger goes up, or the browser takes the drag away. */
  drop(time: number, cancelled = false) {
    const { hold } = this;
    this.hold = null;
    if (!this.pulled) return;
    // The click of this release comes first. Then clicks count again.
    setTimeout(() => (this.pulled = false));
    const end = hold?.at.at(-1);
    if (!hold || !end || this.moves) return;
    // Its speed at the end.
    const before =
      hold.at.findLast((p) => end.time - p.time > 50) ?? hold.at[0]!;
    const fast =
      time - end.time < REST &&
      end.y - before.y > FAST * (end.time - before.time);
    if (!cancelled && (this.dragged() > FAR || fast)) this.asks.close();
    else this.settle();
  }

  /** The content pulls the sheet too, when nothing under the finger can scroll
   * up. Else the touch is a scroll. Only a listener that is not passive can
   * take a touch from the browser, and React has none. */
  private hearTouch(signal: AbortSignal) {
    const view = this.part(".sheet-view")!;
    let start: Touch | undefined;
    const scrolls = (target: EventTarget | null) => {
      for (
        let element = target as Element | null;
        element && element !== this.sheet;
        element = element.parentElement
      )
        if (element.scrollTop > 0) return true;
      return false;
    };
    view.addEventListener(
      "touchstart",
      ({ touches, target }) => {
        start = undefined;
        if (touches.length > 1 || scrolls(target)) return;
        if ((target as Element).closest("input, select, textarea")) return;
        start = touches[0]!;
        this.grab(start.clientY);
      },
      { signal, passive: true },
    );
    view.addEventListener(
      "touchmove",
      (event) => {
        const touch = event.touches[0]!;
        if (!start) return;
        const x = touch.clientX - start.clientX;
        const y = touch.clientY - start.clientY;
        if (!this.pulled && (!event.cancelable || y <= Math.abs(x))) {
          start = undefined;
          this.hold = null;
          return;
        }
        event.preventDefault();
        this.pull(touch.clientY, event.timeStamp);
      },
      { signal, passive: false },
    );
    for (const type of ["touchend", "touchcancel"] as const)
      view.addEventListener(
        type,
        (event) => {
          if (start) this.drop(event.timeStamp, type === "touchcancel");
          start = undefined;
        },
        { signal },
      );
  }
}
