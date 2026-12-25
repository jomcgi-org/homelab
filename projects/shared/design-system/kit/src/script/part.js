// The data state of a part, and the age of a page. pieces/part.css has the
// markup, and the README has the contract ("Data states").

/** A shorter load shows no word. */
const WAIT = 400;
const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;

/** The sentence of each cause. A host gives a key, and never its own words. */
const CAUSES = new Map([
  ["offline", "This device is offline."],
  ["timeout", "The source did not answer in time."],
  ["access", "You do not have access to this data."],
  ["missing", "The source does not have this data."],
  ["source", "The source has a fault."],
]);
const NO_CAUSE = "The cause is not known.";

const LOADS = ["loading", "empty", "failed"];
/** Each element with a state of its own. Another value of data-load is none. */
const OWNER = ["[data-part]", ...LOADS.map((l) => `[data-load="${l}"]`)].join();
/** The values that an attribute can have: how to read one, and their forms. */
const FORMS = {
  "data-load": [
    (text) => LOADS.find((load) => load === text),
    LOADS.join(", "),
  ],
  "data-cause": [(text) => CAUSES.get(text), [...CAUSES.keys()].join(", ")],
  "data-fresh": [spanOf, "a time span such as PT15M, PT1H or P7D"],
  "data-at": [timeOf, "a time such as 2026-12-22T09:08Z"],
  datetime: [dateOf, "a date such as 2026-12-22 or 2026-12-22T08:00Z"],
};

function spanOf(text) {
  const [, count, unit, days] = /^(?:PT(\d+)([MH])|P(\d+)D)$/.exec(text) ?? [];
  if (days) return days * DAY;
  return count && count * (unit === "H" ? HOUR : MINUTE);
}

/** The number of a day on the calendar. The browser reads 30 February as a day
    of March, and here it gives undefined. */
function dayOf(text) {
  const [, year, month, day] = /^(\d{4})-(\d\d)-(\d\d)$/.exec(text) ?? [];
  const date = new Date(Date.UTC(year, month - 1, day));
  if (date.getUTCMonth() !== month - 1 || date.getUTCDate() !== +day) return;
  return date / DAY;
}

/** A time with its zone. Each other text gives undefined. */
function timeOf(text) {
  const [, day] =
    /^(.{10})T\d\d:\d\d(?::\d\d(?:\.\d+)?)?(?:Z|[+-]\d\d:\d\d)$/.exec(text) ??
    [];
  const time = dayOf(day) === undefined ? NaN : Date.parse(text);
  return Number.isNaN(time) ? undefined : time;
}

/** A date with no time is a day, and not a moment. */
function dateOf(text) {
  const [day, at] = [dayOf(text), timeOf(text)];
  return (day ?? at) === undefined ? undefined : { day, at };
}

/** Gives a function that reads an attribute of the element. A value with no
    meaning gives undefined, and one error on the console. */
function readerOf(element, name) {
  const told = new Map();
  return (attribute) => {
    const text = element.getAttribute(attribute);
    if (text === null) return undefined;
    const [parse, forms] = FORMS[attribute];
    const value = parse(text);
    if (value === undefined && told.get(attribute) !== text)
      console.error(`${name}: ${attribute}="${text}" is not one of: ${forms}`);
    told.set(attribute, value === undefined ? text : null);
    return value;
  };
}

