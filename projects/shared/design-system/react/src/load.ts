// The data state of a part: part.js in kit/src/script. Change a word, a time or
// a form there first.

/** A shorter load shows no word, in ms. */
export const WAIT = 400;
const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;

/** What a part says when it does not have its data. */
export type Load = "loading" | "empty" | "failed";
/** Why the data did not come. The part has the sentence. */
export type Cause = "offline" | "timeout" | "access" | "missing" | "source";
/** A time with its zone, such as 2026-12-22T09:08Z. */
export type PartTime =
  `${string}T${string}${"Z" | `+${string}` | `-${string}`}`;
/** How long the data stays fresh, such as PT15M, PT1H or P7D. */
export type PartSpan = `PT${number}M` | `PT${number}H` | `P${number}D`;

export const CAUSES: ReadonlyMap<string, string> = new Map<Cause, string>([
  ["offline", "This device is offline."],
  ["timeout", "The source did not answer in time."],
  ["access", "You do not have access to this data."],
  ["missing", "The source does not have this data."],
  ["source", "The source has a fault."],
]);
export const NO_CAUSE = "The cause is not known.";

const LOADS: readonly Load[] = ["loading", "empty", "failed"];

/** Another value is no state, so it hides no data. */
export const loadOf = (text: string | undefined) =>
  LOADS.find((load) => load === text);

export function spanOf(text = "") {
  const [, count, unit, days] = /^(?:PT(\d+)([MH])|P(\d+)D)$/.exec(text) ?? [];
  if (days) return Number(days) * DAY;
  return count ? Number(count) * (unit === "H" ? HOUR : MINUTE) : undefined;
}

/** A time with its zone. Each other text gives undefined. */
export function timeOf(text = "") {
  const [, year, month, day] =
    /^(\d{4})-(\d\d)-(\d\d)T\d\d:\d\d(?::\d\d(?:\.\d+)?)?(?:Z|[+-]\d\d:\d\d)$/.exec(
      text,
    ) ?? [];
  // The browser reads 30 February as a day of March.
  const date = new Date(Date.UTC(Number(year), Number(month) - 1, Number(day)));
  if (date.getUTCMonth() !== Number(month) - 1) return undefined;
  if (date.getUTCDate() !== Number(day)) return undefined;
  const time = Date.parse(text);
  return Number.isNaN(time) ? undefined : time;
}

/** The forms that each attribute can have, for the console. */
export const FORMS = {
  "data-load": LOADS.join(", "),
  "data-cause": [...CAUSES.keys()].join(", "),
  "data-fresh": "a time span such as PT15M, PT1H or P7D",
  "data-at": "a time such as 2026-12-22T09:08Z",
};

/** "12 min old". The words change where the smaller unit has no more use. */
export function ageOf(ms: number) {
  const minutes = Math.floor(ms / MINUTE);
  const hours = Math.floor(ms / HOUR);
  const days = Math.floor(ms / DAY);
  const [month, year] = [365.25 / 12, 365.25];
  if (minutes < 1) return "<1 min old";
  if (minutes < 60) return `${minutes} min old`;
  if (hours < 48) return `${hours} h old`;
  if (days <= 60) return `${days} days old`;
  if (days < 2 * year) return `${Math.floor(days / month)} months old`;
  return `${Math.floor(days / year)} years old`;
}

const two = (number: number) => String(number).padStart(2, "0");
/** The time on the clock of the reader, such as "09:08". */
function clockOf(ms: number) {
  const date = new Date(ms);
  return `${two(date.getHours())}:${two(date.getMinutes())}`;
}

/** The states that have a mark at the state place. */
type Marked = "loading" | "late" | "failed";

/** What the state place of a part shows. */
export interface Said {
  /** The state of the data, and the failures in a row. */
  load?: Load;
  tries: number;
  /** The mark, if there is one. */
  mark?: Marked;
  words: string;
  /** The words for assistive technology only. */
  more: string;
  /** The time of the data that has this age. */
  at?: number;
  /** It has no value before the first word. */
  live?: "polite" | "off";
}
export const SILENT: Said = { tries: 0, words: "", more: "" };

/** Writes a mark and its words. An age that only grows is not said again. */
function say(
  last: Said,
  mark?: Marked,
  words = "",
  more = "",
  at?: number,
): Said {
  const same = last.mark === mark;
  if (same && last.words === words && last.more === more)
    return { ...last, at };
  const grows = same && at !== undefined && last.at === at;
  return { ...last, mark, words, more, at, live: grows ? "off" : "polite" };
}

/** What a part has now, or "waited" when its load is no short one. */
export type Step =
  "waited" | { load?: Load; at?: number; fresh?: number; now: number };

/** What the state place shows after a step. */
export function follow(last: Said, step: Step): Said {
  if (step === "waited")
    return last.load === "loading" ? say(last, "loading", "Loading") : last;
  const { load, at, fresh, now } = step;
  if (load === "loading")
    // A change that is no new load starts no new wait.
    return last.load === load ? last : say({ ...last, load });
  if (load === "failed") {
    const tries = last.tries + (last.load === load ? 0 : 1);
    const count = tries > 1 ? `, ${tries} tries` : "";
    return say({ ...last, load, tries }, "failed", `Did not load${count}`);
  }
  const next = { ...last, load, tries: 0 };
  if (load || at === undefined || fresh === undefined || now - at <= fresh)
    return say(next);
  const more = `, last update ${clockOf(at)}`;
  return say(next, "late", ageOf(now - at), more, at);
}

const ticks = new Set<() => void>();
let stop = () => {};
/** Calls the function each minute, and when the page shows again: the timers
 * stand still while a device sleeps. Returns the function that ends it. */
export function eachMinute(tick: () => void) {
  if (!ticks.size) {
    const all = () => ticks.forEach((each) => each());
    const off = new AbortController();
    const { signal } = off;
    const timer = setInterval(all, MINUTE);
    document.addEventListener(
      "visibilitychange",
      () => {
        if (!document.hidden) all();
      },
      { signal },
    );
    addEventListener("pageshow", all, { signal });
    stop = () => {
      clearInterval(timer);
      off.abort();
    };
  }
  ticks.add(tick);
  return () => {
    ticks.delete(tick);
    if (!ticks.size) stop();
  };
}
