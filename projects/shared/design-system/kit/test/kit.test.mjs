import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { mkdtempSync, readdirSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { after, test } from "node:test";
import { fileURLToPath } from "node:url";
import vm from "node:vm";
import { build, SOURCES, TOKENS } from "../build.mjs";
import {
  cssFaults,
  KIT_CSS,
  pageFaults,
  scriptFaults,
  STATES,
} from "./rules.mjs";

const url = (path) => new URL(`../${path}`, import.meta.url);
const read = (path) => readFileSync(url(path), "utf8");
const files = (folder) => readdirSync(url(folder)).sort();
const pages = files("pages").map((file) => [file, read(`pages/${file}`)]);
const kit = build();
const css = kit["kit.css"];

const out = mkdtempSync(join(process.env.TEST_TMPDIR ?? tmpdir(), "kit-"));
after(() => rmSync(out, { recursive: true, force: true }));

test("two builds give the same bytes, and so does the Bazel target", () => {
  const folders = ["one", "two"].map((name) => join(out, name));
  for (const folder of folders)
    execFileSync(process.execPath, [fileURLToPath(url("build.mjs")), folder]);
  if (process.env.BUILT_CSS)
    folders.push(dirname(resolve(process.env.BUILT_CSS)));
  for (const folder of folders)
    for (const [name, text] of Object.entries(kit))
      assert.equal(readFileSync(join(folder, name), "utf8"), text, folder);
});

test("the build takes each file of src/ once", () => {
  assert.deepEqual(files("src"), Object.keys(SOURCES).sort());
  for (const [folder, list] of Object.entries(SOURCES))
    assert.deepEqual([...list].sort(), files(`src/${folder}`), folder);
});

test("kit.css has three layers, and the tokens byte for byte", () => {
  assert.ok(css.startsWith("@layer tokens, pieces, grammar;\n"));
  assert.ok(css.includes(`@layer tokens {\n${read(TOKENS)}}\n`));
});

test("a colourway replaces the data hues where its attribute is", () => {
  const [tokens, ...later] = css.split("@layer pieces {");
  assert.equal(later.length, 1);
  const jasper = '[data-colourway="jasper"] {';
  assert.equal(css.split(jasper).length, 2);
  const [before, block] = tokens.split(jasper);
  // Both selectors have one specificity, so the later block wins.
  const focal = (text) => /^ {2}--focal: (.+);$/m.exec(text)[1];
  assert.match(before, /^:root \{$/m);
  assert.notEqual(focal(block.split("}")[0]), focal(before));
  assert.doesNotMatch(css, /data-direction|data-colours/);
});

test("a font loads from the folder of kit.css, and text sizes are in rem", () => {
  const fonts = [...css.matchAll(/src: url\("([^"]*)"\)/g)].map((m) => m[1]);
  assert.equal(fonts.length, 4);
  for (const font of fonts) assert.match(font, /^[\w.-]+\.woff2$/);
  assert.match(css, /html \{[^}]*font-size: 100%;/);
  assert.deepEqual(
    css.match(/(?:font(?:-size)?|--[\w-]+-size): [^;]*\dpx[^;]*;/g),
    ["--mark-size: 14px;"],
  );
});

test("each custom property that the kit reads has a value", () => {
  const text = css.replace(/\/\*[\s\S]*?\*\//g, "");
  const set = new Set(text.match(/--[\w-]+(?=\s*:)/g));
  const used = [...text.matchAll(/var\(\s*(--[\w-]+)/g)].map((m) => m[1]);
  assert.deepEqual(
    [...new Set(used)].filter((name) => !set.has(name)),
    [],
  );
});

test("src/ and pages/ have no colour literal and no inline style", () => {
  for (const folder of ["pieces", "grammar"])
    for (const file of SOURCES[folder])
      assert.deepEqual(cssFaults(read(`src/${folder}/${file}`)), [], file);
  for (const file of SOURCES.script)
    assert.deepEqual(scriptFaults(read(`src/script/${file}`)), [], file);
  assert.ok(pages.length);
  for (const [file, html] of pages)
    assert.deepEqual(pageFaults(html), [], file);
});

test("the rules find each planted fault, and nothing else", () => {
  const one = (faults, pattern) => {
    assert.equal(faults.length, 1, faults.join("\n"));
    assert.match(faults[0], pattern);
  };
  for (const value of [
    "#fff",
    "#11223344",
    "rgb(0 0 0)",
    "hsl(1 2% 3%)",
    "oklch(0.5 0.1 20)",
    "color(srgb 1 0 0)",
    "White",
    "var(--ink, #abc)",
    "1px solid red",
    "url(\"data:image/svg+xml,%3Csvg fill='%23abc'/%3E\")",
    "url(\"data:image/svg+xml,%3Csvg fill='tomato'/%3E\")",
  ])
    one(cssFaults(`.a { &:hover { color: ${value}; } }`), /^colour literal/);
  assert.deepEqual(
    cssFaults(
      `/* red */ .red:hover { color: currentColor; background: transparent;
      white-space: nowrap; border-color: color-mix(in srgb, var(--ink) 9%, var(--red));
      font-family: "Red Hat"; }`,
    ),
    [],
  );

  const page = (body, head = "") =>
    `<link rel="stylesheet" href="${KIT_CSS}">${head}<main>${body}</main>`;
  assert.deepEqual(
    pageFaults(page('<a href="#add">The style is black</a> &#8722;4')),
    [],
  );
  one(pageFaults(page('<p\nstyle="margin: 0">A</p>')), /^a style attribute/);
  one(pageFaults(page("<p style=margin:0>A</p>")), /^a style attribute/);
  one(pageFaults(page("", "<style>p {}</style>")), /^a style block/);
  one(pageFaults(page('<svg fill="red"></svg>')), /^colour literal: red/);
  one(pageFaults(page('<svg fill="#abc"></svg>')), /^colour literal: #abc/);
  one(
    pageFaults(page("", '<link rel="stylesheet" href="other.css">')),
    /^stylesheets/,
  );

  one(scriptFaults('el.className = "a"; el.style.top = 0;'), /sets a style/);
  one(scriptFaults('el.setAttribute("style", x)'), /sets a style/);
  one(scriptFaults('draw("#a1b2c3")'), /^colour literal/);
  one(scriptFaults('draw("tomato")'), /^colour literal/);
});

test("each of the seven states has its own mark", () => {
  const marks = Object.keys(STATES).map((state) => {
    const name = new RegExp(
      `\\.state\\[data-state="${state}"\\] \\{\\s*--mark: var\\((--mark-\\w+)\\)`,
    ).exec(css)?.[1];
    return new RegExp(`${name}: (url\\(.*\\));`).exec(css)?.[1];
  });
  assert.ok(marks.every(Boolean), marks.join("\n"));
  assert.equal(new Set(marks).size, 7);
  const rules = [...css.matchAll(/\.state\[data-state="(\w+)"\] \{([^}]*)\}/g)];
  assert.deepEqual(
    rules.map(([, state]) => state),
    Object.keys(STATES),
  );
  assert.deepEqual(
    rules.filter(([, , body]) => body.includes("--tone")).map(([, s]) => s),
    ["blocked", "failed"],
  );
});

test("a page uses the classes of the kit and the words of the states", () => {
  const classes = new Set(
    [
      ...css
        .replace(/url\(.*?\)|\/\*[\s\S]*?\*\//g, "")
        .matchAll(/\.([a-z][\w-]*)/g),
    ].map((m) => m[1]),
  );
  for (const [file, html] of pages) {
    const used = [...html.matchAll(/\sclass="([^"]*)"/g)]
      .flatMap((match) => match[1].split(/\s+/))
      .filter((name) => !classes.has(name));
    assert.deepEqual([...new Set(used)], [], file);
    for (const [tag, state, word] of html.matchAll(
      /<span class="state"(?: data-state="(\w+)")?>([^<]*)/g,
    ))
      assert.equal(word.trim(), STATES[state], tag);
  }
});

/** Runs kit.js in a document of its own. */
function runKit(readyState) {
  const calls = {};
  const context = vm.createContext({
    document: {
      readyState,
      addEventListener: (type, listener) => {
        calls[type] = listener;
      },
      querySelectorAll: (selector) => [`${selector} 1`, `${selector} 2`],
    },
  });
  const before = Object.getOwnPropertyNames(context);
  vm.runInContext(kit["kit.js"], context);
  const added = Object.getOwnPropertyNames(context).filter(
    (name) => !before.includes(name),
  );
  const seen = [];
  context.Kit.piece(".table", (element) => seen.push(element));
  return { context, added, calls, seen };
}

test("kit.js makes one global", () => {
  const { context, added } = runKit("complete");
  assert.deepEqual(added, ["Kit"]);
  assert.equal(vm.runInContext("typeof ready", context), "undefined");
});

test("a piece sets up each of its elements when the page is parsed", async () => {
  const all = [".table 1", ".table 2"];
  const loading = runKit("loading");
  await new Promise(setImmediate);
  assert.deepEqual(loading.seen, [], "the page is not parsed");
  loading.calls.DOMContentLoaded();
  await new Promise(setImmediate);
  assert.deepEqual(loading.seen, all);

  // The event does not come again for a script that a host adds later.
  for (const state of ["interactive", "complete"]) {
    const { calls, seen } = runKit(state);
    await new Promise(setImmediate);
    assert.deepEqual(seen, all, state);
    assert.deepEqual(calls, {}, state);
  }
});