/** "12 min old". The words change where the smaller unit has no more use. */
function ageOf(ms) {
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

/** The age of a day, on the calendar of the reader. */
function daysSince(day) {
  const now = new Date();
  const today = Date.UTC(now.getFullYear(), now.getMonth(), now.getDate());
  return today / DAY - day;
}

const two = (number) => String(number).padStart(2, "0");
/** The time on the clock of the reader, such as "09:08". */
function clockOf(ms) {
  const date = new Date(ms);
  return `${two(date.getHours())}:${two(date.getMinutes())}`;
}

/** Calls each function now, again each minute, and when the page shows again:
    the timers stand still while a device sleeps. */
const ticks = [];
function eachMinute(tell) {
  if (!ticks.length) {
    const all = () => ticks.forEach((tick) => tick());
    setInterval(all, MINUTE);
    document.addEventListener("visibilitychange", () => {
      if (!document.hidden) all();
    });
    addEventListener("pageshow", all);
  }
  ticks.push(tell);
  tell();
}

function placeOf(className) {
  const place = document.createElement("span");
  place.className = className;
  place.setAttribute("role", "status");
  return place;
}

/** The date of the age that a place shows. */
const dates = new WeakMap();
/** Writes a state and its words. `more` is for assistive technology only, and
    `date` is the date of an age. */
function say(place, state, words = "", more = "", date = undefined) {
  const same = (place.dataset.state ?? "") === state;
  const grows = same && date !== undefined && dates.get(place) === date;
  dates.set(place, date);
  if (same && place.textContent === words + more) return;
  // An age that only grows is not said again.
  place.setAttribute("aria-live", grows ? "off" : "polite");
  if (state) place.dataset.state = state;
  else delete place.dataset.state;
  place.textContent = words;
  if (!more) return;
  const rest = document.createElement("span");
  rest.textContent = more;
  place.append(rest);
}

const textOf = (element) =>
  element?.textContent.replace(/\s+/g, " ").trim() ?? "";

/** The parts of the page, each with the function that shows its state. */
const parts = new Map();
let watch;
/** One observer has all the parts. `update` gets each value that data-load had
    since the last call, so it can count two changes of one moment. */
function watchPart(part, update) {
  watch ??= new MutationObserver((records) => {
    const loads = new Map();
    for (const { target, attributeName, oldValue } of records) {
      if (!loads.has(target)) loads.set(target, []);
      if (attributeName === "data-load") loads.get(target).push(oldValue);
    }
    // The first old value is the one that the part knows.
    for (const [target, old] of loads) parts.get(target)(old.slice(1));
  });
  parts.set(part, update);
  watch.observe(part, {
    attributeFilter: "load at fresh cause retry"
      .split(" ")
      .map((name) => `data-${name}`),
    attributeOldValue: true,
  });
}

Kit.piece("[data-part]", (part) => {
  const read = readerOf(part, `Part "${part.dataset.part}"`);
  /** The elements of this part, and not of an element with a state in it. */
  const all = (selector) =>
    [...part.querySelectorAll(selector)].filter(
      (element) => element.closest(OWNER) === part,
    );
  const own = (selector) => all(selector)[0];
  /** A drawing that keeps its place. A tab and a row can be closed. */
  const frame = (selector) =>
    all(selector).find(
      (element) => !part.contains(element.closest(".board, .rows")),
    );
  /** Puts a message in a board where it shows with each tab. */
  const toBoard = (board, message) =>
    board.insertBefore(message, board.querySelector(":scope > section"));
  const place = placeOf("state load");
  const home = part.matches(".section-body") ? part.parentElement : part;
  const line = home.querySelector(
    ":scope > :is(.source, .readout, .section-head)",
  );
  // The script of the board writes the text of its readout.
  if (line?.matches(".readout")) line.after(place);
  else (line ?? part).append(place);

  const note = document.createElement("div");
  const why = document.createElement("p");
  const again = document.createElement("button");
  note.className = "fail";
  again.className = "btn";
  again.type = "button";
  again.textContent = "Try again";
  note.append(why);

  function focusPart() {
    if (!part.hasAttribute("tabindex")) part.tabIndex = -1;
    part.focus({ preventScroll: true });
  }
  again.addEventListener("click", () => {
    // The button goes when the host starts to load.
    focusPart();
    part.dispatchEvent(new CustomEvent("kit:retry", { bubbles: true }));
  });

  /** The caption, the title or the heading of the part. */
  function nameOf() {
    const title = part.matches(".figure") && [own("caption"), own(".claim")];
    const heading = part.closest(".section")?.querySelector("h2");
    return (
      [...(title || []), heading].map(textOf).find(Boolean) ?? part.dataset.part
    );
  }

  /** Puts the note where the data stood. */
  function open() {
    if (part.contains(note)) return;
    const drawn = frame(".chart") ?? frame(".stats");
    const board = part.matches(".board") ? part : own(".board");
    if (drawn) drawn.append(note);
    else if (board) toBoard(board, note);
    else if (line?.matches(".source")) line.before(note);
    else (part.querySelector(":scope > .section-body") ?? part).prepend(note);
  }
  /** Takes the note or its button away. The focus in it goes to the part. */
  function take(element) {
    if (element.contains(document.activeElement)) focusPart();
    element.remove();
  }

  /** The value of data-load before this one, and the failures in a row. */
  let before;
  let tries = 0;
  function count(load) {
    if (load === "failed") tries += before === "failed" ? 0 : 1;
    else if (load !== "loading") tries = 0;
    before = load;
  }

  /** What the page shows for each state. */
  const show = {
    loading(from) {
      if (from === "loading") return;
      say(place, "");
      timer = setTimeout(() => say(place, "loading", "Loading"), WAIT);
    },
    empty() {
      say(place, "");
      // An empty chart keeps its frame, and the sentence stands in it.
      const sentence = own(".why");
      const board = sentence?.closest(".board");
      if (!sentence) return;
      if (frame(".chart")) frame(".chart").append(sentence);
      else if (part.contains(board)) toBoard(board, sentence);
    },
    failed() {
      why.textContent = read("data-cause") ?? NO_CAUSE;
      again.setAttribute("aria-label", `Try again: ${nameOf()}`);
      if (!part.hasAttribute("data-retry")) take(again);
      else if (!again.isConnected) note.append(again);
      open();
      say(
        place,
        "failed",
        `Did not load${tries > 1 ? `, ${tries} tries` : ""}`,
      );
    },
    late: (from, at) =>
      say(
        place,
        "late",
        ageOf(Date.now() - at),
        `, last update ${clockOf(at)}`,
        at,
      ),
    fresh: () => say(place, ""),
  };

  let was;
  let timer;
  function update(between = []) {
    for (const each of [...between, part.dataset.load]) count(each);
    const load = read("data-load");
    const [at, fresh] = [read("data-at"), read("data-fresh")];
    const late = Date.now() - at > fresh;
    const state = load ?? (late ? "late" : "fresh");
    const from = was;
    was = state;
    if (state !== "loading") clearTimeout(timer);
    if (state !== "failed") take(note);
    show[state](from, at);
    if (from && from !== state)
      part.dispatchEvent(
        new CustomEvent("kit:state", {
          bubbles: true,
          detail: { from, to: state },
        }),
      );
  }
  watchPart(part, update);
  eachMinute(update);
});

// From one day on, the age of a page stands after its date.
Kit.piece("time[datetime][data-fresh]", (time) => {
  const read = readerOf(time, `Time "${textOf(time)}"`);
  const place = placeOf("state");
  time.after(" ", place);
  eachMinute(() => {
    const { day, at } = read("datetime") ?? {};
    const days = daysSince(day);
    const old = day === undefined ? Date.now() - at : days * DAY;
    const state = old > read("data-fresh") ? "late" : "";
    const words = days === 1 ? "1 day old" : ageOf(old);
    if (old >= DAY) say(place, state, words, "", day ?? at);
    else say(place, "");
  });
});
