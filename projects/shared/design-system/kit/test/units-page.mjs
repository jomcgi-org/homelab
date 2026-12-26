// The unit plot as a script draws it, in plain markup. The kit has no script for
// it, so these are pages of the tests and not of pages/. The React package
// compares its part with this markup.
import { head, hostPage } from "./host.mjs";

/** The states of the key, in the order of the table. */
export const UNIT_STATES = [
  ["running", "Working"],
  ["review", "In review"],
  ["shipped", "Shipped"],
  ["stopped", "Stopped"],
];
const PARTS = [
  "Planner Queue Cache Healer Reviewer Relay Archive Scheduler".split(" "),
  "read,drop,retry,count,show,sort,split,keep".split(","),
  "the calendar,old entries,a dead session,each open door,the night crew,lost parcels,the long list".split(
    ",",
  ),
  ",,before the first round,when the lamp is off,for a week,after two tries and a rest,so that the next crew finds all of it in one place".split(
    ",",
  ),
];

/** An invented list, the same for the same seed. The oldest item comes first,
 * most of them shipped, and the last ones are open. */
export function unitItems(count, seed = 7) {
  let state = seed;
  const random = () => {
    state = (state * 48271) % 2147483647;
    return state / 2147483647;
  };
  const pick = (list) => list[Math.floor(random() * list.length)];
  let id = 1;
  return Array.from({ length: count }, (_, i) => {
    id += 1 + Math.floor(random() * 2.6);
    const [late, chance] = [i / count, random()];
    const busy = late > 0.42 && late < 0.55 ? 0.2 : 0.02;
    const at =
      late > 0.985
        ? 0
        : chance < busy
          ? 1
          : chance < busy + 0.12 + late * 0.2
            ? 3
            : 2;
    const [name, verb, thing, more] = PARTS.map(pick);
    const day = 1 + Math.floor(late * 27);
    return {
      id: `JOB-${id}`,
      state: UNIT_STATES[at][0],
      title: `${name}: ${verb} ${thing}${more && ` ${more}`}`,
      href: `#JOB-${id}`,
      facts: [
        `opened ${day} Nov`,
        ...(at === 2 ? [`merged ${day + 1} Nov`] : []),
      ],
    };
  });
}

/** The grid of a list: README.md, "Unit plot". `width` and `most` are the room
 * of the plot, in px. */
export function unitGrid(count, width, most) {
  const rowsAt = (pitch) => Math.ceil(count / Math.floor(width / pitch));
  const pitch = [11, 10, 9, 8, 7].find(
    (side) => rowsAt(side) * side - 1 <= most,
  );
  if (pitch) return { pitch, rows: rowsAt(pitch), scrolls: false };
  return { pitch: 7, rows: Math.floor((most + 1) / 7), scrolls: true };
}

const { format } = new Intl.NumberFormat("en-GB");
const nameOf = (state) => UNIT_STATES.find(([key]) => key === state)[1];
const countOf = (items, state) =>
  format(items.filter((item) => item.state === state).length);

/** The figure before a script, which is also what a reader without one gets. */
export const plainUnits = (items) =>
  figureOf(items, tableOf(items).replace(">", ' data-chart="units">'));

const tableOf = (items) =>
  `<table class="table"><caption>Issues by state</caption><thead><tr><th scope="col">State</th><th scope="col" class="num">Issues</th></tr></thead><tbody>${UNIT_STATES.map(
    ([state, name]) =>
      `<tr data-state="${state}"><th scope="row">${name}</th><td class="num">${countOf(items, state)}</td></tr>`,
  ).join("")}</tbody></table>`;

const listOf = (items) =>
  `<ol>${items
    .map(
      ({ id, state, title, href, facts }) =>
        `<li class="unit-mark" data-state="${state}"><a href="${href}">${id}</a> <b>${nameOf(state)}</b> <span>${title}</span>${facts.map((fact) => ` <small>${fact}</small>`).join("")}</li>`,
    )
    .join("")}</ol>`;

