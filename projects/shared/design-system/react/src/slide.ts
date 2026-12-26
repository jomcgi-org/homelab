// The rows of a table slide to their new places: Sort in kit/src/script/motion.js.
// Change a time or a rule there first.
import { type RefObject, useLayoutEffect, useRef } from "react";
import { MOST } from "./strokes.ts";

/** The watchdog ends a move this long after its time, in ms. */
const LATE = 600;

type Boxes = ReadonlyMap<Element, DOMRect>;
const boxesOf = (body: HTMLTableSectionElement): Boxes =>
  new Map([...body.rows].map((row) => [row, row.getBoundingClientRect()]));

/** The time and the curve of a move, or nothing when each change is a cut. The
 * page has the tokens only at a motion level. */
function timeOf(body: Element) {
  const tokens = getComputedStyle(body);
  const read = (name: string) => tokens.getPropertyValue(name).trim();
  const [base, easing] = [read("--m-base"), read("--e-out")];
  // A build tool can write 200ms as .2s.
  const duration = parseFloat(base) * (base.endsWith("ms") ? 1 : 1000);
  return duration > 0 && easing ? { duration, easing } : undefined;
}

/** How far a box is from the middle of the window. A box that is more than the
 * height of the window outside it is out of sight. */
const farOf = ({ top, bottom }: DOMRect) =>
  bottom < -innerHeight || top > 2 * innerHeight
    ? Infinity
    : Math.abs(top + bottom - innerHeight) / 2;

/** Moves each row from its old box to its place now, and returns the function
 * that ends the move. In a long table only the nearest rows move. */
function slide(body: HTMLTableSectionElement, before: Boxes) {
  const calm = matchMedia("(prefers-reduced-motion: reduce)");
  const time = calm.matches ? undefined : timeOf(body);
  if (!time) return undefined;
  const own = [...boxesOf(body)]
    .flatMap(([row, now]) => {
      const was = before.get(row);
      if (!was || was.top === now.top) return [];
      const far = Math.min(farOf(was), farOf(now));
      return far < Infinity ? [{ row, way: was.top - now.top, far }] : [];
    })
    .sort((a, b) => a.far - b.far)
    .slice(0, MOST)
    .map(({ row, way }) =>
      row.animate({ transform: [`translateY(${way}px)`, "none"] }, time),
    );
  const off = new AbortController();
  const end = () => {
    off.abort();
    clearTimeout(watchdog);
    for (const animation of own) animation.cancel();
  };
  const watchdog = setTimeout(end, time.duration + LATE);
  // The next move cancels these, and it has its own end.
  Promise.all(own.map(({ finished }) => finished)).then(end, () => {});
  addEventListener("beforeprint", end, { signal: off.signal });
  calm.addEventListener("change", end, { signal: off.signal });
  return end;
}

/** Slides the rows of a table body after a sort. Call `leave` in the input,
 * before `order` changes: a row starts from where the reader sees it then, also
 * in the middle of another move. */
export function useSlide(
  order: unknown,
): [body: RefObject<HTMLTableSectionElement | null>, leave: () => void] {
  const body = useRef<HTMLTableSectionElement>(null);
  const before = useRef<Boxes>(undefined);
  const end = useRef<() => void>(undefined);
  useLayoutEffect(() => {
    if (!body.current || !before.current) return;
    end.current?.();
    end.current = slide(body.current, before.current);
    before.current = undefined;
  }, [order]);
  useLayoutEffect(() => () => end.current?.(), []);
  const leave = () => {
    if (body.current) before.current = boxesOf(body.current);
  };
  return [body, leave];
}
