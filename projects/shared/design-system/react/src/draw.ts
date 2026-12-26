// The draw of a part at the Plotted level: README.md, "The draw".
import {
  type RefCallback,
  useCallback,
  useLayoutEffect,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { MOST, type Pace, PEN, type Strokes } from "./strokes.ts";

/** A draw starts when this share of its part is in the window. */
const SHARE = 0.35;
/** In a frame that is higher than the screen, this height of the part is enough,
 * in px. */
const IN_FRAME = 160;
/** A finger that moves farther than this, in px, drags or scrolls. */
const DRAG = 6;
/** The watchdog ends a draw this long after its time, in ms. */
const LATE = 600;

/** What the kit gives a stroke, or nothing if the page is below Plotted. */
function paceOf(part: HTMLElement): Pace | undefined {
  const level = part.closest<HTMLElement>("[data-motion]");
  if (level?.dataset.motion !== "plotted") return undefined;
  const look = getComputedStyle(part);
  const read = (name: string) => look.getPropertyValue(name).trim();
  const [fast, out] = [read("--m-fast"), read("--e-out")];
  // A build tool can write 140ms as .14s.
  const time = parseFloat(fast) * (fast.endsWith("ms") ? 1 : 1000);
  // Without the style of the package the part stays still.
  return time && out ? { fast: time, out, pen: PEN } : undefined;
}

/** The height of a part that must be in the window before its draw starts. In a
 * frame that is as high as its content, nothing says how high the window of the
 * reader is, but it is not higher than the screen. */
function enoughOf({ height }: DOMRectReadOnly) {
  const most = screen.availHeight;
  const enough = SHARE * Math.min(height, innerHeight, most);
  return innerHeight > most ? Math.min(enough, IN_FRAME) : enough;
}

/** The frame of the chart that a part is, holds or stands in. The kit measures
 * this one too, so both start a draw at the same place. */
const frameOf = (part: HTMLElement) =>
  part.closest(".chart") ?? part.querySelector(".chart") ?? part;

/** Whether the reader can have seen the part before the script ran. */
export function wasSeen(part: HTMLElement) {
  const { top, bottom } = frameOf(part).getBoundingClientRect();
  return (
    performance.getEntriesByName("first-contentful-paint").length > 0 &&
    bottom > 0 &&
    top < innerHeight
  );
}

/** Draws the marks of a part once, and calls `done` after it. Returns the
 * function that takes the draw away. A part of `words` is no chart: other words
 * end its draw, and a press does not. */
export function draw(
  part: HTMLElement,
  strokesOf: Strokes,
  pace: Pace,
  done: () => void,
  words = false,
) {
  let own: Animation[] = [];
  let runs = false;
  let watchdog: ReturnType<typeof setTimeout> | undefined;
  const off = new AbortController();

  const stop = () => {
    off.abort();
    marks.disconnect();
    eye.disconnect();
    clearTimeout(watchdog);
    for (const animation of own) animation.cancel();
  };
  const end = () => {
    stop();
    done();
  };

  const go = (from = 0) => {
    runs = true;
    for (const animation of own) {
      animation.play();
      animation.currentTime = from;
    }
    const ends = own.map((each) =>
      Number(each.effect?.getComputedTiming().endTime),
    );
    clearTimeout(watchdog);
    watchdog = setTimeout(end, Math.max(0, ...ends) - from + LATE);
    // A new drawing cancels these, and it has its own end.
    Promise.all(own.map((each) => each.finished)).then(end, () => {});
  };
  /** Puts the strokes on the marks that are there now, at the first frame. */
  const arm = () => {
    const strokes = strokesOf(part, pace).slice(0, MOST);
    if (!strokes.length && !own.length) return;
    const from = Math.max(0, ...own.map((each) => Number(each.currentTime)));
    for (const animation of own) animation.cancel();
    own = strokes.map(
      ({ mark, frames, time, delay = 0, easing = "ease-out" }) => {
        const animation = mark.animate(frames, {
          duration: time,
          delay,
          easing,
          fill: "backwards",
        });
        animation.pause();
        return animation;
      },
    );
    // A new drawing during the draw goes on from the same time.
    if (runs) go(from);
    else look();
  };

  // A new observation reports the frame again.
  let frame = frameOf(part);
  const look = () => {
    eye.unobserve(frame);
    frame = frameOf(part);
    eye.observe(frame);
  };
  const eye = new IntersectionObserver(
    (entries) => {
      const last = entries.at(-1);
      // A page in a hidden tab waits, and so does a part with no marks yet.
      if (!last?.isIntersecting || runs || !own.length || document.hidden)
        return;
      if (last.intersectionRect.height >= enoughOf(last.boundingClientRect))
        go();
    },
    { threshold: Array.from({ length: 101 }, (_, i) => i / 100) },
  );
  // The answer comes before the next paint, so no mark shows before its draw.
  const marks = new MutationObserver(words ? end : arm);
  marks.observe(part, {
    attributes: !words,
    characterData: words,
    childList: true,
    subtree: true,
  });

  const on = <E extends Event>(
    target: EventTarget,
    type: string,
    listener: (event: E) => void,
  ) =>
    target.addEventListener(type, listener as (event: Event) => void, {
      capture: true,
      signal: off.signal,
    });
  /** Whether an event is on a chart that still has a draw. */
  const isOwn = ({ target }: Event) =>
    !words &&
    own.length > 0 &&
    target instanceof Node &&
    frameOf(part).contains(target);
  // The draw ends before the chart answers. A finger or a pen that lands is no
  // press yet, because it can scroll the page: its lift or its sideways drag is
  // the press. A screen reader can send a click alone.
  let finger: PointerEvent | undefined;
  for (const type of ["keydown", "click"])
    on(document, type, (event) => {
      if (isOwn(event)) end();
    });
  on<PointerEvent>(document, "pointerdown", (event) => {
    const press = isOwn(event);
    const mouse = event.pointerType === "mouse";
    // Two fingers are a gesture of the browser.
    finger = press && !mouse && event.isPrimary ? event : undefined;
    if (press && mouse) end();
  });
  on<PointerEvent>(document, "pointermove", (event) => {
    if (!isOwn(event)) return;
    if (finger?.pointerId === event.pointerId) {
      const across = Math.abs(event.clientX - finger.clientX);
      const along = Math.abs(event.clientY - finger.clientY);
      if (Math.max(across, along) <= DRAG) return;
      finger = undefined;
      if (across > along) end();
    } else if (event.pointerType === "mouse" || !event.buttons)
      // A mouse that only moves does not end it. Its answer waits for the end.
      event.stopPropagation();
  });
  on<PointerEvent>(document, "pointerup", (event) => {
    if (finger?.pointerId !== event.pointerId) return;
    finger = undefined;
    if (isOwn(event)) end();
  });
  on(document, "pointercancel", () => {
    finger = undefined;
  });
  on(document, "visibilitychange", look);
  on(window, "beforeprint", end);
  const calm = matchMedia("(prefers-reduced-motion: reduce)");
  on(calm, "change", end);

  if (calm.matches) end();
  else arm();
  return stop;
}

const never = () => () => {};

/** Whether the server made the markup of a component. It stays true. */
export function useBuilt() {
  const [built] = useState(
    useSyncExternalStore(
      never,
      () => false,
      () => true,
    ),
  );
  return built;
}

/** Starts the draw of a part. `built` says that the server made its markup, so
 * the reader can have seen it. It calls `finish` when the part needs no draw any
 * more, and it returns the function that takes the draw away. */
type Begin = (
  part: HTMLElement,
  pace: Pace,
  built: boolean,
  finish: () => void,
) => (() => void) | undefined;

/** Whether a part drew. It draws once, also when it leaves the page and comes
 * back. */
export interface Drawn {
  done: boolean;
}

/** Starts the draw of an element that is in the page. Below Plotted, or after its
 * draw, it does nothing. Returns the function that takes the draw away. */
export function drawOnce(
  part: HTMLElement,
  begin: Begin,
  built: boolean,
  drawn: Drawn,
) {
  const pace = drawn.done ? undefined : paceOf(part);
  return (
    pace &&
    begin(part, pace, built, () => {
      drawn.done = true;
    })
  );
}

/** The ref of an element that draws once. */
export function useOnce<E extends HTMLElement>(begin: Begin): RefCallback<E> {
  const built = useBuilt();
  const drawn = useRef<Drawn>({ done: false });
  const latest = useRef(begin);
  useLayoutEffect(() => {
    latest.current = begin;
  });
  // A ref that gave no function back gets null when React removes the part.
  return useCallback(
    (part: E | null) =>
      part ? drawOnce(part, latest.current, built, drawn.current) : undefined,
    [built],
  );
}

/** Draws the marks of a chart. */
export const beginWith =
  (strokesOf: Strokes): Begin =>
  (part, pace, built, finish) => {
    // What the reader has seen stays. A chart that comes later has no marks yet.
    if (built && wasSeen(part) && strokesOf(part, pace).length) {
      finish();
      return undefined;
    }
    return draw(part, strokesOf, pace, finish);
  };

/**
 * Draws the marks of an element once, when 35% of its chart is in the window.
 * Give the ref that it returns to the element. `strokes` reads the marks from
 * the page. Below Plotted, and with less motion asked, it does nothing.
 */
export function useDraw<E extends HTMLElement>(
  strokes: Strokes,
): RefCallback<E> {
  const latest = useRef(strokes);
  useLayoutEffect(() => {
    latest.current = strokes;
  });
  return useOnce(beginWith((...given) => latest.current(...given)));
}
