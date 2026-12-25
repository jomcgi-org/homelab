// An invented page that passes every check, and one change for each fault.
export const FONT = "Inter Variable";
export const LIB = "https://artifact.jomcgi.dev/_lib/";

const CSS = `
@font-face { font-family: "${FONT}"; src: url("${LIB}inter.woff2") format("woff2"); font-weight: 100 900; }
:root { color-scheme: light dark; }
* { box-sizing: border-box; }
body { margin: 0; padding: 16px; font: 16px/1.5 "${FONT}", sans-serif; background: light-dark(#fff, #161616); color: light-dark(#1a1a1a, #eee); }
a { color: inherit; }
h1 { font-size: 28px; }
nav { display: flex; gap: 8px; }
.tab, button { display: inline-flex; align-items: center; min-width: 44px; min-height: 44px; font: inherit; }
label { display: flex; align-items: center; gap: 8px; min-height: 44px; }
input[type=text], select { min-height: 44px; font: inherit; }
svg { display: block; max-width: 100%; }
.bar { fill: #1a1a1a; }
.on-bar { fill: #fff; font-size: 14px; }
.tick { fill: currentColor; font-size: 12px; }
.scroll { overflow-x: auto; }
table { width: 1600px; }
.reader { position: absolute; width: 1px; height: 1px; overflow: hidden; font-size: 10px; }
.fold { height: 0; overflow: hidden; font-size: 10px; }
.step { counter-increment: step; }
.step::before { content: counter(step) ". "; }
`;

const BODY = `
<h1>Weekly report</h1>
<p>Nine changes landed, and <a href="#detail">the detail</a> follows the chart.</p>
<nav><a class="tab" href="#one">One</a><a class="tab" href="#two">Two</a></nav>
<form>
  <label>Filter <input type="text" value="lock"></label>
  <label>Sort <select><option>Newest</option><option>Oldest</option></select></label>
  <label><input type="checkbox"> Only open</label>
  <button type="button">Apply</button>
</form>
<svg viewBox="0 0 320 120" width="320" height="120" role="img" aria-label="42 on Monday">
  <rect class="bar" x="20" y="20" width="80" height="70"></rect>
  <text class="on-bar" x="50" y="60">42</text>
  <text class="tick" x="48" y="110">Mon</text>
</svg>
<div class="scroll"><table><tr><td>A wide table</td><td>scrolls in its own box</td></tr></table></div>
<p class="step">Read the chart.</p>
<p class="reader">Only a screen reader gets this.</p>
<div class="fold">A closed note.</div>
<p id="detail">The end.</p>
<script src="${LIB}fixture.js"></script>
`;

/** The clean page with more style and more content. */
export function page({
  css = "",
  body = "",
  meta = '<meta name="viewport" content="width=device-width, initial-scale=1">',
} = {}) {
  return `<!doctype html><html lang="en"><head><meta charset="utf-8">${meta}
<title>Page check fixture</title><style>${CSS}${css}</style></head>
<body>${BODY}${body}</body></html>`;
}

const svg = (inner, attributes = "") =>
  `<svg viewBox="0 0 320 60" width="320" height="60" ${attributes}>${inner}</svg>`;

/**
 * Each entry adds one fault to the clean page. `element` and `value` match
 * the report. `phone` marks a check that runs at 390 px only.
 */
