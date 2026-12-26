// A list of work with folds or with links, and the sheet of one row. The kit has
// no script for the sheet, so these are pages of the tests and not of pages/.
import { head, hostPage } from "./host.mjs";
import { STATES } from "./rules.mjs";

const ITEMS = [
  ["running", "JOB-140", "Healer: retry a dead session"],
  ["review", "JOB-139", "Cache: drop the entries that nobody read for a week"],
  ["blocked", "JOB-138", "Planner: read the calendar of the night crew"],
  ["queued", "JOB-137", "Queue: show why a change left"],
];

/** The parts of each row. A fold and a link have a mark too. */
const facts = ([state, id, title]) =>
  `<span class="state" data-state="${state}">${STATES[state]}</span><span class="row-id">${id}</span><span class="row-title">${title}</span><span class="row-facts">opened 25 Nov, night crew</span>`;
const parts = (item) =>
  `${facts(item)}<span class="chev" aria-hidden="true"></span>`;

const rowsOf = (row, items) =>
  `<ul class="rows">${items.map((item) => `<li class="row">${row(item)}</li>`).join("")}</ul>`;
export const foldRows = (items = ITEMS) =>
  rowsOf(
    (item) =>
      `<details><summary>${parts(item)}</summary><div class="row-body"><p>12 of 12 checks passed.</p></div></details>`,
    items,
  );
export const linkRows = (items = ITEMS) =>
  rowsOf(
    (item) => `<a href="#${item[1]}" aria-haspopup="dialog">${parts(item)}</a>`,
    items,
  );
/** Rows with no action. */
export const lineRows = (items = ITEMS) =>
  rowsOf((item) => `<div class="row-line">${facts(item)}</div>`, items);
/** A list that is higher than the window. */
export const MANY = Array.from({ length: 30 }, (_, i) => ITEMS[i % 4]);

const stop = (name, state, word) =>
  `<li data-state="${state}"${state === "now" ? ' aria-current="step"' : ""}><h3>${name}</h3><span class="step-state">${word}</span></li>`;

/** The sheet of the third row, closed. `body` is what stands in it. */
export const sheet = (
  body = `<dl class="spec"><div><dt>Checks</dt><dd>12 of 12 passed</dd></div><div><dt>Branch</dt><dd>night-crew</dd></div></dl><p>The planner read <a href="#calendar">the calendar</a> of the night crew two times.</p><ul><li>It waits for <a href="#answer">an answer</a> now</li><li>The next look is in one hour</li></ul>`,
) => `<dialog class="sheet" aria-labelledby="sheet-title">
  <div class="sheet-bar">
    <button type="button" class="btn sheet-back">Back to Work</button>
    <span class="row-id">JOB-138</span>
    <button type="button" class="btn sheet-previous" aria-label="Previous"></button>
    <button type="button" class="btn sheet-next" aria-label="Next" aria-disabled="true"></button>
    <span class="sheet-grip" aria-hidden="true"></span>
  </div>
  <div class="sheet-view">
    <div class="sheet-head">
      <span class="state" data-state="blocked">Blocked</span>
      <h2 class="sheet-title" id="sheet-title">Planner: read the calendar of the night crew</h2>
      <p class="row-facts">opened 25 Nov, night crew</p>
    </div>
    <ol class="steps sheet-route" aria-label="Route">${stop("Queue", "done", "Done")}${stop("Working", "now", "Now")}${stop("Review", "next", "Next")}</ol>
    <div class="sheet-body">${body}<div class="actions"><button type="button" class="btn primary">Stop the work</button></div></div>
  </div>
  <div class="sheet-frame" aria-hidden="true"></div>
</dialog>`;

/** A page with a list of work, and what stands with it. */
export const sheetPage = (body, level = "") =>
  hostPage(
    `<section class="section">${head("Work", "at this moment")}<div class="section-body">${body}</div></section>`,
  ).replace("<html", `<html${level && ` data-motion="${level}"`}`);
