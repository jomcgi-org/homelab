// A page with a host: three parts that load, and what a host writes in them.
import { KIT_CSS } from "./rules.mjs";

export const KIT_JS = KIT_CSS.replace(/css$/, "js");
const SCRIPT = `<script defer src="${KIT_JS}"></script>`;

/** The text of a page with a script. `body` is what stands in `main`. */
export const hostPage = (body, script = SCRIPT) =>
  `<!doctype html><html lang="en"><head><meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Factory floor</title><link rel="stylesheet" href="${KIT_CSS}">
  ${script}</head>
  <body><main class="page">${body}</main></body></html>`;

export const head = (name, fact) =>
  `<div class="section-head"><h2>${name}</h2><span class="head-fact">${fact}</span></div>`;

/** What the figure of the slots says when it is empty. */
export const NO_SLOT = "No slot was in use between 05:00 and 09:00.";

/** Five rows for the figure of the slots. */
export const SLOTS = [14, 15, 17, 20, 22]
  .map(
    (slots, i) =>
      `<tr><th scope="row"><time datetime="2026-12-22T0${5 + i}:00Z">0${5 + i}:00</time></th><td class="num">${slots}</td></tr>`,
  )
  .join("");

/** The figure of the slots. `more` is more attributes of the figure. */
export const figure = (more = 'data-load="loading"', rows = "") =>
  `<figure class="figure" data-part="trend" data-fresh="PT15M" ${more}>
    <figcaption class="claim"></figcaption>
    <table class="table" data-chart="line"><caption>Slots in use, by hour</caption>
      <thead><tr><th scope="col">Hour</th><th scope="col" class="num">Slots</th></tr></thead>
      <tbody>${rows}</tbody></table>
    <p class="why">${NO_SLOT}</p>
    <p class="source">Source: slot counter · Slots in use at the full hour · 05:00 to 09:00, 22 Dec 2026</p>
  </figure>`;

const stat = (name, lead = "") =>
  `<div class="stat ${lead}"><dt>${name}</dt><dd class="value"></dd><dd class="delta"></dd></div>`;

/** Three parts: a section with stats, a figure and a section with a list. */
export const floor = (more = 'data-load="loading"', script = undefined) =>
  hostPage(
    `
  <section class="section" data-part="numbers" data-fresh="PT15M" ${more}>
    ${head("By the numbers", "today")}
    <div class="section-body">
      <dl class="stats">${stat("PRs merged", "lead")}${stat("Median wait")}${stat("Queue ejections")}</dl>
      <p class="why">No PR merged today.</p>
    </div>
  </section>
  <section class="section">
    ${head("Slots in use", "five hours")}
    <div class="section-body">${figure(more)}</div>
  </section>
  <section class="section" data-part="work" data-fresh="PT15M" ${more}>
    ${head("Work", "at this moment")}
    <div class="section-body">
      <ul class="rows">${'<li class="row"></li>'.repeat(3)}</ul>
      <p class="why">No item is in work.</p>
    </div>
  </section>
  <footer class="foot"><p>The end of the page</p></footer>`,
    script,
  );

/** A board with two stages, a filter and a readout. `drawn` is what stands in
    the first tab before its list. */
export const board = (
  more = 'data-load="loading"',
  { part = 'data-part="stages"', drawn = "" } = {},
) =>
  `<div class="board" ${part} data-fresh="PT2M" ${more}>
    <div class="tabs" role="tablist" aria-label="Work by stage" hidden></div>
    <div class="filterbar" hidden><label class="field"><span>Filter by title or id</span>
      <input type="text" data-filter="text" autocomplete="off"></label></div>
    <p class="readout" role="status" aria-live="polite"></p>
    ${["Queue", "Running"]
      .map(
        (name, i) => `<section id="${name}"><h3>${name}</h3>${i ? "" : drawn}
      <ul class="rows">${'<li class="row"></li>'.repeat(3)}</ul>
      <p class="empty" hidden>No row matches. <button type="button" class="btn">Clear</button></p></section>`,
      )
      .join("")}
    <p class="why">No item is in work.</p>
  </div>`;

/** Runs in the page: a host that writes the data of each part. */
export function writeData({ at }) {
  const all = (selector) => [...document.querySelectorAll(selector)];
  const values = ["31", "4 min", "2"];
  const deltas = ["+7 on yesterday", "−3 min, better", "0 yesterday"];
  all(".value").forEach((e, i) => (e.textContent = values[i]));
  all(".delta").forEach((e, i) => (e.textContent = deltas[i]));
  for (const claim of all(".claim"))
    claim.textContent =
      "Slots in use rose from 14 at five in the morning to 22 at nine, and 8 of the 30 slots are still free";
  for (const body of all("table[data-chart] tbody"))
    body.innerHTML = [14, 15, 17, 20, 22]
      .map(
        (slots, i) =>
          `<tr><th scope="row"><time datetime="2026-12-22T0${5 + i}:00Z">0${5 + i}:00</time></th><td class="num">${slots}</td></tr>`,
      )
      .join("");
  const titles = [
    "Healer: retry a dead session",
    "Cache: drop old entries",
    "Queue: show why a PR left",
  ];
  all(".row").forEach((row, i) => {
    row.innerHTML = `<details><summary><span class="state" data-state="running">Running</span><span class="row-id">HOME-${190 + i}</span><span class="row-title">${titles[i % 3]}</span><span class="row-facts">coder, ${12 + i} min</span><span class="chev" aria-hidden="true"></span></summary><div class="row-body"><dl class="spec"><div><dt>Checks</dt><dd>passed</dd></div></dl></div></details>`;
  });
  for (const part of all("[data-part]")) {
    part.dataset.at = at;
    delete part.dataset.load;
  }
}
