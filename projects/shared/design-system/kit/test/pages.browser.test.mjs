// Each file of pages/ in a browser: the page checks, the page without script,
// and the page on paper. A planted page shows that each of the three can fail.
import assert from "node:assert/strict";
import { readdirSync } from "node:fs";
import { test } from "node:test";
import { faultsOf, openPage } from "./browser.mjs";
import { KIT_CSS } from "./rules.mjs";

const pages = readdirSync(new URL("../pages/", import.meta.url))
  .filter((file) => file.endsWith(".html"))
  .sort();

const planted = (body, head = "") =>
  `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Planted</title><link rel="stylesheet" href="${KIT_CSS}">${head}</head><body><main class="page">${body}</main></body></html>`;

/** Where script may write text: a drawing, a control and a readout. */
const SCRIPT_TEXT = [
  'svg, [aria-hidden="true"]',
  'button, summary, select, label, [role="tab"]',
  'output, [role="status"]',
].join();

/** Runs in the page: each piece of text that shows, in page order. */
function shownText(except) {
  const folded = (element) => {
    for (let e = element; e; e = e.parentElement) {
      const { width, height } = e.getBoundingClientRect();
      const { overflow } = getComputedStyle(e);
      if (overflow !== "visible" && (width <= 1.5 || height <= 1.5))
        return true;
    }
    return false;
  };
  const found = [];
  const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
  while (walker.nextNode()) {
    const text = walker.currentNode.data.replace(/\s+/g, " ").trim();
    const parent = walker.currentNode.parentElement;
    if (
      text &&
      !(except && parent.closest(except)) &&
      parent.checkVisibility({
        opacityProperty: true,
        visibilityProperty: true,
      }) &&
      !folded(parent)
    )
      found.push(text);
  }
  return found;
}

/** The text that wrongly shows only with script, one line for each piece. */
async function scriptOnlyText(page) {
  const lines = [];
  for (const width of [390, 1360]) {
    const texts = [];
    for (const script of [true, false]) {
      const tab = await openPage(page, { width, script });
      texts.push(await tab.evaluate(shownText, script ? SCRIPT_TEXT : ""));
      await tab.context().close();
    }
    const left = [...texts[1]];
    for (const text of texts[0]) {
      const at = left.indexOf(text);
      if (at < 0) lines.push(`${width}: only with script: ${text}`);
      else left.splice(at, 1);
    }
    if (!texts[0].length) lines.push(`${width}: the page shows no text`);
  }
  return lines;
}

// A4 is 794 px wide, and @page takes 16 mm on each side. This is under 760 px,
// so a table.stack that is not a table on paper shows here.
const PAPER = 673;

/** Runs in the page: what is wrong with it on paper. */
function paperFaults(paper) {
  const lines = [];
  const name = (e) =>
    [e.tagName.toLowerCase(), ...e.classList].join(".") +
    ` "${e.textContent.replace(/\s+/g, " ").trim().slice(0, 30)}"`;
  const canvas = document.createElement("canvas");
  const context = canvas.getContext("2d", { willReadFrequently: true });
  /** The contrast of a CSS colour on white. */
  const onWhite = (colour) => {
    context.fillStyle = "white";
    context.fillRect(0, 0, 1, 1);
    context.fillStyle = colour;
    context.fillRect(0, 0, 1, 1);
    const [r, g, b] = [...context.getImageData(0, 0, 1, 1).data].map((v) =>
      v / 255 <= 0.04045 ? v / 255 / 12.92 : ((v / 255 + 0.055) / 1.055) ** 2.4,
    );
    return 1.05 / (0.2126 * r + 0.7152 * g + 0.0722 * b + 0.05);
  };
  for (const e of document.body.querySelectorAll("*")) {
    if (!e.checkVisibility()) continue;
    const box = e.getBoundingClientRect();
    if (box.width <= 1.5 || box.height <= 1.5) continue;
    if (box.left < -0.5 || box.right > paper + 0.5)
      lines.push(`wider than the paper: ${name(e)}`);
    const style = getComputedStyle(e);
    if (
      e instanceof HTMLElement &&
      style.overflowX !== "visible" &&
      e.scrollWidth > e.clientWidth + 1
    )
      lines.push(`cut on paper: ${name(e)}`);
    // Text in a drawing stands on its marks, which print in colour.
    const hasText = [...e.childNodes].some(
      (node) => node.nodeType === Node.TEXT_NODE && node.data.trim(),
    );
    if (e instanceof HTMLElement && hasText && onWhite(style.color) < 4.5)
      lines.push(`light text: ${name(e)}: ${style.color}`);
  }
  for (const table of document.querySelectorAll("table.stack")) {
    const shows = [table, table.tHead, ...table.rows].map((e) =>
      e ? getComputedStyle(e).display : "table-header-group",
    );
    const want = ["table", "table-header-group"];
    if (
      shows.some((display, i) => display !== (want[i] ?? "table-row")) ||
      table.tHead?.getBoundingClientRect().height <= 1.5
    )
      lines.push(`records and no table: ${name(table)}`);
  }
  return lines;
}

