// The marker as the reader sees it: the painted stroke under the key numbers of
// a title and of a claim, and no stroke under any other emphasis.
import assert from "node:assert/strict";
import { test } from "node:test";
import { hexToRgb } from "../../tools/colour.mjs";
import { openPage } from "./browser.mjs";
import { DEEPER, EDGES, strokeOf, VIEWS } from "./marker.mjs";
import { KIT_CSS } from "./rules.mjs";

const LONG = "148 pull requests in the five weeks before the holidays";
const PAGE = `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Marker</title><link rel="stylesheet" href="${KIT_CSS}"></head><body><main class="page">
  <header class="hero"><h1>We merged <em id="title">${LONG}</em></h1>
    <p class="lede">The <em id="lede">lede</em> has none.</p></header>
  <section class="section"><div class="section-head"><h2>A <em id="head">head</em></h2></div>
    <div class="section-body"><p>A <em id="prose">paragraph</em> has none.</p>
      <figure class="figure"><figcaption class="claim">We merged <em id="claim">${LONG}</em></figcaption>
        <p class="source">The <em id="source">source</em> has none.</p></figure>
      <figure class="figure" data-colourway="jasper"><figcaption class="claim">Rounds fell to <em id="part">1.4 per PR</em></figcaption></figure>
      <aside class="callout"><strong class="callout-title">Note</strong><p>A <em id="note">callout</em> has none.</p></aside>
    </div></section></main></body></html>`;
const PLAIN = ["lede", "head", "prose", "source", "note"];

/** Runs in the page: for each em, its background, the size of its text and the
    box of each of its lines in the full page. */
const boxesOf = () =>
  Object.fromEntries(
    [...document.querySelectorAll("em")].map((em) => {
      const style = getComputedStyle(em);
      return [
        em.id,
        {
          image: style.backgroundImage,
          size: parseFloat(style.fontSize),
          lines: [...em.getClientRects()].map((box) => ({
            left: box.left + scrollX,
            right: box.right + scrollX,
            bottom: box.bottom + scrollY,
          })),
        },
      ];
    }),
  );

/** Runs in a blank page: for each place, the share of the pixels in its row
    that have its colour. A channel can differ by 2. */
async function sharesOf({ source, places }) {
  const image = new Image();
  image.src = source;
  await image.decode();
  const canvas = new OffscreenCanvas(image.width, image.height);
  const context = canvas.getContext("2d");
  context.drawImage(image, 0, 0);
  return places.map(({ left, right, y, colour }) => {
    const x = Math.ceil(left);
    const width = Math.floor(right) - x;
    const { data } = context.getImageData(x, Math.floor(y), width, 1);
    let same = 0;
    for (let i = 0; i < data.length; i += 4)
      same += colour.every((value, k) => Math.abs(value - data[i + k]) <= 2);
    return same / width;
  });
}

