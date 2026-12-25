import {
  useEffect,
  useRef,
  useState,
  type KeyboardEvent,
  type PointerEvent,
} from "react";
import { flushSync } from "react-dom";
import { HOME_KEYS, HOME_POSTS, sectionHref } from "./home-data";
import { HomeScheme, scheme } from "./home-scheme";
import { Shell } from "./Shell";
import portraitSrc from "./assets/joe-grey.png";
import "./home.css";

/** A row of a list: one link. `mark` is its number or its date. */
interface Row {
  href: string;
  mark: string;
  date?: boolean;
  name: string;
  note: string;
  slop?: boolean;
}

const KEY: Row[] = HOME_KEYS.map((key, i) => ({
  href: sectionHref(key.section),
  mark: String(i + 1).padStart(2, "0"),
  name: key.name,
  note: key.small,
  slop: key.slop,
}));
const WRITING: Row[] = HOME_POSTS.map((post) => ({
  href: `${sectionHref("Blog")}/${post.slug}`,
  mark: post.date,
  date: true,
  name: post.title,
  note: post.summary,
}));

// Where the title block answers a row. home.css has the same query: there a row
// shows no note of its own.
const READS_OUT = "(hover: hover) and (min-width: 761px)";
const LESS_MOTION = "(prefers-reduced-motion: reduce)";
const matches = (query: string) => window.matchMedia(query).matches;

// The answer of the other rows to a press. The time is --m-press of the kit
// (motion_test.mjs).
const RIPPLE_MS = 90;
const RIPPLE_STEP_MS = 45;

/** The mark of each other row of the list moves, the nearest one first. */
function ripple(row: HTMLElement) {
  if (matches(LESS_MOTION)) return;
  const rows = [...row.closest("ol")!.querySelectorAll("a")];
  const from = rows.findIndex((other) => other === row);
  rows.forEach((other, i) => {
    const mark = other.querySelector(".home-mark");
    if (i === from || !mark) return;
    for (const running of mark.getAnimations()) running.cancel();
    mark.animate(
      { transform: ["none", "translateX(2px)", "none"] },
      { duration: RIPPLE_MS, delay: Math.abs(i - from) * RIPPLE_STEP_MS },
    );
  });
}

function Rows({
  rows,
  onRead,
}: {
  rows: Row[];
  onRead: (row: Row | null) => void;
}) {
  const [pressed, setPressed] = useState<string | null>(null);
  const release = () => setPressed(null);
  // The browser can keep this page for the way back, and then the release of
  // the press that left it never comes.
  useEffect(() => {
    window.addEventListener("pageshow", release);
    return () => window.removeEventListener("pageshow", release);
  }, []);

  function press(row: Row, element: HTMLElement) {
    setPressed(row.href);
    ripple(element);
  }
  function keyDown(row: Row, event: KeyboardEvent<HTMLAnchorElement>) {
    if (event.altKey || event.ctrlKey || event.metaKey || event.shiftKey)
      return;
    if (event.key === "Enter" && !event.repeat) press(row, event.currentTarget);
    const step = { ArrowUp: -1, ArrowDown: 1 }[event.key];
    if (!step) return;
    const next = rows.indexOf(row) + step;
    const links = event.currentTarget.closest("ol")!.querySelectorAll("a");
    if (!links[next]) return;
    event.preventDefault();
    links[next].focus();
  }
  return (
    <ol className="home-rows" onPointerLeave={() => onRead(null)}>
      {rows.map((row) => (
        <li key={row.href}>
          <a
            className="home-row"
            href={row.href}
            data-pressed={pressed === row.href || undefined}
            onPointerEnter={(event) => {
              if (event.pointerType !== "touch") onRead(row);
            }}
            onPointerDown={(event: PointerEvent<HTMLAnchorElement>) => {
              if (event.button === 0) press(row, event.currentTarget);
            }}
            onPointerUp={release}
            onPointerCancel={release}
            onPointerLeave={release}
            onKeyDown={(event) => keyDown(row, event)}
            onKeyUp={release}
            onFocus={() => onRead(row)}
            onBlur={() => {
              release();
              onRead(null);
            }}
          >
            {/* The face moves on a press, and the link that takes it does not. */}
            <span className="home-face">
              {row.date ? (
                <time className="home-mark" dateTime={row.mark}>
                  {row.mark}
                </time>
              ) : (
                <span className="home-mark" aria-hidden="true">
                  {row.mark}
                </span>
              )}
              <span className="home-name">{row.name}</span>{" "}
              <span className="home-note">{row.note}</span>
              <svg
                className="home-arrow"
                viewBox="0 0 16 16"
                aria-hidden="true"
              >
                <path d="M2.5 8h11M9 3.5 13.5 8 9 12.5" />
              </svg>
            </span>
          </a>
        </li>
      ))}
    </ol>
  );
}

function Clock() {
  const [clock, setClock] = useState("--:--:--");
  useEffect(() => {
    const tz = new Intl.DateTimeFormat("en-GB", {
      timeZone: "Europe/London",
      hour: "2-digit",
      minute: "2-digit",
      second: "2-digit",
      hour12: false,
    });
    const tick = () => setClock(tz.format(new Date()));
    tick();
    const timer = setInterval(tick, 1000);
    return () => clearInterval(timer);
  }, []);
  return <span className="home-clock">{clock}</span>;
}

