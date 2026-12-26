import { useEffect, useRef, type RefObject } from "react";

/* Keys and swipes that move between factory pages. Each move follows a link
 * that is already on the page, so it goes where a click would go, and a page
 * without that link has no move. */

/** Previous and next follow the page's pager; up goes to the parent page. */
export type Move = "prev" | "next" | "up";

/** The link a move follows, if the page has one. */
export function linkFor(root: ParentNode, move: Move) {
  if (move === "up") {
    // The trail ends with this page, which is not a link: the last link is
    // the page above.
    const trail = root.querySelectorAll<HTMLAnchorElement>(".trail a[href]");
    return trail[trail.length - 1];
  }
  return root.querySelector<HTMLAnchorElement>(`.pager a[rel~="${move}"]`);
}

/** The move a link makes, so the page change can slide that way. */
export function moveOf(anchor: Element): Move | undefined {
  const rel = anchor.getAttribute("rel") ?? "";
  if (anchor.closest(".pager")) {
    if (/\bprev\b/.test(rel)) return "prev";
    if (/\bnext\b/.test(rel)) return "next";
  }
  if (anchor.closest(".trail")) return "up";
  return undefined;
}

const keys: Record<string, Move> = {
  ArrowLeft: "prev",
  ArrowRight: "next",
  Escape: "up",
};

const fields =
  'input, textarea, select, [contenteditable]:not([contenteditable="false"]), [role="dialog"], [role="menu"], [role="listbox"]';
/** True when a key press belongs to the thing that has focus. */
export function ownsKeys(target: EventTarget | null) {
  if (!(target instanceof Element)) return false;
  return Boolean(
    target.closest(
      // A strip of tabs moves between its own tabs with the arrow keys.
      `${fields}, .site-menu[open], .factory-bar, .work-tools`,
    ),
  );
}

/** True when the element or one around it scrolls sideways, so a sideways
 * key or swipe scrolls it instead of changing the page. */
function scrollsSideways(target: EventTarget | null, stop: Element) {
  for (
    let element = target instanceof Element ? target : null;
    element && element !== stop;
    element = element.parentElement
  ) {
    if (element.scrollWidth <= element.clientWidth + 1) continue;
    const overflow = getComputedStyle(element).overflowX;
    if (overflow === "auto" || overflow === "scroll") return true;
  }
  return false;
}

/** A swipe is a quick sideways stroke, well away from the screen edges,
 * where the browser has its own back and forward gestures. */
const swipe = { distance: 64, edge: 24, time: 600 };

/** Calls `follow` for each swipe on the element. */
export function onSwipe(
  element: HTMLElement,
  follow: (move: "prev" | "next") => void,
) {
  let start: { x: number; y: number; at: number } | undefined;
  const touchstart = (event: TouchEvent) => {
    const touch = event.touches[0];
    start = undefined;
    if (
      !touch ||
      event.touches.length > 1 ||
      // On a zoomed page a sideways stroke pans the view.
      (window.visualViewport?.scale ?? 1) > 1.01 ||
      touch.clientX < swipe.edge ||
      touch.clientX > window.innerWidth - swipe.edge ||
      scrollsSideways(event.target, element)
    )
      return;
    start = { x: touch.clientX, y: touch.clientY, at: performance.now() };
  };
  const touchend = (event: TouchEvent) => {
    const touch = event.changedTouches[0];
    const from = start;
    start = undefined;
    if (!from || !touch || performance.now() - from.at > swipe.time) return;
    const dx = touch.clientX - from.x;
    const dy = touch.clientY - from.y;
    // Mostly sideways, and not the end of selecting text.
    if (Math.abs(dx) < swipe.distance || Math.abs(dx) < 2 * Math.abs(dy))
      return;
    if (!document.getSelection()?.isCollapsed) return;
    // The page follows the finger: a swipe to the left brings the next one.
    follow(dx < 0 ? "next" : "prev");
  };
  const cancel = () => (start = undefined);
  element.addEventListener("touchstart", touchstart, { passive: true });
  element.addEventListener("touchend", touchend, { passive: true });
  element.addEventListener("touchcancel", cancel, { passive: true });
  return () => {
    element.removeEventListener("touchstart", touchstart);
    element.removeEventListener("touchend", touchend);
    element.removeEventListener("touchcancel", cancel);
  };
}

