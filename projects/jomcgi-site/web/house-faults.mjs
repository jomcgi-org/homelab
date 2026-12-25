// The list of the faults that the house page check finds on the site today
// (HOME-2653). house-faults.json can only become shorter. ../README.md "House
// page check" has the rules.

/** A class that a build makes from a hash, or null. The site writes none. */
const HASHED = [
  // StyleX: one class for each declaration, and up to 40 on an element.
  [/^x[0-9a-z]{5,7}$/, ""],
  // The scope of a Svelte component.
  [/^svelte-[0-9a-z]+$/, ""],
  // blog-content.mjs moves an inline style of a figure to this class.
  [/^figure-[0-9a-f]{12}$/, "figure"],
];

/** The tag and the written classes of an element, without its words. */
function kindOf(element) {
  // The check library writes `tag.class.class "First words"`.
  const [tag, ...classes] = element.split(" ", 1)[0].split(".");
  const written = classes
    .map((name) => {
      const hashed = HASHED.find(([pattern]) => pattern.test(name));
      return hashed ? hashed[1] : name;
    })
    // The library cuts a long text, so its last class can be a part of one.
    .filter((name) => name && !name.endsWith("…"));
  return [tag, ...new Set(written)].join(".");
}

/** The measured value, without the part that only the words decide. */
function valueOf({ check, value, limit }) {
  if (check === "touch") {
    const [width, height] = value.split(" by ").map(parseFloat);
    return height < parseFloat(limit)
      ? `${height} px high`
      : `${width} px wide`;
  }
  // The words before a blank band decide where it starts.
  if (check === "dead-space") return value.replace(/ from .*/, "");
  // The length of a line decides how much of it a box cuts.
  if (check === "clipped") return value.replace(/^cut .* px/, "cut");
  return value;
}

/** What makes two faults of a page the same one. */
export const identity = (page, fault) =>
  `${page} ${fault.state.width} ${fault.state.theme} ${fault.check}: ${kindOf(fault.element)}: ${valueOf(fault)}`;

/**
 * Compares the list with the faults of the pages.
 *
 * @param {string[]} listed The content of house-faults.json.
 * @param {{ page: string, faults: object[] }[]} measured
 * @returns {{ problems: string[], list: string[] }} One text for each
 *   difference, and the list that the pages have now.
 */
export function compare(listed, measured) {
  const found = new Map();
  for (const { page, faults } of measured)
    for (const fault of faults) {
      const id = identity(page, fault);
      if (!found.has(id)) found.set(id, { page, ...fault });
    }
  const list = [...found.keys()].sort();
  const known = new Set(listed);
  const problems = [];
  for (const id of list) {
    if (known.has(id)) continue;
    const { page, state, check, element, value, limit } = found.get(id);
    problems.push(
      `New fault on ${page} at ${state.width} px, ${state.theme}. ${check}: ${element}: ${value} (limit: ${limit}). Fix the page.`,
    );
  }
  for (const id of listed)
    if (!found.has(id))
      problems.push(
        `The pages no longer have "${id}". Remove it from the list.`,
      );
  if (!problems.length && listed.join("\n") !== list.join("\n"))
    problems.push("The list is not sorted, or it has a line two times.");
  return { problems, list };
}

/** The text of house-faults.json for a list. */
export const listText = (list) => `${JSON.stringify(list, null, 2)}\n`;

/** The text of a failed comparison: each problem, then the full new list. */
export const report = ({ problems, list }) =>
  [
    ...problems,
    "",
    "The full list of the faults that the pages have now. It can lose a line of house-faults.json, and it must not gain one:",
    listText(list),
  ].join("\n");
