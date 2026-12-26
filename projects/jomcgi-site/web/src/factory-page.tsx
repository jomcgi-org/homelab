import {
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
  type MouseEvent,
} from "react";
import { flushSync } from "react-dom";
import { Heading } from "@astryxdesign/core/Heading";
import { Tab, TabList } from "@astryxdesign/core/TabList";
import { VisuallyHidden } from "@astryxdesign/core/VisuallyHidden";
import { Shell } from "./Shell";
import { Pages } from "./factory/Pages";
import {
  createLoader,
  factoryRoute,
  formatClock,
  formatInstant,
  paths,
  type Snapshot,
} from "./factory/data";
import { recall, remember, type Memory } from "./factory/memory";
import { moveOf, useMoves, type Move } from "./factory/moves";
import { ActionsContext, type Actions } from "./factory/parts";
import "./factory/page.css";

/** A change of page fades the old one out, then the new one in, so two
 * pages of text never show at once. The new page, with its scroll position,
 * is drawn before the fade starts. The site header and the factory's own
 * bar stay still (page.css). A move to the previous or next issue also
 * slides that way. A reader who asks for less motion gets the change at
 * once. */
function fade(update: () => void, move?: Move) {
  const start = document.startViewTransition?.bind(document);
  if (!start || window.matchMedia("(prefers-reduced-motion: reduce)").matches)
    return update();
  const root = document.documentElement;
  const turn = ++turns;
  if (move) root.dataset.factoryMove = move;
  else delete root.dataset.factoryMove;
  start(() => flushSync(update))
    .finished.catch(() => {})
    .finally(() => {
      // A later move that started during this one keeps its own slide.
      if (turn === turns) delete root.dataset.factoryMove;
    });
}
/** Counts page changes, so a finished one clears only its own slide. */
let turns = 0;

/** How the reader came to the address, which decides where the page rests.
 * A `stay` is a change the reader made on the page itself, such as a
 * filter: the page keeps its scroll position and its focus. */
type Place = {
  url: string;
  arrival: "load" | "link" | "history" | "stay";
  move?: Move | undefined;
};
/** The parts of an address: the path, the query and the fragment. */
function parts(url: string) {
  const [rest = "", hash] = url.split("#") as [string, string | undefined];
  const [path = "", search = ""] = rest.split("?") as [string, string?];
  return { path, search, hash };
}
const pathOf = (url: string) => parts(url).path;
/** An issue and a session keep the list the reader opened them from. */
const inList = (path: string) =>
  ["issues", "sessions"].includes(factoryRoute(path).kind ?? "");
/** The tab of the factory's bar a path belongs to. */
function sectionOf(path: string) {
  const { kind } = factoryRoute(path);
  if (kind === "metrics") return "metrics";
  return kind === "work" || inList(path) ? "work" : "overview";
}

/** Quiet blocks hold the page's shape while the first snapshot loads. That
 * can take more than a minute on a weak connection, so after some seconds the
 * first block says that the page still loads. */
function Pending() {
  const [slow, setSlow] = useState(false);
  useEffect(() => {
    const timer = window.setTimeout(() => setSlow(true), 5_000);
    return () => window.clearTimeout(timer);
  }, []);
  return (
    <div className="pending">
      {/* It is there from the start: a screen reader speaks its changes. */}
      <div role="status">{slow && "Still loading the latest snapshot."}</div>
      <div />
      <div />
    </div>
  );
}

