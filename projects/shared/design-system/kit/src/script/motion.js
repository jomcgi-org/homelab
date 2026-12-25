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
