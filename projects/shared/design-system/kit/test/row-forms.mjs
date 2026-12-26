// Lists of things that are no work: README.md, "Rows and the sheet". Each list
// is data, so the test of the React package makes the same rows from it.
import { STATES } from "./rules.mjs";
import { sheet, sheetPage } from "./sheet-page.mjs";

const DISC = "M7 0a7 7 0 1 0 0 14A7 7 0 0 0 7 0z";
const SQUARE = "M1 1h12v12H1z";
const PEAK = "M7 0l7 14H0z";

const stage = (shape, word) => ({ shape, word });
const bar = (value, text, more) => ({ value, max: 1240, text, ...more });

/** `form` is what a press does: "link", "fold" or "line". */
export const ROW_LISTS = {
  "no state and no key": {
    form: "link",
    rows: [
      { title: "Factory", facts: "The work, item by item" },
      { title: "Notes", facts: "38 posts" },
      {
        title:
          "The map of the hills, with each path that we walked in ten years",
        facts: "212 walks",
      },
      { title: "About" },
    ],
  },
  "a tag of the page": {
    form: "link",
    rows: [
      {
        tag: stage(DISC, "Live"),
        title: "Night crew",
        facts: "Repairs a session that stops",
      },
      {
        tag: stage(PEAK, "Experiment"),
        id: "NC-2",
        title: "A planner that reads the calendar",
        facts: "Asks before it writes",
      },
      {
        tag: stage(SQUARE, "Waits for a part from the shop"),
        title: "Weather station",
        facts: "Measures the wind",
      },
      {
        tag: stage(SQUARE, "Proof-of-concept-that-runs"),
        title: "Bird counter",
        facts: "Hears a wren",
      },
    ],
  },
  "a date as the tag": {
    form: "link",
    rows: [
      { tag: { word: "22 December 2026" }, title: "What the night crew does" },
      { tag: { word: "3 May 2026" }, title: "Ten hills in one week" },
    ],
  },
  "a state in some rows": {
    form: "link",
    rows: [
      {
        state: "running",
        id: "JOB-140",
        title: "Healer: retry a dead session",
      },
      { title: "Read the log of the last week", facts: "a note, no job yet" },
      {
        state: "failed",
        title: "Copy the old photos",
        facts: "nobody took it",
      },
      { id: "JOB-137", title: "Queue: show why a change left" },
    ],
  },
  "folds, one open": {
    form: "fold",
    rows: [
      { title: "Old hub", facts: "2021 to 2024", body: "It ran in one room." },
      {
        title: "First planner",
        facts: "2023 to 2025",
        body: "It wrote a plan for each day, and nobody read it.",
        links: ["The last plan", "Its code"],
        open: true,
      },
      { title: "Mail reader", facts: "2022", body: "It read each letter." },
    ],
  },
  "a ranked list": {
    form: "link",
    rows: [
      { title: "Heron", facts: "large, 2026", bar: bar(1240, "1,240") },
      {
        title: "Kestrel",
        facts: "small, 2026",
        bar: bar(1105, "1,105", { focal: true }),
      },
      { title: "Wren", facts: "small, 2025", bar: bar(610.5, "610.5") },
      { title: "Dipper", facts: "large, 2024", bar: bar(0, "0") },
      { title: "Swift", facts: "not in the test", bar: bar(NaN, "no data") },
    ],
  },
  "a ranked list with no focal row": {
    form: "line",
    rows: [
      { title: "Walks in summer", bar: bar(1240, "1,240 km") },
      { title: "Walks in winter", bar: bar(480, "480 km") },
    ],
  },
};

const span = (name, text) => `<span class="${name}">${text}</span>`;
const barOf = ({ value, max, text }) =>
  span(
    "row-number",
    `<svg class="row-bar" aria-hidden="true">${value >= 0 ? `<rect class="bar" width="${(value / max) * 100}%" height="100%"></rect>` : ""}</svg>${text}`,
  );
const bodyOf = ({ body, links }) =>
  `<p>${body}</p>${links ? `<ul>${links.map((words) => `<li><a href="#item">${words}</a></li>`).join("")}</ul>` : ""}`;
const tagOf = ({ shape, word }) =>
  span(
    "row-tag",
    `${shape ? `<svg width="14" height="14" aria-hidden="true"><path fill="currentColor" d="${shape}"></path></svg>` : ""}${word}`,
  );

function rowOf(row, form) {
  const parts = [
    row.state &&
      `<span class="state" data-state="${row.state}">${STATES[row.state]}</span>`,
    row.tag && tagOf(row.tag),
    row.id && span("row-id", row.id),
    span("row-title", row.title),
    span("row-facts", row.facts ?? ""),
    row.bar && barOf(row.bar),
    form !== "line" && '<span class="chev" aria-hidden="true"></span>',
  ]
    .filter(Boolean)
    .join("");
  const item = {
    link: `<a href="#item">${parts}</a>`,
    fold: `<details${row.open ? ' open=""' : ""}><summary>${parts}</summary><div class="row-body">${bodyOf(row)}</div></details>`,
    line: `<div class="row-line">${parts}</div>`,
  }[form];
  return `<li class="row"${row.bar?.focal ? ' data-focal=""' : ""}>${item}</li>`;
}

export const listMarkup = (name) =>
  `<ul class="rows" aria-label="${name}">${ROW_LISTS[name].rows
    .map((row) => rowOf(row, ROW_LISTS[name].form))
    .join("")}</ul>`;

/** The sheet of `sheet-page.mjs` with no state and no key. */
export const bareSheet = () =>
  sheet()
    .replace('<span class="row-id">JOB-138</span>', "")
    .replace('<span class="state" data-state="blocked">Blocked</span>', "");

/** A page with each list, one after the other. */
export const formsPage = () =>
  sheetPage(
    Object.keys(ROW_LISTS)
      .map((name) => `<h3>${name}</h3>${listMarkup(name)}`)
      .join(""),
  );
