// Each piece gives its own elements all of their look: README.md, "Own
// elements". Each page shows two times: with the kit, and in a host that holds
// a block without `base`. The picture of each piece must be the same.
import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { test } from "node:test";
import { LIB_URL } from "../../check/check.mjs";
import { cssOf, NAMES } from "../blocks.mjs";
import { build } from "../build.mjs";
import { openPage } from "./browser.mjs";
import { board, figure, floor, head, hostPage, SLOTS } from "./host.mjs";
import { readsPage } from "./reads-page.mjs";
import { bareSheet, formsPage, listMarkup } from "./row-forms.mjs";
import { KIT_CSS } from "./rules.mjs";
import { linkRows, sheet, sheetPage } from "./sheet-page.mjs";
import { storyPage } from "./story-page.mjs";
import { drawnUnits, plainUnits, unitItems, unitsPage } from "./units-page.mjs";

const read = (path) =>
  readFileSync(new URL(`../${path}`, import.meta.url), "utf8");
const files = readdirSync(new URL("../pages/", import.meta.url))
  .filter((file) => file.endsWith(".html"))
  .sort();
/** A link in each short text that holds one: a section head, a stat and a claim. */
const LINKS = hostPage(`<section class="section">
  ${head('Merged in <a href="#a">one week</a>', 'against <a href="#b">last week</a>')}
  <div class="section-body">
    <dl class="stats">${["31", "4 min"]
      .map(
        (value) => `<div class="stat"><dt>The <a href="#c">wait</a> of a PR</dt>
      <dd class="value">${value}</dd><dd class="delta">+7 on <a href="#d">yesterday</a></dd></div>`,
      )
      .join("")}</dl>
    ${figure("", SLOTS).replace(
      "></figcaption>",
      '>Slots in use rose <em>from 14 to 22</em> after <a href="#e">the fix of the queue</a></figcaption>',
    )}
  </div></section>`);
/** The pages of the kit, a page with links, then a page whose parts have no
 * data. The foot of that page has a sentence of its own, which is content. Last,
 * a list of rows with an address, the same list under an open sheet, and the
 * forms of a unit plot: no page of the kit can have a piece whose script is not
 * in the kit. */
const UNITS = unitItems(60);
const PAGES = new Map([
  ...files.map((file) => [file, read(`pages/${file}`)]),
  ["links in short texts", LINKS],
  ...["loading", "empty", "failed"].map((state) => {
    const load = `data-load="${state}" data-cause="source" data-retry`;
    const html = floor(load).replace(/<footer[\s\S]*?<\/footer>/, () =>
      board(load),
    );
    return [`parts that are ${state}`, html];
  }),
  ["a story", storyPage()],
  ["a seed library", readsPage()],
  ["rows with an address", sheetPage(linkRows())],
  ["a row with its sheet open", sheetPage(linkRows() + sheet())],
  ["lists of things that are no work", formsPage()],
  [
    "a sheet with no state and no key",
    sheetPage(listMarkup("no state and no key") + bareSheet()),
  ],
  ["a unit plot without script", unitsPage(plainUnits(UNITS))],
  [
    "a unit plot, and one with a held square",
    unitsPage(drawnUnits(UNITS), drawnUnits(UNITS, { at: 20, held: true })),
  ],
  [
    "a unit plot that scrolls, with a peek",
    unitsPage(
      drawnUnits(UNITS, { most: 20, at: 20, only: "shipped", dense: true }),
    ),
  ],
]);

