/* kit-script: part motion tabs */
// prettier-ignore
(() => {
"use strict";
// The one global of the kit. A piece with behaviour gets a file of its own in
// this folder and registers here. The page reads in full without this script.
const ready =
  document.readyState === "loading"
    ? new Promise((done) =>
        document.addEventListener("DOMContentLoaded", done, { once: true }),
      )
    : Promise.resolve();

globalThis.Kit = Object.freeze({
  /** Calls `setup` once for each element of the selector, in page order. */
  piece(selector, setup) {
    ready.then(() => {
      for (const element of document.querySelectorAll(selector)) setup(element);
    });
  },
  /** The chart forms, by the name in data-chart. README.md, "Add a chart form". */
  charts: new Map(),
});
})();

// prettier-ignore
(() => {
"use strict";
// Motion: a control and a row answer with a short move. README.md, "Motion",
// has the levels and the moves, and pieces/motion.css has the tokens.
//
// Each move is a set of Web Animations. The script sets no style, so the end
// of a move is the page without it.

/** At `plotted` the data draws too: plotted.js. */
const LEVELS = ["quiet", "plotted"];
/** The time of Wash. The tokens have each other time, in ms. */
const WASH = 600;
/** The watchdog ends a move this long after its time. */
const LATE = 600;
/** The most elements that move for one input. Each other one cuts to its end. */
const MOST = 100;

/** The words that wash. An age that only grows is not one of them: the state
    place of a part washes in `told`, and the age of a page never does. */
const WORDS = [
  ".state:not(.load, time + .state)",
  ".readout",
  "[data-part] :is(.value, .count)",
].join();
/** A part in one of these states does not show its words. */
const NO_DATA = ["loading", "empty", "failed"]
  .map((load) => `[data-load="${load}"]`)
  .join();

/** The times are numbers of ms. */
let tokens;
/** Returns whether the stylesheet has each token. An old one can have none. */
function readTokens(root) {
  const read = (name) => getComputedStyle(root).getPropertyValue(name).trim();
  tokens = {
    fast: parseFloat(read("--m-fast")),
    base: parseFloat(read("--m-base")),
    out: read("--e-out"),
    tint: read("--tint-focal"),
  };
  return Object.values(tokens).every(
    (token) => token !== "" && !Number.isNaN(token),
  );
}

/** The moves that run, and the last move of each element. */
const running = new Set();
const last = new WeakMap();

/** Runs a move of an element, and ends the one before it. `play` returns the
    animations. `after` takes away what the move added to the page. A move that
    `waits` stands at its first frame until `go`. */
function move(element, play, after, waits = false) {
  last.get(element)?.end();
  const animations = play();
  let watchdog;
  const own = {
    animations,
    go() {
      for (const animation of animations) animation.play();
      const ends = animations.map(
        (animation) => animation.effect.getComputedTiming().endTime,
      );
      watchdog = setTimeout(own.end, Math.max(0, ...ends) + LATE);
      Promise.all(animations.map((a) => a.finished)).then(own.end, () => {});
    },
    end() {
      if (!running.delete(own)) return;
      clearTimeout(watchdog);
      after?.();
      for (const animation of animations) animation.cancel();
    },
  };
  running.add(own);
  last.set(element, own);
  if (waits) for (const animation of animations) animation.pause();
  else own.go();
  return own;
}
const endAll = () => running.forEach((own) => own.end());

/** How far a box is from the middle of the window. A box that is more than the
    height of the window outside it is out of sight. */
const farOf = ({ top, bottom }) =>
  bottom < -innerHeight || top > 2 * innerHeight
    ? Infinity
    : Math.abs(top + bottom - innerHeight) / 2;
/** Of the pairs of an item and its distance, the items that move. */
const inSight = (pairs) =>
  pairs
    .filter(([, far]) => far < Infinity)
    .sort(([, a], [, b]) => a - b)
    .slice(0, MOST)
    .map(([item]) => item);

/** The heavy rule of an item: its place on the screen, and the scale that a
    press gives to the item. */
function ruleOf(item) {
  const box = item.getBoundingClientRect();
  const [width, left, right] = [
    "width",
    "border-left-width",
    "border-right-width",
  ].map((name) => parseFloat(getComputedStyle(item).getPropertyValue(name)));
  const scale = box.width / width;
  return {
    left: box.left + left * scale,
    width: (width - left - right) * scale,
    scale,
  };
}

/** Where the rule of each list started, for the item that has it. */
const starts = new WeakMap();
/** Slide: the rule goes from the old item to the new one. */
function slide(from, to) {
  const list = to.parentElement;
  const start = ruleOf(from);
  const before = last.get(list);
  if (running.has(before)) {
    // The rule is on its way to `from`, so it goes on from where it is now.
    const { x, k } = starts.get(list);
    const left = 1 - before.animations[0].effect.getComputedTiming().progress;
    start.left += x * left * start.scale;
    start.width *= 1 + (k - 1) * left;
  }
  const end = ruleOf(to);
  const x = (start.left - end.left) / end.scale;
  const k = start.width / end.width;
  starts.set(list, { x, k });
  const play = () => {
    to.dataset.slide = "";
    const panel = document.getElementById(to.getAttribute("aria-controls"));
    const rule = to.animate(
      { transform: [`translateX(${x}px) scaleX(${k})`, "none"] },
      { duration: tokens.base, easing: tokens.out, pseudoElement: "::after" },
    );
    const fade = { duration: tokens.fast, easing: "ease-out" };
    return panel ? [rule, panel.animate({ opacity: [0, 1] }, fade)] : [rule];
  };
  move(list, play, () => delete to.dataset.slide);
}

/** The turn of a mark by its animation, in degrees. */
function turnOf(mark) {
  const { a, b } = new DOMMatrix(getComputedStyle(mark).transform);
  return (Math.atan2(b, a) * 180) / Math.PI;
}

/** Unfold: a row goes from its height now to its new one. A press during the
    move turns it round. */
function unfold(details) {
  const [summary, body] = details.children;
  const mark = summary.querySelector(".chev");
  const up = details.open && details.dataset.fold !== "close";
  const height = details.getBoundingClientRect().height;
  const shown = details.open ? getComputedStyle(body).opacity : 0;
  const turn = (turnOf(mark) + (up ? 180 : 0) + 360) % 360;
  let size;
  // A chart or a host can fill the body late. The goal is wrong then, so the
  // row goes to its full height at once.
  const sizes = new ResizeObserver(() => {
    if (body.getBoundingClientRect().height !== size) last.get(details).end();
  });
  const play = () => {
    details.open = true;
    details.dataset.fold = up ? "close" : "open";
    // The computed height has no scale of a press in it.
    const goal = up
      ? getComputedStyle(summary).height
      : `${details.getBoundingClientRect().height}px`;
    size = body.getBoundingClientRect().height;
    if (!up) sizes.observe(body);
    const time = up ? tokens.base * 0.8 : tokens.base;
    // A row that closes keeps its last frame until it is really closed.
    const timing = { duration: time, easing: tokens.out, fill: "both" };
    return [
      details.animate({ height: [`${height}px`, goal] }, timing),
      body.animate(
        { opacity: [shown, up ? 0 : 1] },
        { ...timing, easing: "ease-out" },
      ),
      mark.animate(
        { transform: [`rotate(${turn - (up ? 0 : 180)}deg)`, "rotate(0deg)"] },
        timing,
      ),
    ];
  };
  move(details, play, () => {
    sizes.disconnect();
    delete details.dataset.fold;
    if (up) details.open = false;
  });
}

/** Swap: what a choice shows comes in. */
const enter = (element) =>
  move(element, () => [
    element.animate(
      { opacity: [0, 1], transform: ["translateY(6px)", "none"] },
      { duration: tokens.base, easing: tokens.out },
    ),
  ]);

/** Sort: the rows go to their new places from where they are now. The table
    moves them in the task of this event, after it. A row that leaves the window
    moves too, so the first frame is the page before the sort. */
function sorted({ target: table }) {
  const boxOf = (row) => row.getBoundingClientRect();
  const before = [...table.tBodies[0].rows].map((row) => [row, boxOf(row)]);
  const play = () => {
    const moved = before
      .map(([row, was]) => [row, was, boxOf(row)])
      .filter(([, was, now]) => was.top !== now.top)
      .map(([row, was, now]) => [
        [row, was.top - now.top],
        Math.min(farOf(was), farOf(now)),
      ]);
    return inSight(moved).map(([row, way]) =>
      row.animate(
        { transform: [`translateY(${way}px)`, "none"] },
        { duration: tokens.base, easing: tokens.out },
      ),
    );
  };
  queueMicrotask(() => move(table, play));
}

/** Wash: a tint on the words that fades. */
function tint(element) {
  const play = () => {
    element.dataset.wash = "";
    // With no last keyframe the tint fades to the ground that is there.
    return [
      element.animate([{ offset: 0, backgroundColor: tokens.tint }], {
        duration: WASH,
        easing: "ease-in-out",
      }),
    ];
  };
  move(element, play, () => delete element.dataset.wash);
}

/** The elements that changed in this task. All of them are read before the
    first one moves, so the browser computes the page once. */
const changes = new Set();
function toTint(element) {
  if (!changes.size)
    queueMicrotask(() => {
      const shown = [...changes].filter((each) =>
        each.checkVisibility({ visibilityProperty: true }),
      );
      changes.clear();
      inSight(
        shown.map((each) => [each, farOf(each.getBoundingClientRect())]),
      ).forEach(tint);
    });
  changes.add(element);
}

/** The last words of each element, but not the words of a part with no data.
    So the first data of a part finds no words before it. */
let known;
function wash(element) {
  if (element.closest(NO_DATA)) return;
  const now = element.textContent.replace(/\s+/g, " ").trim();
  const before = known.get(element);
  known.set(element, now);
  if (before && now && before !== now) toTint(element);
}
const wordsIn = (element) => element.querySelectorAll(WORDS);

/** A part changed its state (part.js). Its words can be there from before. */
function told({ target: part, detail: { from, to } }) {
  wordsIn(part).forEach(wash);
  if (from !== "fresh" || to !== "late") return;
  const home = part.matches(".section-body") ? part.parentElement : part;
  const place = home.querySelector(":scope > .load, :scope > * > .load");
  if (place) toTint(place);
}

/** Answers what the pieces and a host changed, before the page paints. */
function changed(records) {
  const before = new Map();
  const words = new Set();
  for (const { type, target, attributeName, oldValue, addedNodes } of records) {
    if (type === "attributes") {
      if (!before.has(target)) before.set(target, [attributeName, oldValue]);
      continue;
    }
    const element = target.nodeType === 1 ? target : target.parentElement;
    words.add(element?.closest(WORDS));
    for (const node of addedNodes)
      if (node.nodeType === 1)
        for (const each of [node.closest(WORDS), ...wordsIn(node)])
          words.add(each);
  }
  words.delete(null);
  words.delete(undefined);
  words.forEach(wash);

  for (const [element, [name, old]] of before) {
    if (name === "hidden") {
      if (
        old !== null &&
        element.closest(".actionbar") &&
        element.checkVisibility()
      )
        enter(element);
      continue;
    }
    const picked = (item) => item.getAttribute(name) === "true";
    const list = element.closest(".tabs, .seg");
    if (!list || old === "true" || !picked(element)) continue;
    const from = [...list.children].find(
      (item) => before.get(item)?.[1] === "true" && !picked(item),
    );
    if (from && element.checkVisibility()) slide(from, element);
  }
}

function pressed(event) {
  // A link in a summary has an action of its own.
  const control = event.target.closest("a, button, input, label, summary");
  if (event.defaultPrevented || !control?.matches(".row > details > summary"))
    return;
  // A row with no body or no mark opens without a move.
  if (!control.nextElementSibling || !control.querySelector(".chev")) return;
  event.preventDefault();
  unfold(control.parentElement);
}

/** Turns the moves on. Returns the function that ends them and turns them off.
    Without its tokens the page is Still. */
function start(root) {
  if (!readTokens(root)) return;
  const off = new AbortController();
  const on = (target, type, listener) =>
    target.addEventListener(type, listener, { signal: off.signal });
  on(document, "click", pressed);
  on(document, "kit:sort", sorted);
  on(document, "kit:state", told);
  on(window, "beforeprint", endAll);
  // Safari on a phone shows :active only on a page that listens for a touch.
  on(document, "touchstart", () => {});
  // The words that changed while the layer was off are not a change.
  known = new WeakMap();
  wordsIn(document).forEach(wash);
  const watch = new MutationObserver(changed);
  watch.observe(document.body, {
    subtree: true,
    childList: true,
    characterData: true,
    attributeOldValue: true,
    attributeFilter: ["aria-selected", "aria-pressed", "hidden"],
  });
  return () => {
    off.abort();
    watch.disconnect();
    endAll();
  };
}

Kit.piece(":root[data-motion]", (root) => {
  if (!LEVELS.includes(root.dataset.motion)) {
    console.error(
      `data-motion="${root.dataset.motion}" is not one of: ${LEVELS.join(", ")}`,
    );
    return;
  }
  const calm = matchMedia("(prefers-reduced-motion: reduce)");
  let stop;
  const follow = () => {
    stop?.();
    stop = calm.matches ? undefined : start(root);
    // plotted.js draws with these. With `null` the page is Still.
    const detail = stop ? { move, tokens, most: MOST, NO_DATA } : null;
    root.dispatchEvent(new CustomEvent("kit:motion", { detail }));
  };
  calm.addEventListener("change", follow);
  // Each piece sets up in this task. What it writes then is not a change.
  queueMicrotask(follow);
});
})();

