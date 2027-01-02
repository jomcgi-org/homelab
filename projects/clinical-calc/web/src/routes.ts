import { useEffect, useRef, useState } from "react";
import type { Mode } from "./calculator/state";

export type View = "calculator" | "verification" | "api";

/** The address of each view. The build writes one HTML file for each. */
export const PATHS: Record<View, string> = {
  calculator: "/",
  verification: "/docs/",
  api: "/docs/api/",
};

/** The same titles as in the HTML files. */
const TITLES: Record<View, string> = {
  calculator: "Local anaesthetic calculator",
  verification: "Scenarios & formulas - Local anaesthetic calculator",
  api: "Rust API - Local anaesthetic calculator",
};

/** Parts that had another id when the address was `#/verification/<id>`. */
const OLD_SECTIONS: Record<string, string> = {
  how: "how-it-works",
  scenarios: "bdd-specs",
  fixes: "bdd-specs",
  wasm: "wasm-abi",
};

export interface Route {
  view: View;
  /** The case of this step of the history. */
  mode: Mode;
  /** The id of a part of the view, from `/docs/#<id>`. */
  section: string | null;
  /** The number of moves since the page opened. */
  moves: number;
}

/**
 * The mark of a step of the browser history that showed a test scenario. It is
 * the only thing that this site keeps there: no value of a case is in it.
 */
const markOf = (mode: Mode) => (mode === "example" ? { mode } : null);
const modeNow = (): Mode =>
  (window.history.state as { mode?: unknown } | null)?.mode === "example"
    ? "example"
    : "working";

/** Removes the mark of a test scenario that is gone, for example by a reload. */
export const unmark = () => window.history.replaceState(null, "");

function viewAt(pathname: string): View | undefined {
  const path = pathname.endsWith("/") ? pathname : `${pathname}/`;
  return (Object.keys(PATHS) as View[]).find((view) => PATHS[view] === path);
}

/** The view that the address names. Replaces an old address, `#/api/<id>`. */
function read(): Omit<Route, "moves"> {
  const old = /^#\/([^/]*)\/?(.*)$/.exec(window.location.hash);
  if (old) {
    const [, first, part = ""] = old;
    const view =
      first === "verification" || first === "api" ? first : "calculator";
    const section = Object.hasOwn(OLD_SECTIONS, part)
      ? OLD_SECTIONS[part]
      : part;
    window.history.replaceState(
      window.history.state,
      "",
      PATHS[view] + (section ? `#${section}` : ""),
    );
  }
  return {
    view: viewAt(window.location.pathname) ?? "calculator",
    mode: modeNow(),
    section: window.location.hash.slice(1) || null,
  };
}

/**
 * Opens an address of this site without a load, so the form keeps its values.
 * A link keeps the case that is open.
 */
export function navigate(href: string, mode: Mode = modeNow()) {
  const { history, location } = window;
  // As a browser does: a second click on a link adds no step to the history.
  if (new URL(href, location.href).href === location.href && mode === modeNow())
    history.replaceState(markOf(mode), "", href);
  else history.pushState(markOf(mode), "", href);
  // The browser sends this event for Back and Forward, but not for pushState.
  window.dispatchEvent(new PopStateEvent("popstate"));
}

/** Takes a plain click on a link to a view. The browser keeps each other one. */
function follow(event: MouseEvent) {
  if (
    event.defaultPrevented ||
    event.button !== 0 ||
    event.metaKey ||
    event.ctrlKey ||
    event.shiftKey ||
    event.altKey
  )
    return;
  const link = (event.target as Element).closest<HTMLAnchorElement>("a[href]");
  if (!link || link.target || link.hasAttribute("download")) return;
  const url = new URL(link.href, window.location.href);
  if (url.origin !== window.location.origin || !viewAt(url.pathname)) return;
  event.preventDefault();
  navigate(url.pathname + url.search + url.hash);
}

/** The view that the address names. */
export function useRoute(): Route {
  const [route, setRoute] = useState<Route>(() => ({ ...read(), moves: 0 }));
  useEffect(() => {
    const move = () => {
      const next = read();
      setRoute(({ moves }) => ({ ...next, moves: moves + 1 }));
    };
    window.addEventListener("popstate", move);
    document.addEventListener("click", follow);
    return () => {
      window.removeEventListener("popstate", move);
      document.removeEventListener("click", follow);
    };
  }, []);
  return route;
}

/**
 * Moves the focus to the named part of a view, or to its title. Returns the ref
 * of the title. The first page of a visit keeps the focus of the browser.
 */
export function useArrival(route: Route) {
  const heading = useRef<HTMLHeadingElement>(null);
  useEffect(() => {
    document.title = TITLES[route.view];
    const part = route.section && document.getElementById(route.section);
    if (part) {
      if (part instanceof HTMLDetailsElement) part.open = true;
      part.focus({ preventScroll: true });
      part.scrollIntoView();
    } else if (route.moves > 0) {
      heading.current?.focus({ preventScroll: true });
      window.scrollTo(0, 0);
    }
  }, [route]);
  return heading;
}