const figureOf = (items, chart, attributes = "") =>
  `<figure class="figure"${attributes}><figcaption class="claim" id="claim"><b>73%</b> ${countOf(items, "shipped")} shipped of ${format(items.length)} issues</figcaption>${chart}<p class="source">One square for each issue, oldest first, newest on the right.</p><details class="units"><summary><span>${format(items.length)} issues</span><span class="chev" aria-hidden="true"></span></summary>${listOf(items)}</details></figure>`;

/** The figure as a script draws it in a plot of `width` px. `at` is the square
 * of a peek, or of a hold with `held`. `only` is the state that a press on the
 * key picked. */
export function drawnUnits(
  items,
  { width = 350, most = 260, at = -1, held = false, only, open, dense } = {},
) {
  const { pitch, rows, scrolls } = unitGrid(items.length, width, most);
  const last = items.length - 1;
  const columns = Math.floor(last / rows) + 1;
  const square = (i, from = 0.5, side = pitch - 2) =>
    `M${Math.floor(i / rows) * pitch + from} ${(i % rows) * pitch + from}h${side}v${side}h${-side}z`;
  const marks = UNIT_STATES.map(
    ([state]) =>
      `<path class="unit" data-state="${state}"${only && only !== state ? ' data-off="true"' : ""} d="${items.map((item, i) => (item.state === state ? square(i) : "")).join("")}"></path>`,
  ).join("");
  const item = items[at];
  const front = item
    ? `<path class="unit-now" d="${square(at, -4, pitch + 7)}"></path>${held ? `<path class="unit-ring" d="${square(at, -1.5, pitch + 2)}"></path>` : ""}<path class="unit" data-state="${item.state}" d="${square(at)}"></path>`
    : "";
  const [wide, high] = scrolls
    ? [columns * pitch + 4, rows * pitch - 1]
    : [width, rows * pitch + 20];
  const ends = `<g class="chart-text"><text class="unit-end" x="0" y="${high - 21}" dy="1rem">${items[0].id}</text><text class="unit-end" x="${columns * pitch - 1}" y="${high - 21}" dy="1rem" text-anchor="end">${items[last].id}</text></g>`;
  const drawing = `<svg class="chart-svg" width="${wide}" height="${high}" viewBox="0 0 ${wide} ${high}" aria-hidden="true"><g class="chart-marks">${marks}</g><g class="chart-front">${front}</g>${scrolls ? "" : ends}</svg>`;
  const first = Math.max(0, columns - Math.floor((width - 4) / pitch)) * rows;
  const plot = scrolls
    ? `<div class="unit-view" tabindex="-1">${drawing}</div><div class="unit-row"><button type="button" class="btn">Older</button><span>${items[first].id}</span><span>${items[last].id}</span><button type="button" class="btn" disabled="">Newer</button></div>`
    : drawing;
  const answer = item
    ? `<p class="unit-mark" data-state="${item.state}"><b>${nameOf(item.state)}</b> <code>${item.id}</code></p><p class="unit-title">${item.title}</p>${item.facts.length ? `<p class="unit-facts">${item.facts.join("\n")}</p>` : ""}<a class="btn" href="${item.href}">Open ${item.id}</a>${held ? '<button type="button" class="unit-clear" aria-label="Clear the selection"></button>' : ""}`
    : "<p>Touch a square to read its issue.</p>";
  const said =
    item && held
      ? [nameOf(item.state), item.id, ...item.facts, item.title].join(" · ")
      : "";
  return figureOf(
    items,
    `<div class="chart" data-type="units"><div class="unit-key">${UNIT_STATES.map(
      ([state, name]) =>
        `<button type="button" class="unit-mark" data-state="${state}" aria-pressed="${state === only}"><b>${countOf(items, state)}</b> <span>${name}</span></button>`,
    ).join(
      "",
    )}</div><div class="chart-plot" tabindex="0" role="group" aria-labelledby="claim">${plot}</div><div class="unit-answer">${answer}</div><div class="chart-table">${tableOf(items)}</div><p class="chart-status" role="status">${said}</p></div>`,
    `${open ? ' data-units="open"' : ""}${dense ? ' data-density="dense"' : ""}`,
  );
}

/** A page with figures. No script of the kit draws a unit plot. */
export const unitsPage = (...figures) =>
  hostPage(
    `<section class="section">${head("The project", "one square each")}<div class="section-body">${figures.join("")}</div></section>`,
    "",
  );
