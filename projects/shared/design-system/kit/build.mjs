// Joins src/ and the generated tokens into kit.css and kit.js.
// Usage: node build.mjs <output folder>
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const read = (path) => readFileSync(new URL(path, import.meta.url), "utf8");

/** The generated token block. It goes into the kit byte for byte. */
export const TOKENS = "../tokens/survey/house.css";

/** Each file of `src/`, in the order of the built files. */
export const SOURCES = {
  pieces: [
    "roles.css",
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
    // Last: paper changes the look of each piece before it.
    "print.css",
  ],
  // kit.js makes the global. Each other file registers its piece with it.
  script: ["kit.js"],
};

const layer = (name, css) => `@layer ${name} {\n${css}}\n`;
const joined = (folder) =>
  SOURCES[folder].map((file) => read(`src/${folder}/${file}`)).join("\n");

/** Returns the text of the two built files. */
export function build() {
  return {
    "kit.css": [
      "@layer tokens, pieces, grammar;\n",
      layer("tokens", read(TOKENS)),
      layer("pieces", joined("pieces")),
      layer("grammar", joined("grammar")),
    ].join("\n"),
    // Each file gets a scope of its own, so `Kit` is the only global.
    "kit.js": SOURCES.script
      .map(
        (file) =>
          `(() => {\n"use strict";\n${read(`src/script/${file}`)}})();\n`,
      )
      .join("\n"),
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
