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

/** The clean page with more style and more content, or with other content. */
export function page({
  css = "",
  body = "",
  base = BODY,
  meta = '<meta name="viewport" content="width=device-width, initial-scale=1">',
} = {}) {
  return `<!doctype html><html lang="en"><head><meta charset="utf-8">${meta}
<title>Page check fixture</title><style>${CSS}${css}</style></head>
<body>${base}${body}</body></html>`;
}

const svg = (inner, attributes = "") =>
  `<svg viewBox="0 0 320 60" width="320" height="60" ${attributes}>${inner}</svg>`;

const white = "background: #fff; padding: 8px;";
const gapOf = (height) => ({
  css: `.stripe { width: 50%; height: 500px; background: #808080; } .gap { height: ${height}px; }`,
  base: '<div class="stripe"></div><div class="gap"></div><div class="stripe"></div>',
});
const fold = (css, body) => ({
  css: `body { margin: 8px; padding: 0; display: flex; flex-direction: column; min-height: 100vh; } ${css}`,
  base: body,
});

/** A box that is too narrow for its text, and breaks it anywhere. */
const narrow = (width, body) => ({
  css: `.narrow { width: ${width}px; overflow-wrap: anywhere; }`,
  body,
});

/**
 * Good pages. Each one passes in the four states. `lines` marks a page whose
 * element `.narrow` must have its text on more than one line.
 */