/** The first row that shows under an edge of the window. */
const firstUnder = (rows: readonly HTMLElement[], edge: number) =>
  rows.find((row) => row.getBoundingClientRect().top >= edge - 1);
/** Puts the focus on a row. The row comes into view at once, and never under the
 * tools that stay over the rows. */
export function bringRow(row: HTMLElement, tools?: HTMLElement | null) {
  row.focus({ preventScroll: true });
  const { top, bottom } = row.getBoundingClientRect();
  const over = top - (tools?.getBoundingClientRect().bottom ?? 0) - 2;
  const under = bottom - window.innerHeight + 8;
  if (over < 0) window.scrollBy(0, over);
  else if (under > 0) window.scrollBy(0, under);
}
/** True for a key press that a list can take: no field, no menu, no dialog and
 * no other control has it. */
const forList = (event: KeyboardEvent) =>
  !(
    event.defaultPrevented ||
    event.isComposing ||
    event.altKey ||
    event.ctrlKey ||
    event.metaKey ||
    isCovered()
  );

/** The keys of a console: "/" goes to the search, and the up and down arrows go
 * from row to row. Enter is the click of the link itself. */
export function useListKeys({
  search,
  list,
  tools,
  more,
}: {
  search: () => HTMLElement | null | undefined;
  /** The links of the rows, in order. */
  list: () => HTMLElement[];
  /** The part that stays over the rows. */
  tools: () => HTMLElement | null | undefined;
  /** The reader goes down from the last row. */
  more: () => void;
}) {
  const now = useRef({ search, list, tools, more });
  useEffect(() => {
    now.current = { search, list, tools, more };
  });
  useEffect(() => {
    const keydown = (event: KeyboardEvent) => {
      if (!forList(event)) return;
      const target = event.target as Element;
      const { search, list, tools, more } = now.current;
      if (event.key === "/" && !event.repeat) {
        if (target.closest(fields)) return;
        event.preventDefault();
        const field = search();
        const top = field?.getBoundingClientRect().top ?? 0;
        field?.focus({ preventScroll: top >= 0 && top < window.innerHeight });
        return;
      }
      const step = { ArrowUp: -1, ArrowDown: 1 }[event.key];
      if (!step || event.shiftKey) return;
      const rows = list();
      const at = rows.indexOf(target as HTMLElement);
      // Another control that has the focus keeps its keys.
      if (at < 0 && !target.matches("body, #factory-content")) return;
      const edge = tools()?.getBoundingClientRect().bottom ?? 0;
      const row = at < 0 ? firstUnder(rows, edge) : rows[at + step];
      // The list has the key also at its two ends, so the page never scrolls.
      if (row || at >= 0) event.preventDefault();
      if (row) bringRow(row, tools());
      else if (at >= 0 && step > 0) more();
    };
    window.addEventListener("keydown", keydown);
    return () => window.removeEventListener("keydown", keydown);
  }, []);
}

/** True while a sheet or another modal dialog is over the page. */
export const isCovered = () => document.querySelector("dialog[open]") !== null;

/** Moves between pages with ← and →, Esc, and sideways swipes. */
export function useMoves(root: RefObject<HTMLElement | null>) {
  useEffect(() => {
    const element = root.current;
    if (!element) return;
    const follow = (move: Move) => {
      const link = linkFor(element, move);
      if (!link) return false;
      link.click();
      return true;
    };
    // On the window, so a layer such as a menu or a hover card handles its
    // own Escape first and marks the event.
    const keydown = (event: KeyboardEvent) => {
      const move = keys[event.key];
      if (
        !move ||
        event.defaultPrevented ||
        event.isComposing ||
        event.repeat ||
        event.altKey ||
        event.ctrlKey ||
        event.metaKey ||
        event.shiftKey ||
        isCovered() ||
        ownsKeys(event.target) ||
        (move !== "up" && scrollsSideways(event.target, element))
      )
        return;
      if (follow(move)) event.preventDefault();
    };
    window.addEventListener("keydown", keydown);
    const still = onSwipe(element, follow);
    return () => {
      window.removeEventListener("keydown", keydown);
      still();
    };
  }, [root]);
}
