// The answer of a child, as the parent reads it. The parent loads no file of
// the check library, so the names and the bounds of the library stand here
// again. child.test.mjs compares the two.

/** The states of a page, in the order of the measurement. */
export const STATES = [390, 1360].flatMap((width) =>
  ["light", "dark"].map((theme) => ({ width, theme })),
);

/** The faults that stop a check. */
const STOPS = [
  "time-limit",
  "memory-limit",
  "navigation",
  "crash",
  "not-measured",
];

/** Each name that a fault can have. */
export const CHECKS = [
  "overflow",
  "type-floor",
  "touch",
  "input-size",
  "contrast",
  "dead-space",
  "clipped",
  "broken-word",
  "fonts",
  "console",
  "csp",
  "network",
  "popup",
  "page-height",
  "too-many-faults",
  ...STOPS,
];

/** Characters of one text of a fault. */
export const TEXT = 500;
/** The faults of the library, the count of the rest, and one that stops. */
export const FAULTS = 202;
/** The commas and open brackets of a report. Each text can be full of them. */
const PARTS = FAULTS * (3 * TEXT + 20) + 1_000;

const stateOf = (value) =>
  STATES.find(
    ({ width, theme }) => width === value?.width && theme === value?.theme,
  );
const isText = (value) => typeof value === "string" && value.length <= TEXT;
const isCount = (value) => Number.isSafeInteger(value) && value >= 1;

/**
 * The pictures that an answer has room for, in the order that they came. Window
 * 0 of each state goes first, then window 1 of each state, and so on. A picture
 * over `png` characters takes each later one of its state with it, and the
 * first one that passes `pictures` characters in all ends the choice. Each
 * `png` of `screens` is a buffer, and its base64 counts.
 */
export function choose(screens, { png, pictures }) {
  const turns = screens
    .map((one) => ({ one, state: STATES.indexOf(stateOf(one)) }))
    .sort((a, b) => a.one.index - b.one.index || a.state - b.state);
  const chosen = new Set();
  const closed = new Set();
  let room = pictures;
  for (const { one, state } of turns) {
    if (closed.has(state)) continue;
    const size = Math.ceil(one.png.length / 3) * 4;
    if (size > png) {
      closed.add(state);
      continue;
    }
    room -= size;
    if (room < 0) break;
    chosen.add(one);
  }
  return screens.filter((one) => chosen.has(one));
}

/**
 * The known fields of a report, or null when one has a wrong type or size.
 * A page can choose each value, so nothing here turns a value into a text.
 * `screens` is the largest number of pictures of a state, `png` the largest
 * number of characters of one picture, and `pictures` that of all of them.
 */
export function checked(report, { screens, png, pictures: room }) {
  const { faults, screens: pictures, omitted } = report ?? {};
  if (!Array.isArray(faults) || faults.length > FAULTS) return null;
  if (!Array.isArray(pictures) || pictures.length > screens * STATES.length)
    return null;
  const most = screens * STATES.length - pictures.length;
  if (!Number.isSafeInteger(omitted) || omitted < 0 || omitted > most)
    return null;
  const answer = { faults: [], screens: [], omitted };
  for (const fault of faults) {
    const { check, element, value, limit, count } = fault ?? {};
    const state = stateOf(fault?.state);
    if (!state || !CHECKS.includes(check) || !isCount(count)) return null;
    if (![element, value, limit].every(isText)) return null;
    answer.faults.push({ check, state, element, value, limit, count });
  }
  const seen = new Map(STATES.map((state) => [state, 0]));
  let size = 0;
  for (const picture of pictures) {
    const { index, of, png: data } = picture ?? {};
    const state = stateOf(picture);
    if (!state || !isCount(of)) return null;
    // The pictures of a state come from the top, one after the other.
    if (index !== seen.get(state) || index >= Math.min(screens, of))
      return null;
    if (typeof data !== "string" || data.length > png) return null;
    size += data.length;
    if (size > room) return null;
    seen.set(state, index + 1);
    answer.screens.push({ ...state, index, of, png: data });
  }
  return answer;
}

/**
 * The report in the line of a child, or null. An answer with many small values
 * takes much more memory and time than its length, so this counts them first.
 */
export function readReport(line, limits) {
  let parts = 0;
  for (let i = 0; i < line.length; i++)
    if (line[i] === 0x2c || line[i] === 0x5b || line[i] === 0x7b) parts += 1;
  if (parts > PARTS) return null;
  try {
    return checked(JSON.parse(line.toString("utf8")), limits);
  } catch {
    return null; // The line is no JSON.
  }
}

/** The state that a line of a child names, or null for another line. */
export function stateLine(line) {
  if (line.length > 100) return null;
  try {
    return stateOf(JSON.parse(line.toString("utf8"))?.state) ?? null;
  } catch {
    return null;
  }
}

/** The report of a page whose check stopped. It has one fault. */
export const stopped = (check, state, value, limit) => ({
  faults: [{ check, state, element: "html", value, limit, count: 1 }],
  screens: [],
  omitted: 0,
});

/** The name of the fault that stopped the check, or null. */
export function stopOf({ faults }) {
  const check = faults.at(-1)?.check;
  return STOPS.includes(check) ? check : null;
}

/** One line of text for one fault, as the library writes it. */
export function faultLine({ check, state, element, value, limit, count }) {
  const more = count > 1 ? `, ${count} times` : "";
  return `${state.width} ${state.theme} ${check}: ${element}: ${value} (limit: ${limit})${more}`;
}
