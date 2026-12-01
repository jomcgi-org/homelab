import { useEffect, useRef, useState, type MouseEvent } from "react";
import { flushSync } from "react-dom";
import { Heading } from "@astryxdesign/core/Heading";
import { Shell } from "./Shell";
import { Pages, NotAvailable } from "./factory/Pages";
import { formatInstant, useSnapshot } from "./factory/data";
import { recall, remember } from "./factory/memory";
import { moveOf, useMoves, type Move } from "./factory/moves";
import "./factory/page.css";

/** A change of page cross-fades, so the eye keeps its place. The new page,
 * with its scroll position, is drawn before the fade starts. A move to the
 * previous or next issue also slides that way (page.css). A reader who asks
 * for less motion gets the change at once. */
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

/** How the reader came to the address, which decides where the page rests. */
type Place = { url: string; arrival: "load" | "link" | "history" };

/** All deep links hydrate the same pre-rendered shell before reading the URL. */
export function FactoryPage() {
  const { snapshot, error } = useSnapshot();
  const [place, setPlace] = useState<Place>({
    url: "/factory",
    arrival: "load",
  });
  const [path, hash] = place.url.split("#") as [string, string | undefined];
  const saving = useRef(0);
  const factory = useRef<HTMLDivElement>(null);
  useMoves(factory);
  /** The path of the page on screen. */
  const shown = useRef("");
  shown.current = path;
  useEffect(() => {
    const here = () => window.location.pathname + window.location.hash;
    setPlace({ url: here(), arrival: "load" });
    const moved = () => {
      window.clearTimeout(saving.current);
      const go = () => setPlace({ url: here(), arrival: "history" });
      // Back and Forward within one page scroll; only a new page fades.
      if (window.location.pathname === shown.current) go();
      else fade(go);
    };
    // The page restores its own scroll position: the browser would do it
    // before the page for that address is drawn.
    const restoration = window.history.scrollRestoration;
    window.history.scrollRestoration = "manual";
    const scrolled = () => {
      window.clearTimeout(saving.current);
      saving.current = window.setTimeout(
        () => remember({ y: Math.round(window.scrollY) }),
        150,
      );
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
  }, []);
  const ready = snapshot !== null || error;
  useEffect(() => {
    const named = document.querySelector<HTMLElement>("[data-title]");
    // The story is the section's first page: its tab reads "Factory".
    const name =
      named?.dataset.title ??
      document.querySelector("h1")?.textContent ??
      "Factory story";
    document.title = `${name ? `${name} · ` : ""}Factory · jomcgi.dev`;
  }, [snapshot, path]);
  useEffect(() => {
    if (!ready) return;
    const content = document.getElementById("factory-content");
    const target = hash ? document.getElementById(hash) : null;
    const remembered = place.arrival === "link" ? undefined : recall().y;
    if (remembered !== undefined) {
      // Back, Forward and reload return to where the reader was.
      window.scrollTo(0, remembered);
      if (place.arrival === "history")
        (target ?? content)?.focus({ preventScroll: true });
    } else if (target) {
      target.focus({ preventScroll: true });
      target.scrollIntoView?.();
    } else if (place.arrival !== "load") {
      // A new page starts at its top, with the site header in view.
      window.scrollTo(0, 0);
      content?.focus({ preventScroll: true });
    }
    // A first visit stays where the browser put it, and takes no focus.
  }, [place, hash, ready]);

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
    remember({ y: Math.round(window.scrollY) });
    // A jump within the page keeps its open lists in the new entry.
    const within = url.pathname === window.location.pathname;
    window.history.pushState(
      within ? { factory: { open: recall().open } } : null,
      "",
      url.pathname + url.search + url.hash,
    );
    const go = () =>
      setPlace({ url: url.pathname + url.hash, arrival: "link" });
    // A jump within the page scrolls; only a new page fades.
    if (within) go();
    else fade(go, moveOf(anchor));
  };

  return (
    <Shell current="/factory">
      <div className="factory" onClick={navigate} ref={factory}>
        <a className="skip-link" href="#factory-content">
          Skip to factory content
        </a>
        <div id="factory-content" tabIndex={-1}>
          {snapshot?.story?.notice && (
            <p className="notice">{snapshot.story.notice}</p>
          )}
          {error && (
            <p role="status" className="unavailable">
              Latest snapshot not available.
              {snapshot
                ? ` Showing the snapshot from ${formatInstant(snapshot.manifest.generatedAt)}.`
                : " Trying again every minute."}
              {!snapshot && !/^\/factory\/?$/.test(path) && (
                <>
                  {" "}
                  <a href="/factory">Factory overview</a>
                </>
              )}
            </p>
          )}
          {snapshot ? (
            <Pages key={path} snapshot={snapshot} path={path} hash={hash} />
          ) : (
            <>
              <header className="lead">
                <Heading level={1}>Factory story</Heading>
                <p>
                  Follow the work from a project to the change that shipped.
                </p>
              </header>
              {[
                "Story",
                "Projects",
                "Statistics",
                "Work in progress",
                "Recently merged",
              ].map((label) => (
                <section key={label}>
                  <Heading level={2}>{label}</Heading>
                  {/* Quiet while the first snapshot loads. */}
                  {error ? (
                    <NotAvailable label={label} />
                  ) : (
                    <div className="pending" aria-hidden="true" />
                  )}
                </section>
              ))}
            </>
          )}
        </div>
      </div>
    </Shell>
  );
}