// prettier-ignore
(() => {
"use strict";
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
})();

// prettier-ignore
(() => {
"use strict";
// A board: its tabs, and the filter of its rows. pieces/tabs.css has the markup.
// A board with no filter bar has its tabs only.

/** A section with no id gets one, so its tab can name it. */
let made = 0;

/** Text in one line and in small letters: a title can wrap in the source. */
const plain = (text) => text.replace(/\s+/g, " ").trim().toLowerCase();

/** What a control of the filter bar asks for. An empty text asks for nothing. */
function askOf(control) {
  if (control.matches(".seg"))
    return control.querySelector('[aria-pressed="true"]').value;
  if (control.type === "checkbox") return control.checked ? control.value : "";
  return plain(control.value);
}

function matches(row, key, value) {
  if (key !== "text") return row.dataset[key] === value;
  const [id, title] = [".row-id", ".row-title"].map(
    (part) => row.querySelector(part)?.textContent ?? "",
  );
  return plain(`${id} ${title}`).includes(value);
}

/** The rows of a section. An empty part can still have the rows of its frame. */
const rowsOf = (panel) =>
  panel.closest('[data-load="empty"]')
    ? []
    : [...panel.querySelectorAll(".row")];

/** The tab of one section, made from its heading. */
function tabOf(panel) {
  const heading = panel.querySelector("h3");
  if (!panel.id) panel.id = `board-panel-${(made += 1)}`;
  const tab = document.createElement("button");
  const count = document.createElement("span");
  tab.type = "button";
  tab.id = `${panel.id}-tab`;
  tab.setAttribute("role", "tab");
  tab.setAttribute("aria-controls", panel.id);
  count.className = "count";
  tab.append(heading.textContent.trim());
  // Only a panel with a list of rows has a count.
  if (panel.querySelector(".rows")) tab.append(" ", count);
  heading.hidden = true;
  panel.setAttribute("role", "tabpanel");
  panel.setAttribute("aria-labelledby", tab.id);
  const rows = rowsOf(panel);
  return { panel, tab, count, rows, empty: panel.querySelector(".empty") };
}

Kit.piece(".board", (board) => {
  const list = board.querySelector(".tabs");
  const bar = board.querySelector(".filterbar");
  const readout = board.querySelector(".readout");
  const controls = bar ? [...bar.querySelectorAll("[data-filter]")] : [];
  const parts = [...board.querySelectorAll(":scope > section")].map(tabOf);
  let selected = parts[0];

  function tell() {
    const total = selected.rows.length;
    const shown = selected.rows.filter((row) => !row.hidden).length;
    readout.textContent = controls.some(askOf)
      ? `${shown} of ${total} rows ${shown === 1 ? "matches" : "match"}.`
      : total === 1
        ? "The 1 row shows."
        : `All ${total} rows show.`;
  }

  function filter() {
    const asked = controls
      .map((control) => [control.dataset.filter, askOf(control)])
      .filter(([, value]) => value);
    for (const { rows, count, empty } of parts) {
      let shown = 0;
      for (const row of rows) {
        row.hidden = !asked.every(([key, value]) => matches(row, key, value));
        if (!row.hidden) shown += 1;
      }
      count.textContent = asked.length
        ? `${shown} of ${rows.length}`
        : rows.length;
      if (empty) empty.hidden = shown > 0 || !rows.length;
    }
    // The readout is empty until the reader sets a filter.
    if (readout && (asked.length || readout.textContent)) tell();
  }

  function select(part) {
    selected = part;
    for (const { panel, tab } of parts) {
      const on = tab === part.tab;
      tab.setAttribute("aria-selected", String(on));
      tab.tabIndex = on ? 0 : -1;
      panel.hidden = !on;
    }
    // Only the row scrolls, and the end of the tab before stays in view.
    list.scrollLeft = part.tab.offsetLeft - list.offsetLeft - 32;
    if (readout?.textContent) tell();
  }

  function clear() {
    for (const control of controls)
      if (control.matches(".seg"))
        control.querySelector('button[value=""]').click();
      else if (control.type === "checkbox") control.checked = false;
      else control.value = "";
    filter();
    // The button that had the focus is gone.
    selected.tab.focus({ preventScroll: true });
  }

  list.append(...parts.map(({ tab }) => tab));
  parts.forEach((part, i) => {
    part.tab.addEventListener("click", () => select(part));
    part.tab.addEventListener("keydown", (event) => {
      if (event.altKey || event.ctrlKey || event.metaKey || event.shiftKey)
        return;
      const to = {
        ArrowRight: (i + 1) % parts.length,
        ArrowLeft: i - 1,
        Home: 0,
        End: -1,
      }[event.key];
      if (to === undefined) return;
      event.preventDefault();
      select(parts.at(to));
      parts.at(to).tab.focus({ preventScroll: true });
    });
    part.empty?.querySelector("button")?.addEventListener("click", clear);
  });
  // A segmented control sends `change`. A field and a toggle send `input`.
  bar?.addEventListener("input", filter);
  for (const control of controls)
    if (control.matches(".seg")) control.addEventListener("change", filter);

  // A host can write other rows while the part of the board loads.
  document.addEventListener("kit:state", ({ target }) => {
    if (!target.contains(board)) return;
    for (const part of parts) part.rows = rowsOf(part.panel);
    filter();
  });

  list.hidden = false;
  if (bar) bar.hidden = false;
  select(selected);
  // A browser can keep what the reader typed when the page loads again.
  filter();
});
})();
