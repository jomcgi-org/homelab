// When a chart of an app answers a finger, a pointer and the keys: README.md,
// "The answer". The rules are those of kit/src/script/scrub.js. Change one there
// first. answer.ts draws an answer.
import { type RefCallback, useCallback, useLayoutEffect } from "react";
import {
  canAnswer,
  drawAnswer,
  type Drawing,
  readDrawing,
  type Row,
} from "./answer.ts";

/** A press that moves farther than this is a drag, in px. */
const DRAG = 6;

/** A chart that can answer, with its last drawing. */
interface Chart {
  frame: HTMLElement;
  /** What the pointer and the keys work on. */
  area: HTMLElement;
  /** Reads the marks again after a change. */
  drawing: () => Drawing | undefined;
}
/** What finds a row again in a new drawing: its name, its date, and its place
 * among the rows that have both. */
interface Key {
  name: string;
  at: number;
  nth: number;
}
interface Answer {
  chart: Chart;
  i: number;
  key: Key;
  /** `false` for a peek. */
  held: false | "pointer" | "keys";
  clear: () => void;
}
/** The answer of a part that draws its own, such as a unit plot. */
interface Guest {
  chart?: undefined;
  held: boolean;
  clear: () => void;
  /** Shows it again. */
  again: () => void;
}
interface Press {
  chart: Chart;
  id: number;
  type: string;
  x: number;
  y: number;
  /** The answer at its start. */
  before: Answer | Guest | undefined;
  /** It changes the answer. */
  drag: boolean;
  /** It changes nothing more. */
  ended: boolean;
}

const twinsOf = (rows: Row[], { name, at }: Pick<Key, "name" | "at">) =>
  [...rows.keys()].filter(
    (i) => rows[i]!.name === name && Object.is(rows[i]!.at, at),
  );

/** The page has one answer at a time, so one module has the charts of the page.
 * It is `answer` or `guest`, and never the two. `press` is the pointer that is
 * down on a chart, to its lift. */
let answer: Answer | undefined;
let guest: Guest | undefined;
let press: Press | undefined;
/** What says a held answer to a screen reader. */
let voice: HTMLElement | undefined;
let off: AbortController | undefined;
let count = 0;

function say(words: string) {
  if (voice && voice.textContent !== words) voice.textContent = words;
}
/** Whether the page has a held answer. Then no part of it peeks. */
export const isHeld = () => Boolean((answer ?? guest)?.held);
function release() {
  answer?.clear();
  answer = undefined;
  say("");
}
/** Takes the answer of a guest away, before another one shows. */
function dismiss() {
  const last = guest;
  guest = undefined;
  last?.clear();
}
function show(chart: Chart, i: number, held: Answer["held"]) {
  if (answer?.chart === chart && answer.held === held && answer.i === i) return;
  answer?.clear();
  answer = undefined;
  dismiss();
  let words = "";
  try {
    const drawing = chart.drawing();
    const row = drawing?.rows[i];
    if (!drawing || !row) return;
    const made = drawAnswer(drawing, row);
    const { name, at } = row;
    const key = { name, at, nth: twinsOf(drawing.rows, row).indexOf(i) };
    answer = { chart, i, key, held, clear: made.clear };
    if (held) words = made.words;
  } finally {
    say(words);
  }
}
/** Shows an earlier answer in the last drawing of its chart, or none when that
 * drawing does not have the row. */
function showAgain(earlier: Press["before"]) {
  if (earlier && !earlier.chart) {
    release();
    earlier.again();
    return;
  }
  const rows = earlier?.chart.drawing()?.rows ?? [];
  const i = earlier && twinsOf(rows, earlier.key)[earlier.key.nth];
  if (i === undefined) release();
  else show(earlier!.chart, i, earlier!.held);
}
/** Takes the answer of the page away for a drag in a part that draws its own.
 * Returns what gives it back. */
export function takeTurn() {
  const before = answer ?? guest;
  release();
  dismiss();
  return () => showAgain(before);
}
/** Ends the press with no tap. A drag gives back the answer before it. */
function end() {
  if (!press) return;
  const { drag, before } = press;
  Object.assign(press, { drag: false, ended: true });
  if (drag) showAgain(before);
}
/** A chart or its rows are gone, and an answer does not come back. */
function forget(chart: Chart) {
  if (press?.before?.chart === chart) press.before = undefined;
  if (answer?.chart === chart) release();
}
function escape(event: KeyboardEvent) {
  if (event.key !== "Escape" || event.defaultPrevented || !answer?.held) return;
  event.preventDefault();
  if (press?.drag) {
    press.before = undefined;
    end();
  } else release();
}