/** All deep links hydrate the same pre-rendered shell before reading the URL. */
export function FactoryPage() {
  const [place, setPlace] = useState<Place>({
    url: "",
    arrival: "load",
  });
  const { path, search, hash } = parts(place.url);
  const [load] = useState(createLoader);
  const [snapshot, setSnapshot] = useState<Snapshot | null>(null);
  const latest = useRef<Snapshot | null>(null);
  const [error, setError] = useState(false);
  const requested = useRef(place);
  const [request, setRequest] = useState(place);
  const requestPath = pathOf(request.url);
  const visit = useCallback((next: Place) => {
    requested.current = next;
    setRequest(next);
    if (pathOf(next.url) === shown.current) setPlace(next);
  }, []);
  const saving = useRef(0);
  const factory = useRef<HTMLDivElement>(null);
  useMoves(factory);
  const poll = useRef<() => void>(() => {});
  const pollDue = useRef(false);
  useEffect(() => {
    const timer = window.setInterval(() => {
      pollDue.current = true;
      poll.current();
    }, 60_000);
    return () => window.clearInterval(timer);
  }, []);
  /** The path of the page on screen. */
  const shown = useRef("");
  shown.current = path;
  useEffect(() => {
    if (!requestPath) return;
    const controller = new AbortController();
    let pending = false;
    let uncommittedPoll = false;
    async function refresh(readManifest = false) {
      if (pending) return;
      pending = true;
      const previous = readManifest ? null : latest.current;
      try {
        const next = await load(controller.signal, requestPath, previous);
        const commit = () => {
          if (
            controller.signal.aborted ||
            pathOf(requested.current.url) !== requestPath
          )
            return;
          if (readManifest) uncommittedPoll = false;
          latest.current = next;
          setSnapshot(next);
          setPlace(requested.current);
          if (!previous) setError(false);
        };
        if (
          !controller.signal.aborted &&
          shown.current &&
          shown.current !== requestPath
        )
          fade(commit, requested.current.move);
        else commit();
      } catch {
        if (!controller.signal.aborted) {
          if (readManifest) uncommittedPoll = false;
          setPlace(requested.current);
          setError(true);
        }
      } finally {
        pending = false;
        if (!controller.signal.aborted && pollDue.current) poll.current();
      }
    }
    poll.current = () => {
      if (pending) {
        pollDue.current = true;
        return;
      }
      pollDue.current = false;
      uncommittedPoll = true;
      void refresh(true);
    };
    void refresh();
    return () => {
      if (uncommittedPoll) pollDue.current = true;
      controller.abort();
      poll.current = () => {};
    };
  }, [load, requestPath]);
  useEffect(() => {
    const here = () =>
      window.location.pathname + window.location.search + window.location.hash;
    visit({ url: here(), arrival: "load" });
    const moved = (event: Event) => {
      // A link's own entry can raise a late hashchange for the address the
      // page already went to. That is not a move through history.
      if (event.type === "hashchange" && here() === requested.current.url)
        return;
      window.clearTimeout(saving.current);
      visit({ url: here(), arrival: "history" });
    };
    // The page restores its own scroll position: the browser would do it
    // before the page for that address is drawn.
    const restoration = window.history.scrollRestoration;
    window.history.scrollRestoration = "manual";
    const scrolled = () => {
      window.clearTimeout(saving.current);
      if (window.location.pathname !== shown.current) return;
      saving.current = window.setTimeout(() => {
        if (window.location.pathname === shown.current)
          remember({ y: Math.round(window.scrollY) });
      }, 150);
    };
    window.addEventListener("popstate", moved);
    window.addEventListener("hashchange", moved);
    window.addEventListener("scroll", scrolled, { passive: true });
    return () => {
      window.clearTimeout(saving.current);
      window.history.scrollRestoration = restoration;
      window.removeEventListener("popstate", moved);
      window.removeEventListener("hashchange", moved);
      window.removeEventListener("scroll", scrolled);
    };
  }, [visit]);
  const ready = snapshot !== null || error;
  useEffect(() => {
    const named = document.querySelector<HTMLElement>("[data-title]");
    // The story is the section's first page: its tab reads "Factory".
    const name =
      named?.dataset.title ??
      document.querySelector("h1")?.textContent ??
      "Factory";
    document.title = `${name && name !== "Factory" ? `${name} · ` : ""}Factory · jomcgi.dev`;
  }, [snapshot, path]);
  useEffect(() => {
    if (!ready || place.arrival === "stay") return;
    const memory = recall();
    const content = document.getElementById("factory-content");
    const target = hash ? document.getElementById(hash) : null;
    const remembered = place.arrival === "link" ? undefined : memory.y;
    // The row a link back names: the issue in its list, the session in its
    // issue's history.
    const row = memory.select
      ? [...document.querySelectorAll<HTMLElement>("[data-select]")].find(
          (element) => element.dataset.select === memory.select,
        )
      : undefined;
    if (remembered !== undefined) {
      // Back, Forward and reload return to where the reader was.
      window.scrollTo(0, remembered);
      if (place.arrival === "history")
        (target ?? content)?.focus({ preventScroll: true });
    } else if (target) {
      target.focus({ preventScroll: true });
      target.scrollIntoView?.();
    } else if (place.arrival === "link" && row) {
      // A link back to a list lands on the row the reader came from.
      row.scrollIntoView?.({ block: "center" });
      (row.querySelector<HTMLElement>("a.record") ?? row).focus({
        preventScroll: true,
      });
    } else if (place.arrival !== "load") {
      // A new page starts at its top, with the site header in view.
      window.scrollTo(0, 0);
      content?.focus({ preventScroll: true });
    }
    // A first visit stays where the browser put it, and takes no focus.
  }, [place, hash, ready]);

  /** Makes the history entry for an address the reader goes to from here.
   * A jump within the page keeps its open folds and list lengths. An issue
   * or a session keeps the list of results the reader opened it from. */
  const entry = (target: URL, back?: string): { factory: Memory } | null => {
    const here = window.location.pathname;
    const memory = recall();
    const next: Memory = {};
    if (target.pathname === here) {
      if (memory.open) next.open = memory.open;
      if (memory.more) next.more = memory.more;
      if (memory.from) next.from = memory.from;
    }
    if (inList(target.pathname)) {
      const from =
        factoryRoute(here).kind === "work"
          ? here + window.location.search
          : inList(here)
            ? memory.from
            : undefined;
      if (from) next.from = from;
    }
    if (back) next.select = back;
    return Object.keys(next).length ? { factory: next } : null;
  };

  const navigate = (event: MouseEvent<HTMLDivElement>) => {
    if (
      event.defaultPrevented ||
      event.button !== 0 ||
      event.metaKey ||
      event.ctrlKey ||
      event.shiftKey ||
      event.altKey
    )
      return;
    const anchor = (event.target as Element).closest("a");
    if (!anchor || anchor.target || anchor.hasAttribute("download")) return;
    const url = new URL(anchor.href);
    if (
      url.origin !== window.location.origin ||
      !/^\/factory(?:\/|$)/.test(url.pathname)
    )
      return;
    event.preventDefault();
    window.clearTimeout(saving.current);
    const within = url.pathname === window.location.pathname;
    if (window.location.pathname === shown.current) {
      const row = anchor.closest<HTMLElement>("[data-select]");
      remember({
        y: Math.round(window.scrollY),
        // The row the reader opens is marked when they come back.
        ...(row && !within ? { select: row.dataset.select } : {}),
      });
    }
    const target = url.pathname + url.search + url.hash;
    window.history.pushState(entry(url, anchor.dataset.return), "", target);
    visit({
      url: target,
      // A change of filter keeps the reader's place and focus.
      arrival: within && anchor.closest("[data-stay]") ? "stay" : "link",
      move: moveOf(anchor),
    });
  };

  const actions = useMemo<Actions>(
    () => ({
      go(address, { replace = false, stay = false } = {}) {
        const url = new URL(address, window.location.origin);
        const target = url.pathname + url.search + url.hash;
        if (replace)
          window.history.replaceState(window.history.state, "", target);
        else {
          if (window.location.pathname === shown.current)
            remember({ y: Math.round(window.scrollY) });
          const memory = recall();
          const within = url.pathname === window.location.pathname;
          window.history.pushState(
            within && memory.more ? { factory: { more: memory.more } } : null,
            "",
            target,
          );
        }
        visit({ url: target, arrival: stay ? "stay" : "link" });
      },
      reload() {
        pollDue.current = true;
        poll.current();
      },
    }),
    [visit],
  );

  const section = sectionOf(requestPath || path);
  return (
    <Shell current="/factory">
      <div className="factory" onClick={navigate} ref={factory}>
        <a className="skip-link" href="#factory-content">
          Skip to factory content
        </a>
        {/* The factory's own bar: its three views, on every page. */}
        <div className="factory-bar">
          <TabList value={section} onChange={() => {}} aria-label="Factory">
            <Tab value="overview" label="Overview" href="/factory" />
            <Tab value="work" label="Work" href={paths.work} />
            <Tab value="metrics" label="Metrics" href={paths.metrics} />
          </TabList>
          {snapshot && (
            <p className="factory-bar-time">
              <VisuallyHidden>Snapshot of </VisuallyHidden>
              <time dateTime={snapshot.manifest.generatedAt}>
                {formatClock(snapshot.manifest.generatedAt)}
              </time>
            </p>
          )}
        </div>
        <div id="factory-content" tabIndex={-1}>
          {snapshot?.story?.notice && (
            <p className="notice">{snapshot.story.notice}</p>
          )}
          {error && (
            <p role="status" className="unavailable">
              Latest snapshot not available.
              {snapshot
                ? ` Showing the snapshot from ${formatInstant(snapshot.manifest.generatedAt)}.`
                : " Trying again."}
            </p>
          )}
          {snapshot ? (
            <ActionsContext.Provider value={actions}>
              <Pages
                key={path}
                snapshot={snapshot}
                path={path}
                search={search}
                hash={hash}
              />
            </ActionsContext.Provider>
          ) : (
            <>
              <header className="factory-lead page-lead">
                <Heading level={1}>Factory</Heading>
                <p className="facts commentary">
                  A software factory: coding agents take each issue from its
                  brief, through review, to a merged pull request.
                </p>
              </header>
              {!error && <Pending />}
            </>
          )}
        </div>
      </div>
    </Shell>
  );
}