/** The roots of each piece. `base` is the page, and motion has no element. */
const ROOTS = {
  page: ".page",
  hero: ".hero",
  stats: ".stats",
  spec: ".spec",
  callout: ".callout",
  state: ".state",
  table: ".table-wrap, .table",
  foot: ".foot",
  button: ".btn, .actions",
  actionbar: ".actionbar, .answer",
  chart: ".chart",
  "chart-hbars": '.chart[data-type="hbars"]',
  "chart-multiples": '.chart[data-type="multiples"]',
  "chart-paired": '.chart[data-type="paired"]',
  code: ".code-box",
  compare: ".compare",
  console: ".console-head, .console-foot",
  field: ".field, .field-row",
  figure: ".figure, .grid",
  filterbar: ".filterbar",
  flow: ".flow",
  key: ".key",
  meter: ".meter",
  part: ".why, .fail, .load",
  readout: ".readout",
  "row-link": ".row > a, .row-line",
  rows: ".rows, .more, .empty",
  scrub: ".chart[data-scrub]",
  segmented: ".seg",
  sheet: ".sheet",
  steps: ".steps",
  "table-bars": ".table[data-bars], .table[data-sort]",
  tabs: ".board, .tabs",
  timeline: ".timeline",
  toggle: ".toggle",
  tools:
    ".tools-hint, .tools-choices, .tools-find, .tools-search, .tools-line > *",
  units: ".units, .unit-key, .chart[data-type='units'], .unit-answer",
};

/** All that a host gives the pieces: the font, the ground and the room. */
const HOST = `
  html {
    background: var(--ground);
  }
  body {
    container: page / inline-size;
    margin: 0;
    font-family: var(--font-text);
    font-size: var(--read-size);
    line-height: var(--read-leading);
    color: var(--ink);
  }`;

/**
 * What else the host gives, because the piece must not. Each entry needs a
 * reason from "Own elements" in README.md.
 */
const ALLOWED = [
  {
    content: ".section-body > ol:not([class]) em, .steps em",
    look: "font-style: normal; font-weight: 600;",
    reason: "a writer puts the em in the text, and the markup does not name it",
  },
];