/** What the page hears while it has a chart. */
function listen() {
  off = new AbortController();
  const { signal } = off;
  for (const type of ["pointercancel", "lostpointercapture"] as const)
    document.addEventListener(
      type,
      (event: PointerEvent) => {
        // After a lift, the press is gone.
        if (press?.id !== event.pointerId) return;
        end();
        press = undefined;
      },
      { signal },
    );
  document.addEventListener(
    "pointerup",
    (event) => {
      const ended = press?.ended;
      if (press?.id === event.pointerId) press = undefined;
      // The lift of a scroll or of a second finger is no tap outside.
      if (press || ended || !event.isPrimary || event.button) return;
      // The path says where the press was, also when its target left the page.
      if (answer?.held && !event.composedPath().includes(answer.chart.frame))
        release();
    },
    { signal },
  );
  document.addEventListener("keydown", escape, { signal });
  // Paper has no answer.
  addEventListener(
    "beforeprint",
    () => {
      if (press) press.before = undefined;
      release();
    },
    { signal },
  );
}

/** The row at a pointer. */
function rowAt({ svg, down, rows }: Drawing, event: PointerEvent) {
  const at = new DOMPoint(event.clientX, event.clientY).matrixTransform(
    svg.getScreenCTM()?.inverse(),
  )[down ? "y" : "x"];
  const far = rows.map(({ place }) => Math.abs(place - at));
  return far.indexOf(Math.min(...far));
}

/** Gives a chart its keys and its pointers. */
function bind(chart: Chart, signal: AbortSignal) {
  const { area } = chart;
  area.tabIndex = 0;
  area.setAttribute("role", "group");
  const isMine = () => answer?.chart === chart;
  const on = <K extends keyof HTMLElementEventMap>(
    type: K,
    listener: (event: HTMLElementEventMap[K], drawing: Drawing) => void,
  ) =>
    area.addEventListener(
      type,
      (event) => {
        const drawing = chart.drawing();
        if (drawing?.rows.length) listener(event, drawing);
      },
      { signal },
    );

  area.addEventListener(
    "pointerdown",
    (event) => {
      const {
        pointerId: id,
        pointerType: type,
        clientX: x,
        clientY: y,
      } = event;
      if (press) {
        end();
        // Two fingers are a gesture of the browser. A new first pointer of the
        // same type shows that the page did not get the lift.
        if (!event.isPrimary || type !== press.type) return;
        press = undefined;
      }
      if (!chart.drawing() || !event.isPrimary || event.button) return;
      area.setPointerCapture(id);
      press = {
        chart,
        id,
        type,
        x,
        y,
        before: answer ?? guest,
        drag: false,
        ended: false,
      };
    },
    { signal },
  );
  on("pointermove", (event, drawing) => {
    const mouse = event.pointerType === "mouse";
    // The page did not get the lift of this mouse.
    if (press?.id === event.pointerId && mouse && !event.buttons)
      press = undefined;
    if (!press) {
      // A held answer stays, in this chart and in each other part.
      if (event.pointerType !== "touch" && !isHeld())
        show(chart, rowAt(drawing, event), false);
      return;
    }
    if (press.chart !== chart || press.id !== event.pointerId || press.ended)
      return;
    if (!press.drag) {
      const dx = Math.abs(event.clientX - press.x);
      const dy = Math.abs(event.clientY - press.y);
      if (Math.max(dx, dy) <= DRAG) return;
      // The browser scrolls the page with a finger or a pen that goes up or
      // down.
      if (!mouse && dy >= dx) return end();
      press.drag = true;
    }
    show(chart, rowAt(drawing, event), "pointer");
  });
  on("pointerup", (event, drawing) => {
    if (press?.chart !== chart || press.id !== event.pointerId) return;
    if (press.drag || press.ended) return;
    const i = rowAt(drawing, event);
    if (isMine() && answer!.held && answer!.i === i) release();
    else show(chart, i, "pointer");
  });
  area.addEventListener(
    "pointerleave",
    () => {
      if (isMine() && !answer!.held) release();
    },
    { signal },
  );

  on("keydown", (event, { down, rows }) => {
    if (event.ctrlKey || event.metaKey || event.altKey) return;
    // A dialog around the chart stays open.
    if (isMine()) escape(event);
    const last = rows.length - 1;
    const at = isMine() ? answer!.i : undefined;
    const [next, back] = down
      ? ["ArrowDown", "ArrowUp"]
      : ["ArrowRight", "ArrowLeft"];
    const to =
      event.key === next
        ? at === undefined
          ? 0
          : Math.min(last, at + 1)
        : event.key === back
          ? at === undefined
            ? last
            : Math.max(0, at - 1)
          : { Home: 0, End: last }[event.key];
    if (to === undefined) return;
    // At an end, the arrow that goes on scrolls the page.
    if (!event.key.startsWith("Arrow") || to !== at) event.preventDefault();
    show(chart, to, "keys");
  });
  area.addEventListener(
    "blur",
    () => {
      // A window that loses the focus keeps the plot as its active element.
      if (document.activeElement === area) return;
      if (press?.before?.chart === chart && press.before.held === "keys")
        press.before = undefined;
      if (isMine() && answer!.held === "keys") release();
    },
    { signal },
  );
}