test("each line of a key number has the stroke, and no other em has one", async () => {
  const [survey, jasper] = VIEWS;
  assert.equal(jasper.colourway, "jasper");
  for (const theme of ["light", "dark"]) {
    const tab = await openPage(PAGE, { theme });
    const boxes = await tab.evaluate(boxesOf);
    const png = await tab.screenshot({ fullPage: true });
    await tab.context().close();
    for (const id of PLAIN) assert.equal(boxes[id].image, "none", id);
    for (const id of ["title", "claim"])
      assert.ok(boxes[id].lines.length >= 2, `${id} wraps`);

    const places = Object.entries({
      title: survey,
      claim: survey,
      part: jasper,
    }).flatMap(([id, view]) => {
      const { image, size, lines } = boxes[id];
      assert.match(image, /^linear-gradient\(to top, /, id);
      const colour = hexToRgb(strokeOf(view[theme], theme)).map((value) =>
        Math.round(value * 255),
      );
      const [low, high] = EDGES[id === "title" ? ".hero h1 em" : ".claim em"];
      return lines.flatMap(({ left, right, bottom }, i) =>
        [
          ["under", low / 2],
          ["in", (low + high) / 2],
          ["over", high + 0.1],
        ].map(([where, em]) => ({
          name: `${theme} ${id} line ${i + 1} ${where}`,
          where,
          left,
          right,
          y: bottom - em * size,
          colour,
        })),
      );
    });
    const lab = await openPage("<!doctype html><title>Lab</title>");
    const shares = await lab.evaluate(sharesOf, {
      source: `data:image/png;base64,${png.toString("base64")}`,
      places,
    });
    await lab.context().close();
    for (const [i, { name, where }] of places.entries())
      if (where === "in")
        // The letters take the rest of the row.
        assert.ok(shares[i] > 0.3, `${name}: ${shares[i]}`);
      else assert.ok(shares[i] < 0.05, `${name}: ${shares[i]}`);
  }
});

/** Runs in the page: the room under the baseline of the font of each em, in em. */
const depthsOf = () =>
  [...document.querySelectorAll("em")].map((em) => {
    const { fontWeight, fontFamily } = getComputedStyle(em);
    const context = new OffscreenCanvas(1, 1).getContext("2d");
    context.font = `${fontWeight} 1000px ${fontFamily}`;
    return context.measureText("x").fontBoundingBoxDescent / 1000;
  });

/** Runs in a blank page: for each box with the letter x, the ends of the stroke
    over the baseline, as shares of the height of the letter. */
async function reachOf({ source, boxes }) {
  const image = new Image();
  image.src = source;
  await image.decode();
  const canvas = new OffscreenCanvas(image.width, image.height);
  const context = canvas.getContext("2d");
  context.drawImage(image, 0, 0);
  return boxes.map(({ left, top, right, bottom, colour }) => {
    const [x, y] = [Math.ceil(left), Math.floor(top)];
    const width = Math.floor(right) - x;
    const height = Math.ceil(bottom) - y;
    const { data } = context.getImageData(x, y, width, height);
    const dark = (i) => data[i] + data[i + 1] + data[i + 2] < 384;
    const rows = { ink: [], stroke: [] };
    for (let row = 0; row < height; row += 1) {
      let [ink, stroke] = [false, false];
      for (let i = row * width * 4; i < (row + 1) * width * 4; i += 4) {
        ink ||= dark(i);
        stroke ||= colour.every((v, k) => Math.abs(v - data[i + k]) <= 2);
      }
      // The letter leaves the start of the box free. The frame of the hero does
      // not, and it can cross the box.
      if (ink && !dark(row * width * 4)) rows.ink.push(row);
      if (stroke) rows.stroke.push(row);
    }
    const baseline = rows.ink.at(-1) + 1;
    const letter = baseline - rows.ink[0];
    return [
      (baseline - rows.stroke[0]) / letter,
      (baseline - rows.stroke.at(-1) - 1) / letter,
    ];
  });
}

test("the stroke has one place against the letters of a title and a claim", async () => {
  // Large text, so that one row of pixels is a small share of a letter.
  const page = `<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Letters</title><link rel="stylesheet" href="${KIT_CSS}"><style>html { font-size: 400% }</style></head><body><main class="page"><header class="hero"><h1><em>x</em></h1></header><figure class="figure"><figcaption class="claim"><em>x</em></figcaption></figure></main></body></html>`;
  const tab = await openPage(page, { width: 1360 });
  const [title, claim] = await tab.evaluate(depthsOf);
  assert.ok(Math.abs(claim - title - DEEPER) < 0.002, `${title}, ${claim}`);
  const boxes = await tab.evaluate(() =>
    [...document.querySelectorAll("em")].map((em) => {
      const { left, top, right, bottom } = em.getBoundingClientRect();
      return { left, top, right, bottom };
    }),
  );
  const png = await tab.screenshot({ fullPage: true });
  await tab.context().close();
  const colour = hexToRgb(strokeOf(VIEWS[0].light, "light")).map((value) =>
    Math.round(value * 255),
  );
  const lab = await openPage("<!doctype html><title>Lab</title>");
  const [ofTitle, ofClaim] = await lab.evaluate(reachOf, {
    source: `data:image/png;base64,${png.toString("base64")}`,
    boxes: boxes.map((box) => ({ ...box, colour })),
  });
  await lab.context().close();
  const shares = `title ${ofTitle}, claim ${ofClaim}`;
  // The stroke starts under the baseline and covers a good third of the letter.
  assert.ok(ofTitle[0] > 0.3 && ofTitle[0] < 0.5 && ofTitle[1] < 0, shares);
  for (const i of [0, 1])
    assert.ok(Math.abs(ofTitle[i] - ofClaim[i]) < 0.06, shares);
});