export const PLANTED = [
  {
    name: "a block wider than the window",
    check: "overflow",
    css: ".wide { width: 1500px; }",
    body: '<div class="wide">Wide block</div>',
    element: 'div.wide "Wide block"',
    value: /^from 16 to 1516 px$/,
  },
  {
    name: "a line of text wider than the window",
    check: "overflow",
    css: ".long { white-space: nowrap; }",
    body: `<p class="long">${"word ".repeat(300)}</p>`,
    element: /^p\.long "word word/,
    value: /^from 16 to \d+ px$/,
  },
  {
    name: "a fixed box that its scroll box does not hold",
    check: "overflow",
    css: ".pinned { position: fixed; top: 0; right: -60px; width: 100px; height: 20px; }",
    body: '<div class="scroll"><div class="pinned"></div></div>',
    element: "div.pinned",
    value: /px$/,
  },
  {
    name: "HTML text of 13 px",
    check: "type-floor",
    css: ".small { font-size: 13px; }",
    body: '<p class="small">Small words</p>',
    element: 'p.small "Small words"',
    value: /^13 px$/,
  },
  {
    name: "SVG text of 12 px that is no tick label",
    check: "type-floor",
    css: ".mark { fill: currentColor; font-size: 12px; }",
    body: svg('<text class="mark" x="10" y="30">Not a tick</text>'),
    element: 'text.mark "Not a tick"',
    value: /^12 px$/,
  },
  {
    name: "SVG text that the viewBox makes small",
    check: "type-floor",
    css: ".mark { fill: currentColor; font-size: 20px; }",
    body: '<svg viewBox="0 0 640 120" width="320" height="60"><text class="mark" x="10" y="60">Half size</text></svg>',
    element: 'text.mark "Half size"',
    value: /^10 px$/,
  },
  {
    name: "a tick label of 11 px",
    check: "type-floor",
    css: ".tick.low { font-size: 11px; }",
    body: svg('<text class="tick low" x="10" y="30">Tue</text>'),
    element: 'text.tick.low "Tue"',
    value: /^11 px$/,
  },
  {
    name: "generated text of 12 px",
    check: "type-floor",
    css: '.after::after { content: " small print"; font-size: 12px; }',
    body: '<p class="after">Terms</p>',
    element: 'p.after "Terms"',
    value: /^::after 12 px$/,
  },
  {
    name: "a button of 30 px",
    check: "touch",
    phone: true,
    css: ".short { min-height: 0; height: 30px; }",
    body: '<button class="short" type="button">Send it</button>',
    element: 'button.short "Send it"',
    value: /by 30 px$/,
  },
  {
    name: "a link alone in a list item",
    check: "touch",
    phone: true,
    css: "",
    body: '<ul><li><a class="alone" href="#one">Read more</a></li></ul>',
    element: 'a.alone "Read more"',
    value: /px$/,
  },
  {
    name: "an input with text of 14 px",
    check: "input-size",
    css: "input.code { font-size: 14px; }",
    body: '<label>Code <input class="code" type="text" aria-label="Code"></label>',
    element: 'input.code "Code"',
    value: /^14 px$/,
  },
  {
    name: "faint text",
    check: "contrast",
    css: ".faint { color: light-dark(#999, #666); }",
    body: '<p class="faint">Faint words</p>',
    element: 'p.faint "Faint words"',
    value: /^[23]\.\d\d:1$/,
  },
  {
    name: "text that opacity makes faint",
    check: "contrast",
    css: ".dim { opacity: 0.4; }",
    body: '<p class="dim">Dim words</p>',
    element: 'p.dim "Dim words"',
    value: /^[23]\.\d\d:1$/,
  },
  {
    name: "dark text on a dark translucent layer",
    check: "contrast",
    css: ".veil { background: rgb(0 0 0 / 0.8); color: #222; }",
    body: '<p class="veil">Veiled words</p>',
    element: 'p.veil "Veiled words"',
    value: /^1\.\d\d:1$/,
  },
  {
    name: "text that fades with its own ground",
    check: "contrast",
    css: ".ghost { background: #111; color: #fff; opacity: 0.25; }",
    body: '<p class="ghost">Ghost words</p>',
    element: 'p.ghost "Ghost words"',
    value: /^[12]\.\d\d:1$/,
  },
  {
    name: "a dark label on a dark bar",
    check: "contrast",
    css: ".lost { fill: #333; font-size: 14px; }",
    body: svg(
      '<rect class="bar" width="200" height="60"></rect><text class="lost" x="20" y="35">Lost</text>',
    ),
    element: 'text.lost "Lost"',
    value: /^1\.\d\d:1$/,
  },
  {
    name: "a gap of 240 px",
    check: "dead-space",
    phone: true,
    css: ".gap { height: 240px; }",
    body: '<div class="gap"></div><p>After the gap.</p>',
    element: "div.gap",
    value: /^2\d\d px blank from \d+ px$/,
  },
  {
    name: "an empty foot of a long page",
    check: "dead-space",
    phone: true,
    css: ".foot { padding-bottom: 600px; }",
    body: '<div class="foot">The foot</div>',
    element: 'div.foot "The foot"',
    value: /^6\d\d px blank from \d+ px$/,
  },
  {
    name: "a label with an ellipsis",
    check: "clipped",
    css: ".cut { width: 90px; overflow: hidden; white-space: nowrap; text-overflow: ellipsis; }",
    body: '<p class="cut">A label that does not fit</p>',
    element: 'p.cut "A label that does not fit"',
    value: /at the right$/,
  },
  {
    name: "a box that cuts its second line",
    check: "clipped",
    css: ".low { width: 200px; height: 30px; overflow: hidden; }",
    body: '<div class="low"><span class="in">Two lines of words in a box for one line</span></div>',
    element: 'span.in "Two lines of words in a box for one line"',
    value: /at the bottom$/,
  },
  {
    name: "SVG text past the edge of its drawing",
    check: "clipped",
    css: ".edge { fill: currentColor; font-size: 14px; }",
    body: svg('<text class="edge" x="290" y="30">Past the edge</text>'),
    element: 'text.edge "Past the edge"',
    value: /at the right$/,
  },
  {
    name: "SVG text outside a drawing that shows its overflow",
    check: "clipped",
    css: ".edge { fill: currentColor; font-size: 14px; } .open { overflow: visible; }",
    body: svg('<text class="edge" x="-10" y="30">Out</text>', 'class="open"'),
    element: 'text.edge "Out"',
    value: /^cut \d+(\.\d)? px at the left$/,
  },
  {
    name: "a font family that no face declares",
    check: "fonts",
    css: '.serif { font-family: "Planted Serif", serif; }',
    body: '<p class="serif">Set in a serif</p>',
    fonts: ["Planted Serif"],
    element: 'p.serif "Set in a serif"',
    value: /^Planted Serif did not load$/,
  },
  {
    name: "a console error",
    check: "console",
    body: '<script>console.error("planted message")</script>',
    element: "html",
    value: /^planted message$/,
  },
  {
    name: "a script that throws",
    check: "console",
    body: '<script>throw new Error("planted throw")</script>',
    element: "html",
    value: /planted throw$/,
  },
  {
    name: "an image that the policy refuses",
    check: "csp",
    body: '<img class="remote" alt="Remote" src="https://outside.invalid/a.png">',
    element: 'img.remote "Remote"',
    value: /^img-src refused https:\/\/outside\.invalid\/a\.png$/,
  },
  {
    name: "a library file that does not exist",
    check: "network",
    body: `<script class="missing" src="${LIB}missing.js"></script>`,
    element: "script.missing",
    value: /_lib\/missing\.js$/,
  },
];