/** Lets a chart answer while it is in the page. Returns the function that takes
 * that away. */
export function answerWith(frame: HTMLElement) {
  const area = frame.querySelector<HTMLElement>(".chart-plot") ?? frame;
  const own = new AbortController();
  let last: Drawing | undefined;
  const chart: Chart = { frame, area, drawing: () => (last ??= read()) };
  const read = () => (canAnswer(frame) ? readDrawing(frame) : undefined);
  let isBound = false;
  const change = () => {
    last = undefined;
    if (canAnswer(frame)) {
      if (!isBound) bind(chart, own.signal);
      isBound = true;
      if (!voice) {
        voice = document.createElement("p");
        voice.className = "chart-status";
        voice.setAttribute("role", "status");
        voice.setAttribute("aria-live", "polite");
      }
      if (!voice.isConnected) document.body.append(voice);
      const name =
        frame.closest(".figure")?.querySelector(".claim") ??
        frame.querySelector("caption");
      const label = (name?.textContent ?? "").replace(/\s+/g, " ").trim();
      if (area.ariaLabel !== label) area.ariaLabel = label;
    } else forget(chart);
    if (answer?.chart === chart) {
      const was = answer;
      answer.clear();
      answer = undefined;
      showAgain(was);
    }
    // An answer writes in the drawing, and that is no change of it.
    marks.takeRecords();
  };
  const marks = new MutationObserver((records) => {
    if (records.some(isChange)) change();
  });
  const size = new ResizeObserver(change);

  if (!count) listen();
  count += 1;
  change();
  const all = { characterData: true, childList: true, subtree: true };
  marks.observe(frame, { ...all, attributes: true });
  // The claim names the plot, and it can change alone.
  const claim = frame.closest(".figure")?.querySelector(".claim");
  if (claim) marks.observe(claim, all);
  size.observe(area);
  return () => {
    marks.disconnect();
    size.disconnect();
    own.abort();
    if (press?.chart === chart) press = undefined;
    // A drag in another part can still give an answer back.
    chart.drawing = () => undefined;
    forget(chart);
    count -= 1;
    if (count) return;
    off?.abort();
    voice?.remove();
  };
}

/** What an answer writes, and what `bind` gives the plot. */
const OWN_ATTRIBUTES = new Set([
  "data-scrub",
  "data-own",
  "data-under",
  "tabindex",
  "role",
  "aria-label",
]);
const isOwn = (node: Node) =>
  node instanceof Element && node.matches(".hair, .ring, .scrub, g.chart-svg");
/** Whether a record is a change by the app, and not by an answer. */
export function isChange(record: MutationRecord) {
  const { type, target, attributeName, addedNodes, removedNodes } = record;
  if (target instanceof Element && target.closest(".scrub, g.chart-svg"))
    return false;
  if (type === "attributes") return !OWN_ATTRIBUTES.has(attributeName ?? "");
  if (type === "characterData") return true;
  return [...addedNodes, ...removedNodes].some((node) => !isOwn(node));
}

/**
 * Lets the chart of an element answer a finger, a pointer and the keys, with the
 * texts of its table.
 */
export const useAnswers = <E extends HTMLElement>(): RefCallback<E> =>
  useCallback((frame: E | null) => (frame ? answerWith(frame) : undefined), []);

/**
 * Gives a part that draws its own answers its turn on the page. `now` is its
 * answer, and one that shows takes each other answer away. `show` shows an
 * answer of the part, or none.
 */
export function useTurn<Now extends { held: boolean }>(
  now: Now | undefined,
  show: (now: Now | undefined) => void,
) {
  useLayoutEffect(() => {
    if (!now) return;
    // A peek can come late, after a hold in another part.
    if (!now.held && isHeld()) {
      show(undefined);
      return;
    }
    const own: Guest = {
      held: now.held,
      clear: () => show(undefined),
      // A new object, because React can still have `now` when a drag ends in the
      // frame of its start. The part must take its turn again then.
      again: () => show({ ...now }),
    };
    release();
    dismiss();
    guest = own;
    return () => {
      if (guest === own) guest = undefined;
    };
  }, [now, show]);
}
