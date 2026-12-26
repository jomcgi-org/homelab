// Joins src/ and the generated tokens into kit.css and kit.js, and lists the
// classes and the states of kit.css in kit-words.json.
// Usage: node build.mjs <output folder>
import { mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { extname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const read = (path) => readFileSync(new URL(path, import.meta.url), "utf8");

/** The generated token block. It goes into the kit byte for byte. */
export const TOKENS = "../tokens/survey/roles.css";

/** The files that need a place in the order. Each other file needs no line. */
const FIRST = {
  pieces: [
    "fonts.css",
    "base.css",
    "page.css",
    "hero.css",
    "stats.css",
    "spec.css",
    "callout.css",
    "state.css",
    "table.css",
    "foot.css",
    "button.css",
  ],
  grammar: [
    "tokens.css",
    "page.css",
    "hero.css",
    "stats.css",
    "callout.css",
    "table.css",
    "foot.css",
  ],
  // kit.js makes the global. Each other file registers its piece with it.
  script: ["kit.js"],
};
// Paper changes the look of each piece before it.
const LAST = { grammar: ["print.css"] };

/** `first`, then each other file in name order, then `last`. */
export function inOrder(files, first, last = []) {
  const listed = [...first, ...last];
  const absent = listed.filter((file) => !files.includes(file));
  if (absent.length)
    throw new Error(`build.mjs lists absent files: ${absent.join(", ")}`);
  const rest = files.filter((file) => !listed.includes(file)).sort();
  return [...first, ...rest, ...last];
}

/** The style files or the scripts of each folder, in the order of the build. */
export const SOURCES = Object.fromEntries(
  Object.entries(FIRST).map(([folder, first]) => {
    const type = folder === "script" ? ".js" : ".css";
    const files = readdirSync(new URL(`src/${folder}`, import.meta.url));
    return [
      folder,
      inOrder(
        files.filter((file) => extname(file) === type),
        first,
        LAST[folder],
      ),
    ];
  }),
);

const layer = (name, css) => `@layer ${name} {\n${css}}\n`;
const joined = (folder) =>
  SOURCES[folder].map((file) => read(`src/${folder}/${file}`)).join("\n");

/** The classes that a page can use, and the `data-state` values of a state and of a step. */
function wordsOf(css) {
  // A comment and a mask can hold a dot before a letter, such as "libs.bzl".
  const rules = css.replace(/\/\*[\s\S]*?\*\/|url\(".*?"\)/g, "");
  const all = (pattern) =>
    [...new Set([...rules.matchAll(pattern)].map((match) => match[1]))].sort();
  return {
    classes: all(/\.([a-z][\w-]*)/g),
    states: all(/\.state\[data-state="([\w-]+)"\]/g),
    steps: all(/\.steps > li\[data-state="([\w-]+)"\]/g),
  };
}

/** The text of a script in a scope of its own, so `Kit` is the only global. */
export const scoped = (file) =>
  `(() => {\n"use strict";\n${read(`src/script/${file}`)}})();\n`;

/** Returns the text of each built file. */
export function build() {
  const css = [
    "@layer tokens, pieces, grammar;\n",
    layer("tokens", read(TOKENS)),
    layer("pieces", joined("pieces")),
    layer("grammar", joined("grammar")),
  ].join("\n");
  return {
    "kit.css": css,
    "kit-words.json": `${JSON.stringify(wordsOf(css), null, 2)}\n`,
    "kit.js": SOURCES.script.map(scoped).join("\n"),
  };
}

if (resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  const out = process.argv[2];
  if (!out) {
    console.error("Usage: node build.mjs <output folder>");
    process.exit(2);
  }
  mkdirSync(out, { recursive: true });
  for (const [name, text] of Object.entries(build()))
    writeFileSync(join(out, name), text);
}