export const PASSING = [
  {
    name: "a page of 30,000 px",
    css: "body { margin: 0; padding: 0; } .long { height: 30000px; background: linear-gradient(#fff, #888); }",
    base: '<div class="long"></div>',
    body: "",
  },
  {
    name: "light text on a dark translucent layer",
    css: ".veil { background: rgb(0 0 0 / 0.85); color: #fff; }",
    body: '<p class="veil">Veiled words</p>',
  },
  {
    name: "white text on a bar at opacity 0.85",
    css: ".blue { fill: #1d4ed8; opacity: 0.85; } .on { fill: #fff; font-size: 14px; }",
    body: svg(
      '<rect class="blue" width="200" height="60"></rect><text class="on" x="20" y="35">On a bar</text>',
    ),
  },
  {
    name: "dark HTML text on a pale shape in both themes",
    css: ".pale { fill: #eee; } .node { color: #111; }",
    body: svg(
      '<rect class="pale" width="200" height="60"></rect><foreignObject width="200" height="60"><div class="node">A node</div></foreignObject>',
    ),
  },
  {
    name: "a disabled button at half opacity",
    css: ".off { opacity: 0.4; }",
    body: '<button class="off" type="button" disabled>Not now</button><button class="off" type="button" aria-disabled="true"><span>Not yet</span></button>',
  },
  {
    name: "a skip link left of the page",
    css: ".skip { position: absolute; left: -9999px; }",
    body: '<a class="skip" href="#detail">Skip to the end</a>',
  },
  {
    name: "a skip link above the page",
    css: ".skip { position: absolute; top: -60px; }",
    body: '<a class="skip" href="#detail">Skip</a>',
  },
  {
    name: "closed drawers on two sides",
    css: ".drawer { position: fixed; top: 0; bottom: 0; width: 280px; } .left { left: 0; transform: translateX(-100%); } .right { right: 0; transform: translateX(100%); }",
    body: '<div class="drawer left"><a href="#one">Menu</a></div><div class="drawer right"><a href="#two">Help</a></div>',
  },
  {
    name: "a block that fades in",
    css: "@keyframes show { from { opacity: 0; } } .show { animation: show 600ms both; }",
    body: '<p class="show">Here now</p>',
  },
  {
    name: "a block that grows from half its size",
    css: "@keyframes grow { from { scale: 0.5; } } .grow { animation: grow 600ms both; }",
    body: '<p class="grow">Full size</p>',
  },
  {
    name: "a block that moves without an end",
    css: "@keyframes beat { to { opacity: 0.1; } } .beat { animation: beat 200ms infinite alternate; }",
    body: '<p class="beat">Still going</p>',
  },
  {
    name: "a 24 px icon button with a hit area of 44 px",
    css: ".icon { position: relative; min-width: 0; min-height: 0; width: 24px; height: 24px; margin: 20px; padding: 0; border: 0; } .icon::after { content: ''; position: absolute; inset: -10px; }",
    body: '<button class="icon" type="button" aria-label="Close"></button>',
  },
  {
    name: "a row of icon buttons whose hit areas touch",
    css: ".icons { display: flex; width: 300px; overflow-x: auto; } .icon { position: relative; flex: none; min-width: 0; min-height: 0; width: 24px; height: 24px; margin: 10px; padding: 0; border: 0; } .icon::after { content: ''; position: absolute; inset: -10px; }",
    body: `<div class="icons">${'<button class="icon" type="button" aria-label="Star"></button>'.repeat(12)}</div>`,
  },
  {
    name: "a card whose link covers it",
    css: ".card { position: relative; padding: 16px; } .card a::before { content: ''; position: absolute; inset: 0; }",
    body: '<div class="card"><a href="#one">Open it</a><p>More of the card.</p></div>',
  },
  {
    name: "a footer at the foot of the window",
    ...fold(
      ".foot { margin-top: auto; }",
      '<p>Words</p><p class="foot">Foot</p>',
    ),
  },
  {
    name: "a message in the middle of the window",
    ...fold(".centre { margin: auto; }", '<p class="centre">Nothing yet</p>'),
  },
  {
    name: "a short text in a window with the default margins",
    ...fold("", "<p>Words</p>"),
  },
  {
    name: "a faint separator between two links",
    css: ".dot { color: light-dark(#ccc, #444); }",
    body: '<nav><a class="tab" href="#one">One</a><span class="dot">\u00b7</span><a class="tab" href="#two">Two</a></nav>',
  },
  {
    name: "gradient text",
    css: ".rainbow { background: linear-gradient(90deg, #06c, #c06); background-clip: text; color: transparent; }",
    body: '<h2 class="rainbow">Bright <em>words</em></h2>',
  },
  {
    name: "drawing text of 8 px at double zoom",
    css: ".twice { zoom: 2; } .mark { fill: currentColor; font-size: 8px; }",
    body: '<div class="twice"><svg width="100" height="30"><text class="mark" x="5" y="15">Mark</text></svg></div>',
  },
  {
    name: "words that fit a box that zoom and a transform make larger",
    css: ".twice { zoom: 2; } .large { width: 150px; transform: scale(1.5); transform-origin: 0 0; } .box { overflow: hidden; width: 90px; font-size: 14px; }",
    body: '<div class="twice"><p class="box">Words that fit</p></div><div class="large"><p class="box">Words that fit</p></div><p>After it.</p><p>The end.</p>',
  },
  {
    name: "a button of 44 px",
    css: ".square { min-width: 0; min-height: 0; width: 44px; height: 44px; padding: 0; }",
    body: '<button class="square" type="button">Go</button>',
  },
  {
    name: "text of 14 px",
    css: ".size { font-size: 14px; }",
    body: '<p class="size">Sized words</p>',
  },
  {
    name: "an input with text of 16 px",
    css: "input.size { font-size: 16px; }",
    body: '<label>Code <input class="size" type="text"></label>',
  },
  {
    name: "text at 4.54:1",
    css: `.grey { ${white} color: #767676; }`,
    body: '<p class="grey">Grey words</p>',
  },
  {
    name: "text of 24 px at 3.03:1",
    css: `.grey { ${white} color: #949494; font-size: 24px; }`,
    body: '<p class="grey">Grey words</p>',
  },
  {
    name: "bold text of 18.66 px at 3.03:1",
    css: `.grey { ${white} color: #949494; font: 700 18.66px sans-serif; }`,
    body: '<p class="grey">Grey words</p>',
  },
  { name: "a blank band of 211 px", ...gapOf(211) },
  {
    name: "a word of 21 characters that breaks",
    lines: true,
    ...narrow(80, '<p class="narrow">incomprehensibilities</p>'),
  },
  {
    name: "a long URL that breaks",
    lines: true,
    ...narrow(
      120,
      '<p class="narrow">https://example.com/reports/weekly?from=20261201</p>',
    ),
  },
  {
    name: "a word that breaks at a soft hyphen",
    lines: true,
    ...narrow(80, '<p class="narrow">compre\u00adhension</p>'),
  },
  {
    name: "a word that breaks at a wbr element",
    lines: true,
    ...narrow(80, '<p class="narrow">compre<wbr>hension</p>'),
  },
  {
    name: "a word that breaks after its hyphen",
    lines: true,
    ...narrow(60, '<p class="narrow">well-known</p>'),
  },
  {
    name: "a path that breaks after a slash",
    lines: true,
    // Chromium breaks a path at any sign. The wide W does not fit in line one.
    ...narrow(68, '<p class="narrow">reports/Weekly</p>'),
  },
  {
    name: "a date that breaks where its author put a place for it",
    lines: true,
    ...narrow(60, '<p class="narrow">2026-\u200b12-\u200b25</p>'),
  },
  {
    name: "Japanese text that breaks between two signs",
    lines: true,
    // Narrow, because a browser without a Japanese font draws slim boxes.
    ...narrow(
      20,
      '<p class="narrow">\u4eca\u65e5\u306f\u6674\u308c\u3067\u3059</p>',
    ),
  },
  {
    name: "a paragraph that wraps between its words",
    lines: true,
    ...narrow(
      358,
      '<p class="narrow">On Monday 18,402 people read the well-known report, which was 4.5% more than in the week before it.</p>',
    ),
  },
  {
    name: "a first letter that is three lines high",
    lines: true,
    css: ".narrow { width: 160px; } .narrow::first-letter { float: left; font-size: 60px; line-height: 1; }",
    body: '<p class="narrow">Nine changes landed in the week before the last one.</p>',
  },
  {
    name: "a number in a code box that scrolls",
    css: ".code { width: 60px; overflow-x: auto; }",
    body: '<pre class="code"><code>1,234,567,890</code></pre>',
  },
  {
    name: "drawing text with a place for each character",
    css: ".steps { fill: currentColor; font-size: 14px; }",
    body: svg('<text class="steps" x="10 20 30" y="15 32 50">402</text>'),
  },
  {
    name: "a broken number in a box for a screen reader",
    body: '<p class="reader" style="overflow-wrap: anywhere">18,402</p>',
  },
  {
    name: "a broken word left of the page",
    lines: true,
    css: ".narrow { position: absolute; left: -9999px; width: 40px; overflow-wrap: anywhere; }",
    body: '<p class="narrow">comprehension</p>',
  },
];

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
    name: "a box that is half outside on the left",
    check: "overflow",
    css: ".half { position: absolute; left: -50px; width: 100px; height: 20px; }",
    body: '<div class="half"></div>',
    element: "div.half",
    value: /^from -50 to 50 px$/,
  },
  {
    name: "a box right of the window that makes the page scroll",
    check: "overflow",
    css: ".far { position: absolute; left: 1500px; width: 100px; height: 20px; }",
    body: '<div class="far"></div>',
    element: "div.far",
    value: /^from 1500 to 1600 px$/,
  },
  {
    name: "HTML text of 13.9 px",
    check: "type-floor",
    css: ".size { font-size: 13.9px; }",
    body: '<p class="size">Sized words</p>',
    element: 'p.size "Sized words"',
    value: /^13\.9 px$/,
  },
  {
    name: "16 px text at half zoom",
    check: "type-floor",
    css: ".zoomed { zoom: 0.5; }",
    body: '<p class="zoomed">Zoomed words</p>',
    element: 'p.zoomed "Zoomed words"',
    value: /^8 px$/,
  },
  {
    name: "drawing text of 20 px at half zoom",
    check: "type-floor",
    css: ".zoomed { zoom: 0.5; } .mark { fill: currentColor; font-size: 20px; }",
    body: `<div class="zoomed">${svg('<text class="mark" x="10" y="30">Mark</text>')}</div>`,
    element: 'text.mark "Mark"',
    value: /^10 px$/,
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
    name: "a tick label of 11.9 px",
    check: "type-floor",
    css: ".tick.low { font-size: 11.9px; }",
    body: svg('<text class="tick low" x="10" y="30">Tue</text>'),
    element: 'text.tick.low "Tue"',
    value: /^11\.9 px$/,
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
    name: "a button of 43 px",
    check: "touch",
    phone: true,
    css: ".square { min-width: 0; min-height: 0; width: 43px; height: 43px; padding: 0; }",
    body: '<button class="square" type="button">Go</button>',
    element: 'button.square "Go"',
    value: /^43 by 43 px$/,
  },
  {
    name: "a 24 px icon button",
    check: "touch",
    phone: true,
    css: ".icon { min-width: 0; min-height: 0; width: 24px; height: 24px; margin: 20px; padding: 0; border: 0; }",
    body: '<button class="icon" type="button" aria-label="Close"></button>',
    element: 'button.icon "Close"',
    value: /^24 by 24 px$/,
  },
  {
    name: "a 24 px icon button with a hit area of 30 px",
    check: "touch",
    phone: true,
    css: ".icon { position: relative; min-width: 0; min-height: 0; width: 24px; height: 24px; margin: 20px; padding: 0; border: 0; } .icon::after { content: ''; position: absolute; inset: -3px; }",
    body: '<button class="icon" type="button" aria-label="Close"></button>',
    element: 'button.icon "Close"',
    value: /^24 by 24 px$/,
  },
  {
    name: "an icon button whose hit area a neighbour covers",
    check: "touch",
    phone: true,
    css: ".icon { position: relative; min-width: 0; min-height: 0; width: 24px; height: 24px; margin: 20px; padding: 0; border: 0; } .icon::after { content: ''; position: absolute; inset: -10px; } .over { position: relative; z-index: 1; width: 60px; height: 40px; margin-top: -30px; }",
    body: '<div><button class="icon" type="button" aria-label="Close"></button></div><div class="over"></div>',
    element: 'button.icon "Close"',
    value: /^24 by 24 px$/,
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
    name: "an input with text of 15.9 px",
    check: "input-size",
    css: "input.code { font-size: 15.9px; }",
    body: '<label>Code <input class="code" type="text" aria-label="Code"></label>',
    element: 'input.code "Code"',
    value: /^15\.9 px$/,
  },
  {
    name: "text at 4.48:1",
    check: "contrast",
    css: `.grey { ${white} color: #777; }`,
    body: '<p class="grey">Grey words</p>',
    element: 'p.grey "Grey words"',
    value: /^4\.48:1$/,
  },
  {
    name: "text of 24 px at 2.92:1",
    check: "contrast",
    css: `.grey { ${white} color: #979797; font-size: 24px; }`,
    body: '<p class="grey">Grey words</p>',
    element: 'p.grey "Grey words"',
    value: /^2\.9\d:1$/,
  },
  {
    name: "text of 23.9 px at 3.03:1",
    check: "contrast",
    css: `.grey { ${white} color: #949494; font-size: 23.9px; }`,
    body: '<p class="grey">Grey words</p>',
    element: 'p.grey "Grey words"',
    value: /^3\.03:1$/,
  },
  {
    name: "bold text of 18.6 px at 3.03:1",
    check: "contrast",
    css: `.grey { ${white} color: #949494; font: 700 18.6px sans-serif; }`,
    body: '<p class="grey">Grey words</p>',
    element: 'p.grey "Grey words"',
    value: /^3\.03:1$/,
  },
  {
    name: "pale text in a text area",
    check: "contrast",
    css: ".note { min-height: 60px; font: inherit; background: #fff; color: #bbb; }",
    body: '<textarea class="note">Pale words</textarea>',
    element: 'textarea.note "Pale words"',
    value: /^1\.\d\d:1$/,
  },
  {
    name: "transparent text on no gradient",
    check: "contrast",
    css: ".gone { color: transparent; }",
    body: '<p class="gone">Lost words</p>',
    element: 'p.gone "Lost words"',
    value: /^1\.00:1$/,
  },
  {
    name: "a dark label on a dark translucent bar",
    check: "contrast",
    css: ".thin { fill: #000; fill-opacity: 0.85; } .lost { fill: #111; font-size: 14px; }",
    body: `<div style="background: #fff">${svg(
      '<rect class="thin" width="200" height="60"></rect><text class="lost" x="20" y="35">Lost</text>',
    )}</div>`,
    element: 'text.lost "Lost"',
    value: /^1\.\d\d:1$/,
  },
  {
    name: "a white label on a bar that its group makes faint",
    check: "contrast",
    css: ".blue { fill: #1d4ed8; } .group { opacity: 0.3; } .on { fill: #fff; font-size: 14px; }",
    body: `<div style="background: #fff">${svg(
      '<g class="group"><rect class="blue" width="200" height="60"></rect></g><text class="on" x="20" y="35">On a bar</text>',
    )}</div>`,
    element: 'text.on "On a bar"',
    value: /^1\.\d\d:1$/,
  },
  {
    name: "dark HTML text on a dark shape",
    check: "contrast",
    css: ".dark { fill: #111; } .node { color: #111; }",
    body: svg(
      '<rect class="dark" width="200" height="60"></rect><foreignObject width="200" height="60"><div class="node">A node</div></foreignObject>',
    ),
    element: 'div.node "A node"',
    value: /^1\.00:1$/,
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
    name: "a blank band of 212 px",
    check: "dead-space",
    phone: true,
    ...gapOf(212),
    element: "div.gap",
    value: /^212 px blank from 516 px$/,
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
    name: "a number that breaks after a digit",
    check: "broken-word",
    css: ".value { width: 60px; margin: 0; font-size: 28px; overflow-wrap: anywhere; }",
    body: '<dl><dt>Reads</dt><dd class="value">18,402</dd></dl>',
    element: 'dd.value "18,402"',
    value: /^18,402$/,
  },
  {
    name: "a number that breaks beside its separator",
    check: "broken-word",
    ...narrow(10, '<p class="narrow">1,2</p>'),
    element: 'p.narrow "1,2"',
    value: /^1,2$/,
  },
  {
    name: "a number that breaks at a narrow space",
    check: "broken-word",
    ...narrow(24, '<p class="narrow">12\u202f34</p>'),
    element: 'p.narrow "12 34"',
    value: /^12\u202f34$/,
  },
  {
    name: "a number that breaks beside its signs",
    check: "broken-word",
    ...narrow(12, '<p class="narrow">\u22124%</p>'),
    element: 'p.narrow "\u22124%"',
    value: /^\u22124%$/,
  },
  {
    name: "a number of 27 characters that breaks",
    check: "broken-word",
    ...narrow(120, '<p class="narrow">123,456,789,012,345,678,901</p>'),
    element: 'p.narrow "123,456,789,012,345,678,901"',
    value: /^123,456,789,012,345,678,901$/,
  },
  {
    name: "a date that breaks after a hyphen",
    check: "broken-word",
    ...narrow(60, '<p class="narrow">2026-12-25</p>'),
    element: 'p.narrow "2026-12-25"',
    value: /^2026-12-25$/,
  },
  {
    name: "a part of a whole that breaks after its slash",
    check: "broken-word",
    ...narrow(24, '<p class="narrow">22/30</p>'),
    element: 'p.narrow "22/30"',
    value: /^22\/30$/,
  },
  {
    name: "a word of 20 characters that breaks",
    check: "broken-word",
    ...narrow(80, '<p class="narrow">incomprehensibilitie</p>'),
    element: 'p.narrow "incomprehensibilitie"',
    value: /^incomprehensibilitie$/,
  },
  {
    name: "a broken word in vertical text",
    check: "broken-word",
    css: ".narrow { writing-mode: vertical-rl; height: 60px; overflow-wrap: anywhere; }",
    body: '<p class="narrow">comprehension</p>',
    element: 'p.narrow "comprehension"',
    value: /^comprehension$/,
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
  {
    name: "a peer connection",
    check: "network",
    body: `<script>
      const peer = new RTCPeerConnection({ iceServers: [{ urls: "stun:127.0.0.1:9" }] });
      peer.createDataChannel("x").onopen = () => {};
      peer.addEventListener("icecandidate", () => {});
      (async () => peer.setLocalDescription(await peer.createOffer()))();
      peer.createOffer().then((offer) => peer.setLocalDescription(offer)).catch(() => {});
    </script>`,
    element: "html",
    value: /^WebRTC peer connection$/,
  },
  {
    name: "a script that opens a window",
    check: "popup",
    body: '<script>open("about:blank")</script>',
    element: "html",
    value: /^a new window$/,
  },
  {
    name: "a page of 30,001 px",
    check: "page-height",
    css: "body { margin: 0; padding: 0; } .long { height: 30001px; }",
    base: '<div class="long"></div>',
    body: "",
    element: "html",
    value: /^30001 px$/,
  },
];
