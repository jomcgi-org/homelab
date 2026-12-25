import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { mkdtempSync, readdirSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { after, test } from "node:test";
import { fileURLToPath } from "node:url";
import vm from "node:vm";
import { build, inOrder, SOURCES, TOKENS } from "../build.mjs";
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
const pages = files("pages")
  .filter((file) => file.endsWith(".html"))
  .map((file) => [file, read(`pages/${file}`)]);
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
  const all = readdirSync(url("src"), { recursive: true, withFileTypes: true })
    .filter((entry) => !entry.isDirectory())
    .map((entry) => join(entry.parentPath, entry.name));
  assert.ok(all.length);
  for (const file of all) {
    const text = readFileSync(file, "utf8");
    const built = kit[file.endsWith(".js") ? "kit.js" : "kit.css"];
    assert.equal(built.split(text).length, 2, file);
  }
});

test("a new file joins in name order, and kit.js and print.css keep their place", () => {
  assert.deepEqual(inOrder(["z", "last", "b", "a"], ["b"], ["last"]), [
    "b",
    "a",
    "z",
    "last",
  ]);
  assert.throws(() => inOrder(["a"], ["a", "gone"]), /absent files: gone/);
  assert.equal(SOURCES.script[0], "kit.js");
  assert.equal(SOURCES.grammar.at(-1), "print.css");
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
  const sizes = [...css.matchAll(/[\s;{]font(?:-size)?:([^;}]*)/g)].map(
    (match) => match[1],
  );
  const names = sizes.flatMap((size) => size.match(/--[\w-]+/g) ?? []);
  assert.ok(names.includes("--read-size"));
  for (const name of new Set(names))
    for (const [, value] of css.matchAll(
      new RegExp(`${name}\\s*:([^;}]*)`, "g"),
    ))
      sizes.push(value);
  assert.deepEqual(
    sizes.filter((size) => /\dpx/.test(size)),
    [],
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
  // plotted.js turns Arrive off with one sheet, and nothing else sets a style.
  const known = {
    "plotted.js": ["the script sets a style: adoptedStyleSheets"],
  };
  for (const file of SOURCES.script)
    assert.deepEqual(
      scriptFaults(read(`src/script/${file}`)),
      known[file] ?? [],
      file,
    );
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

  const cell = (attributes, length) =>
    page(
      `<table><tr><td${attributes}><b>${"a".repeat(length)}</b></td></tr></table>`,
    );
  one(
    pageFaults(cell("", 61)),
    /^a td of 61 characters without the class prose/,
  );
  one(pageFaults(cell(' class="num"', 61)), /^a td of 61 characters/);
  assert.deepEqual(pageFaults(cell("", 60)), []);
  assert.deepEqual(pageFaults(cell(' class="wide prose"', 61)), []);

  one(scriptFaults('el.className = "a"; el.style.top = 0;'), /sets a style/);
  one(scriptFaults('el.setAttribute("style", x)'), /sets a style/);
  one(scriptFaults('draw("#a1b2c3")'), /^colour literal/);
  one(scriptFaults('draw("tomato")'), /^colour literal/);
});

test("each of the nine states has its own mark", () => {
  const marks = Object.keys(STATES).map((state) => {
    const name = new RegExp(
      `\\.state\\[data-state="${state}"\\] \\{\\s*--mark: var\\((--mark-\\w+)\\)`,
    ).exec(css)?.[1];
    return new RegExp(`${name}: (url\\(.*\\));`).exec(css)?.[1];
  });
  assert.ok(marks.every(Boolean), marks.join("\n"));
  assert.equal(new Set(marks).size, 9);
  const rules = [...css.matchAll(/\.state\[data-state="(\w+)"\] \{([^}]*)\}/g)];
  assert.deepEqual(
    rules.map(([, state]) => state),
    Object.keys(STATES),
  );
  assert.deepEqual(
    rules.flatMap(([, state, body]) =>
      [...body.matchAll(/--tone: ([^;]*);/g)].map(([, tone]) => [state, tone]),
    ),
    [
      ["blocked", "var(--warn)"],
      ["failed", "var(--bad)"],
      ["stopped", "var(--ink2)"],
    ],
  );
});

test("a page uses the classes of the kit and the words of the states", () => {
  const { classes, states, steps } = JSON.parse(kit["kit-words.json"]);
  assert.deepEqual(states, Object.keys(STATES).sort());
  assert.deepEqual(steps, ["done", "next", "now"]);
  // A file name in a comment or a mask is no class.
  assert.ok(!classes.includes("css") && !classes.includes("woff2"));
  for (const [file, html] of pages) {
    const used = [...html.matchAll(/\sclass="([^"]*)"/g)]
      .flatMap((match) => match[1].split(/\s+/))
      .filter((name) => !classes.includes(name));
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
      // No element for the pieces of the kit, so only this test sets one up.
      querySelectorAll: (selector) => (selector === ".own" ? ["1", "2"] : []),
    },
  });
  const before = Object.getOwnPropertyNames(context);
  vm.runInContext(kit["kit.js"], context);
  const added = Object.getOwnPropertyNames(context).filter(
    (name) => !before.includes(name),
  );
  const seen = [];
  context.Kit.piece(".own", (element) => seen.push(element));
  return { context, added, calls, seen };
}

test("kit.js makes one global", () => {
  const { context, added } = runKit("complete");
  assert.deepEqual(added, ["Kit"]);
  assert.equal(vm.runInContext("typeof ready", context), "undefined");
});

test("a piece sets up each of its elements when the page is parsed", async () => {
  const all = ["1", "2"];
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