/** A style in the page finds the font files only by their full address. */
const inPage = (css) => css.replace(/url\("(?!data:)/g, `$&${LIB_URL}`);
const KIT = inPage(build()["kit.css"]);

/** The page of a host with a block, and the one file that no block has. */
function hostCss(names) {
  const allowed = ALLOWED.map(({ content, look }) => `${content} { ${look} }`);
  return inPage(
    [
      read("src/pieces/fonts.css"),
      cssOf(names),
      `@layer grammar {\n${read("src/grammar/print.css")}}`,
      HOST,
      ...allowed,
    ].join("\n"),
  );
}

/** The host names each piece. The look that `page` gives each h3 stays in the
 * prose here, because a host can name `steps` and leave out `page`. */
function bareCss() {
  let css = hostCss(NAMES.filter((name) => name !== "base"));
  for (const [from, to] of [
    [".page h3 {", ".section-body > h3 {"],
    [".page :is(h2, h3)", ":is(.page h2, .section-body > h3)"],
  ]) {
    assert.equal(css.split(from).length, 2, from);
    css = css.replace(from, to);
  }
  return css;
}
const BARE = bareCss();

/** Runs in the page: shows what is hidden or closed, and returns the height that
 * a window needs for all of it. */
function showAll() {
  for (const row of document.querySelectorAll("details")) row.open = true;
  document.querySelector(".actionbar .btn")?.click();
  const sheet = document.querySelector("dialog.sheet");
  sheet?.showModal();
  for (const element of document.querySelectorAll(".page [hidden]"))
    element.hidden = false;
  const { height } = document.documentElement.getBoundingClientRect();
  // A sheet is as high as the window, and its content scrolls in it.
  const view = sheet?.querySelector(".sheet-view");
  const inSheet = view
    ? sheet.offsetHeight - view.clientHeight + view.scrollHeight
    : 0;
  return Math.ceil(Math.max(height, inSheet));
}
/** Runs in the page: waits until a new size of the window has its drawings. */
const settle = async () => {
  for (let i = 0; i < 4; i++) await new Promise(requestAnimationFrame);
};

/** Runs in the page: whether each part that loads has its word. The script shows
 * it only some time after the start, so without this wait a slow machine can get
 * it between two looks, or between the picture and the boxes of one look. */
const saysLoading = () =>
  document.querySelectorAll('.load[data-state="loading"]').length ===
  document.querySelectorAll('[data-part][data-load="loading"]').length;

/** Runs in the page: the box of each piece that shows. */
function boxesOf(roots) {
  return Object.entries(roots).flatMap(([name, selector]) =>
    [...document.querySelectorAll(selector)].map((element) => {
      const { left, top, width, height } = element.getBoundingClientRect();
      return { name, left, top: top + scrollY, width, height };
    }),
  );
}

/** Runs in the page: the focus ring of each control and region. */
function ringsOf() {
  return [
    ...document.querySelectorAll(
      ":is(a, button, input, select, summary, [tabindex='0']):not(:disabled)",
    ),
  ].flatMap((element) => {
    element.focus();
    if (!element.matches(":focus-visible")) return [];
    const { outline, outlineOffset } = getComputedStyle(element);
    const name = [element.localName, ...element.classList].join(".");
    return [`ring of ${name}: ${outline} ${outlineOffset}`];
  });
}

/** One page with a style: its picture, the boxes of its pieces, its rings. */
async function look(name, css, { width, script }) {
  const html = PAGES.get(name);
  const link = new RegExp(`<link rel="stylesheet" href="${KIT_CSS}"[ /]*>`);
  assert.match(html, link);
  const page = await openPage(
    html.replace(link, () => `<style>${css}</style>`),
    { width, script },
  );
  if (script) await page.waitForFunction(saysLoading);
  // The window holds the whole page, so the picture changes no size.
  const height = await page.evaluate(showAll);
  await page.setViewportSize({ width, height });
  // No frame comes in a page without script, and no drawing.
  if (script) await page.evaluate(settle);
  // The first chart answers a key, so the page has a scrub. The script of a unit
  // plot is not in the kit.
  const plot = page
    .locator(".chart:not([data-type='units']) > .chart-plot[tabindex]")
    .first();
  if (await plot.count()) {
    await plot.press("ArrowRight");
    await page.locator(".chart[data-scrub]").waitFor();
  }
  const png = await page.screenshot({ caret: "initial" });
  const boxes = await page.evaluate(boxesOf, ROOTS);
  const rings = await page.evaluate(ringsOf);
  await page.context().close();
  return {
    source: `data:image/png;base64,${png.toString("base64")}`,
    boxes,
    rings,
  };
}

/** The most that one colour channel of a pixel can differ, of 255. Chromium
 * does not draw a round corner the same each time, also with the same style. */
const NOISE = 2;

/** Runs in a blank page: the names of the pieces whose pictures differ. */
async function compare([one, other, noise]) {
  const contextOf = async ({ source }) => {
    const image = new Image();
    image.src = source;
    await image.decode();
    const canvas = new OffscreenCanvas(image.width, image.height);
    const context = canvas.getContext("2d", { willReadFrequently: true });
    context.drawImage(image, 0, 0);
    return context;
  };
  const contexts = [await contextOf(one), await contextOf(other)];
  const differs = (box, i) => {
    const pair = [box, other.boxes[i]];
    if (
      pair.some(
        ({ width, height }) => width !== box.width || height !== box.height,
      )
    )
      return true;
    if (!box.width || !box.height) return false;
    const [a, b] = pair.map(({ left, top, width, height }, k) => {
      const [x, y] = [Math.floor(left), Math.floor(top)];
      const { data } = contexts[k].getImageData(
        x,
        y,
        Math.ceil(left + width) - x,
        Math.ceil(top + height) - y,
      );
      return data;
    });
    return (
      a.length !== b.length ||
      a.some((value, k) => Math.abs(value - b[k]) > noise)
    );
  };
  return one.boxes.filter(differs).map(({ name }) => name);
}

/** The pieces that differ in one state of a page, and the pieces that show. */
async function faultsOf(name, css, state) {
  const [kit, host] = [
    await look(name, KIT, state),
    await look(name, css, state),
  ];
  assert.deepEqual(
    host.boxes.map(({ name }) => name),
    kit.boxes.map(({ name }) => name),
  );
  const lab = await openPage("<!doctype html><title>Lab</title>");
  const names = await lab.evaluate(compare, [kit, host, NOISE]);
  await lab.context().close();
  return {
    faults: [
      ...new Set(names),
      ...host.rings.filter((ring, i) => ring !== kit.rings[i]),
    ],
    rings: kit.rings,
    seen: kit.boxes.filter(({ width, height }) => width && height),
  };
}

test("each piece has its roots here", () => {
  assert.deepEqual(
    Object.keys(ROOTS).sort(),
    NAMES.filter((name) => !["base", "motion"].includes(name)).sort(),
  );
});

const shown = new Set();
for (const page of PAGES.keys())
  test(`${page}: each piece looks the same in a host without base`, async () => {
    const lines = [];
    for (const width of [390, 1360])
      for (const script of [true, false]) {
        const state = { width, script };
        const { faults, rings, seen } = await faultsOf(page, BARE, state);
        for (const { name } of seen) shown.add(name);
        for (const fault of faults)
          lines.push(`${width}${script ? "" : " without script"}: ${fault}`);
        for (const ring of rings) assert.match(ring, / solid 2px /);
      }
    assert.equal(lines.length, 0, `\n${lines.join("\n")}`);
  });

test("the pages show each piece", () => {
  assert.deepEqual(
    Object.keys(ROOTS).filter((name) => !shown.has(name)),
    [],
  );
});

test("each allowed difference is on a page", async () => {
  for (const { content, reason } of ALLOWED) {
    assert.ok(reason);
    const counts = [];
    for (const file of files) {
      const page = await openPage(file);
      counts.push(await page.locator(content).count());
      await page.context().close();
    }
    assert.ok(counts.some(Boolean), content);
  }
});

test("planted: a piece that leaves its look to base.css", async () => {
  const without = (rule) => {
    assert.equal(BARE.split(rule).length, 2, rule);
    return BARE.replace(rule, "");
  };
  const state = { width: 390, script: true };
  const margins = await faultsOf(
    "decision.html",
    without(
      "  :where(.callout p) {\n    margin: 0;\n    text-wrap: pretty;\n  }\n",
    ),
    state,
  );
  assert.deepEqual(margins.faults, ["page", "callout"]);
  const ring = await faultsOf(
    "decision.html",
    without(
      "  :where(.toggle > input:focus-visible) {\n    outline: 2px solid var(--focus);\n    outline-offset: 2px;\n  }\n",
    ),
    state,
  );
  assert.equal(ring.faults.length, 1);
  assert.match(ring.faults[0], /^ring of input: /);
  // The colour of a link is that of the browser without its rule.
  const withoutLinks = (page, links) =>
    faultsOf(
      page,
      without(
        `  :where(${links}) {\n    color: inherit;\n    text-decoration-line: underline;\n    text-underline-offset: 3px;\n  }\n`,
      ),
      state,
    );
  for (const [links, piece] of [
    [".section-head :is(h2, .head-fact) a", "page"],
    [".stat :is(dt, .delta) a", "stats"],
    [".claim a, .comment a, .source a", "figure"],
  ]) {
    const { faults } = await withoutLinks("links in short texts", links);
    assert.deepEqual(faults, [...new Set(["page", piece])], links);
  }
  // An open sheet covers the page, so a piece behind it can differ too.
  const { faults } = await withoutLinks(
    "a row with its sheet open",
    ".sheet-body > :is(p, ul, ol):not([class]) a",
  );
  assert.ok(faults.includes("sheet"), `${faults}`);
});