/** Runs in a blank page: the colour that most of an image has. */
async function mainColour(source) {
  const image = new Image();
  image.src = source;
  await image.decode();
  const canvas = new OffscreenCanvas(image.width, image.height);
  const context = canvas.getContext("2d");
  context.drawImage(image, 0, 0);
  const { data } = context.getImageData(0, 0, image.width, image.height);
  const counts = new Map();
  for (const pixel of new Uint32Array(data.buffer))
    counts.set(pixel, (counts.get(pixel) ?? 0) + 1);
  const [[most]] = [...counts].sort((a, b) => b[1] - a[1]);
  return [most & 255, (most >> 8) & 255, (most >> 16) & 255].join(" ");
}

/** The faults of the page on paper, for a reader who prefers dark. */
async function printFaults(page) {
  const tab = await openPage(page, { width: PAPER, theme: "dark" });
  await tab.emulateMedia({ media: "print" });
  const lines = await tab.evaluate(paperFaults, PAPER);
  const png = await tab.screenshot({ fullPage: true, caret: "initial" });
  await tab.context().close();
  const lab = await openPage("<!doctype html><title>Lab</title>");
  const ground = await lab.evaluate(
    mainColour,
    `data:image/png;base64,${png.toString("base64")}`,
  );
  await lab.context().close();
  if (ground !== "255 255 255") lines.unshift(`the ground is ${ground}`);
  return lines;
}

const CHECKS = [
  ["has no fault in four states", faultsOf],
  ["shows all of its text without script", scriptOnlyText],
  ["prints as dark text on white in the width of A4", printFaults],
];
test("there is a page to check", () => assert.ok(pages.length));
for (const file of pages)
  for (const [name, faults] of CHECKS)
    test(`${file} ${name}`, async () => {
      const lines = (await faults(file)).map((line) => `${file}: ${line}`);
      assert.equal(lines.length, 0, `\n${lines.join("\n")}`);
    });

test("planted: text of 12 px", async () => {
  const page = planted('<p style="font-size: 12px">Small text</p>');
  assert.deepEqual(
    await faultsOf(page),
    ["390 light", "390 dark", "1360 light", "1360 dark"].map(
      (state) => `${state} type-floor: p "Small text": 12 px (limit: 14 px)`,
    ),
  );
});

test("planted: a paragraph that only script writes", async () => {
  const page = planted(
    "<p>Always here</p><p id='late'></p><script>late.textContent = 'Late words'</script>",
  );
  assert.deepEqual(await scriptOnlyText(page), [
    "390: only with script: Late words",
    "1360: only with script: Late words",
  ]);
});

test("planted: script text in a drawing, a control and a readout", async () => {
  const places = [
    "<svg width='200' height='30'><text y='20'></text></svg>",
    "<div aria-hidden='true'><span></span></div>",
    "<button></button>",
    "<details open><summary></summary></details>",
    "<label></label>",
    "<div role='tab'></div>",
    "<output></output>",
    "<p role='status'></p>",
  ];
  const write = (fill) =>
    `<p>Always here</p>${places.join("")}<select></select><script>
      for (const e of document.querySelectorAll("text, span, button, summary, label, [role], output")) e.textContent = "Late words";
      document.querySelector("select").append(new Option("Late words"));
      ${fill}</script>`;
  assert.deepEqual(await scriptOnlyText(planted(write(""))), []);
  // The page shows the words, so the test did not pass on an empty page.
  const tab = await openPage(planted(write("")));
  const shown = await tab.evaluate(shownText, "");
  await tab.context().close();
  assert.equal(
    shown.filter((text) => text === "Late words").length >= places.length,
    true,
    shown.join(),
  );
});

test("planted: script text in a plain div of a figure", async () => {
  const page = planted(
    "<p>Always here</p><figure><div id='late'></div></figure><script>late.textContent = 'Late words'</script>",
  );
  assert.deepEqual(await scriptOnlyText(page), [
    "390: only with script: Late words",
    "1360: only with script: Late words",
  ]);
});

test("planted: a dark ground on paper", async () => {
  const page = planted(
    "<p>Dark words</p>",
    "<style>html { background: #0d1420 !important }</style>",
  );
  assert.deepEqual(await printFaults(page), ["the ground is 13 20 32"]);
});

test("planted: light text, a wide box and records on paper", async () => {
  const page = planted(
    `<p style="color: #e8eef6">Pale words</p><div style="width: 900px; height: 9px"></div>
    <table class="table stack"><thead><tr><th>A</th></tr></thead><tbody><tr style="display: grid"><td>1</td></tr></tbody></table>`,
  );
  assert.deepEqual(await printFaults(page), [
    'light text: p "Pale words": rgb(232, 238, 246)',
    'wider than the paper: div ""',
    'records and no table: table.table.stack "A1"',
  ]);
});