/** It stands when it comes, and then it blinks with uneven gaps. */
function Cursor() {
  const [off, setOff] = useState(false);
  useEffect(() => {
    if (matches(LESS_MOTION)) return;
    let timer: ReturnType<typeof setTimeout>;
    const blink = (next: boolean) => {
      setOff(next);
      timer = setTimeout(
        () => blink(!next),
        next ? 180 + Math.random() * 220 : 400 + Math.random() * 1400,
      );
    };
    blink(false);
    return () => clearTimeout(timer);
  }, []);
  return (
    <span className={`home-cursor${off ? " off" : ""}`} aria-hidden="true" />
  );
}

export function HomePage() {
  // Undefined until the first row answers, so the first words get no wipe.
  const [reading, setReading] = useState<Row | null>();
  const frame = useRef<HTMLDivElement>(null);
  const print = useRef<HTMLDivElement>(null);
  const canvas = useRef<HTMLCanvasElement>(null);

  function read(row: Row | null) {
    if (row && !matches(READS_OUT)) return;
    // React can hold back the answer to a pointer that moves until a later
    // frame. This one is there in the frame of the input.
    flushSync(() => setReading((now) => row ?? (now ? null : now)));
  }

  useEffect(() => {
    let alive = true;
    let started = false;
    let portrait: { destroy(): void } | undefined;
    const reduce = matches(LESS_MOTION);
    // Keep the pre-rendered image without JS. Load the canvas engine on intent.
    const startPortrait = () => {
      if (started || reduce) return;
      started = true;
      void import("./home-portrait.js")
        .then(({ createPortrait }) => {
          if (!alive || !canvas.current || !print.current || !frame.current)
            return;
          portrait = createPortrait({
            canvas: canvas.current,
            host: print.current,
            tapTarget: frame.current,
            src: portraitSrc,
            scheme,
            reduceMotion: reduce,
          });
        })
        .catch(() => {
          started = false;
        });
    };
    const intents = ["pointermove", "pointerdown", "keydown"] as const;
    for (const event of intents)
      window.addEventListener(event, startPortrait, { passive: true });
    return () => {
      alive = false;
      portrait?.destroy();
      for (const event of intents)
        window.removeEventListener(event, startPortrait);
    };
  }, []);

  const words = reading ? " away" : reading === null ? " back" : "";
  return (
    <Shell>
      <div className="home">
        <div className="home-margin">
          <span className="home-place">Scotland</span>
          <Clock />
          <HomeScheme />
        </div>
        <div className="home-title">
          <div className="home-words">
            <div className={`home-own${words}`}>
              <h1>
                Joe McGinley, Scotland.
                <Cursor />
              </h1>
              <p className="commentary">
                Building production grade infra for weekend side quests and
                keeping <a href="https://semgrep.dev">Semgrep</a> online.
              </p>
            </div>
            {/* A screen reader has the name and the note in the row. */}
            {reading && (
              <div
                className={`home-readout${reading.date ? " post" : ""}`}
                aria-hidden="true"
                key={reading.href}
              >
                <p className="home-readout-name">
                  {reading.slop ? (
                    <>
                      <span className="home-struck">Software</span>{" "}
                      <span className="home-slop">Slop&nbsp;</span>factory
                    </>
                  ) : (
                    reading.name
                  )}
                  <Cursor />
                </p>
                <p className="home-readout-note commentary">{reading.note}</p>
              </div>
            )}
          </div>
          <ul className="home-contact">
            <li>
              <a href="mailto:joe@jomcgi.dev">Mail</a>
            </li>
            <li>
              <a
                href="https://github.com/jomcgi"
                target="_blank"
                rel="noreferrer"
              >
                GitHub
              </a>
            </li>
            <li>
              <a
                href="https://linkedin.com/in/jomcgi"
                target="_blank"
                rel="noreferrer"
              >
                LinkedIn
              </a>
            </li>
          </ul>
        </div>
        <div className="home-plate">
          <div
            className="home-portrait"
            ref={frame}
            role="img"
            aria-label="Joe, a greyscale print behind a perforated grille, cut into strips that scatter when you move"
          >
            <div className="home-print" ref={print}>
              <img className="portrait-still" src={portraitSrc} alt="" />
              <canvas ref={canvas} aria-hidden="true" />
            </div>
            <div className="home-holes" />
          </div>
        </div>
        <div className="home-lists">
          <section className="home-key" aria-labelledby="key">
            <h2 id="key">Key</h2>
            <Rows rows={KEY} onRead={read} />
          </section>
          {WRITING.length > 0 && (
            <section className="home-writing" aria-labelledby="writing">
              <h2 id="writing">Writing</h2>
              <a className="home-all" href={sectionHref("Blog")}>
                All posts
              </a>
              <Rows rows={WRITING} onRead={read} />
            </section>
          )}
        </div>
      </div>
    </Shell>
  );
}
