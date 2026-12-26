// Writes named pieces of the kit into a marked block of a CSS file, and finds
// a block that differs from the sources: README.md, "Blocks".
// Usage: node blocks.mjs --write [file]...
//        node blocks.mjs --check [file]...
// With no file it takes each tracked CSS file that has the marker.
import { execFileSync } from "node:child_process";
import { readFileSync, writeFileSync } from "node:fs";
import { resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { SOURCES, TOKENS } from "./build.mjs";

const COMMAND = "node projects/shared/design-system/kit/blocks.mjs --write";
const BEGIN = /^\/\* kit-block:begin((?: [a-z][a-z0-9-]*)*) \*\/$/;
const END = "/* kit-block:end */";

const read = (path) => readFileSync(new URL(path, import.meta.url), "utf8");

const nameOf = (file) => file.slice(0, -".css".length);
/** The chart forms with a look of their own. Each one is a file of the grammar,
 * and no piece has its name. */
const FORMS = SOURCES.grammar
  .map(nameOf)
  .filter((name) => name.startsWith("chart-"));

/** The names that a marker can have. A reader of a block loads no font file. */
export const NAMES = [
  ...SOURCES.pieces.map(nameOf).filter((name) => name !== "fonts"),
  ...FORMS,
];

/** The pieces that another piece stands on: they define a custom property that
 * it reads, or they are the chart of a form. */
const NEEDS = {
  actionbar: ["page", "toggle"],
  hero: ["page"],
  ...Object.fromEntries(FORMS.map((name) => [name, ["chart"]])),
  "row-link": ["rows"],
  sheet: ["rows", "steps"],
  units: ["chart", "rows"],
};

/** Reads a mark. `--mark-size` is a size and no image. */
const READS_MARK = /var\(--mark-(?!size\))/;
/** A line that declares a mark. */
const MARK = /^ *--mark-[\w-]+: url\(.*\n/gm;

/** The rules and the declarations of a stylesheet, with no comment. */
function parse(css) {
  const top = [];
  const open = [top];
  let text = "";
  const end = (value) => {
    // A comment between two selectors leaves an empty line.
    const plain = text.trim().replace(/\n\s*\n/g, "\n");
    if (plain) open.at(-1).push(value(plain));
    text = "";
  };
  // A string is one part, because it can hold each mark of the syntax.
  for (const [part] of css
    .replace(/\/\*[\s\S]*?\*\//g, "")
    .matchAll(/"[^"]*"|[^"]/g))
    if (part === "{") {
      const body = [];
      end((head) => ({ head, body }));
      open.push(body);
    } else if (part === "}") {
      end((declaration) => declaration);
      open.pop();
    } else if (part === ";") end((declaration) => declaration);
    else text += part;
  return top;
}

/** The text of the rules, in the form of the formatter, one level deep. */
function print(rules, indent = "  ") {
  // The later lines of a source have the indent of the source.
  const deeper = (text) => indent + text.replaceAll("\n", "\n  ");
  return rules
    .map((rule) =>
      typeof rule === "string"
        ? `${deeper(rule)};\n`
        : `${deeper(rule.head)} {\n${print(rule.body, `${indent}  `)}${indent}}\n`,
    )
    .join("");
}

/** The formatter breaks the list of an `:is()` or a `:where()` in a line over
 * 80 characters. */
const breakLists = (css) =>
  css.replace(
    /^(?=.{81})( *)(.*:(?:is|where)\()(.*)(\).*)$/gm,
    (_, indent, start, list, end) =>
      `${indent}${start}\n${list
        .split(", ")
        .map((selector) => `${indent}    ${selector}`)
        .join(",\n")}\n${indent}  ${end}`,
  );

/**
 * The CSS of the named pieces, with each custom property that they read. No
 * name gives the tokens alone. Without `base` it has the custom properties of
 * base.css and none of its other rules.
 */
export function cssOf(names) {
  const unknown = names.filter((name) => !NAMES.includes(name));
  if (unknown.length)
    throw new Error(
      `no piece ${unknown.join(", ")}. The names are: ${NAMES.join(", ")}`,
    );
  // The token file has its own form, so the formatter must leave it.
  const tokens = `/* prettier-ignore */\n@layer tokens {\n${read(TOKENS)}}\n`;
  if (!names.length) return tokens;
  const wanted = new Set(
    names.flatMap((name) => [name, ...(NEEDS[name] ?? [])]),
  );
  const layer = (folder, always) => {
    const rules = SOURCES[folder]
      .filter((file) => file === always || wanted.has(nameOf(file)))
      .flatMap((file) => {
        const all = parse(read(`src/${folder}/${file}`));
        return file !== "base.css" || wanted.has("base")
          ? all
          : all.filter(({ head }) => head === ":root");
      });
    return `@layer ${folder} {\n${breakLists(print(rules))}}\n`;
  };
  // Each block has the sizes of base.css and of the grammar.
  const css = `${layer("pieces", "base.css")}${layer("grammar", "tokens.css")}`;
  // With no reader, the only marks are those that tokens.css has for the kit.
  const used = READS_MARK.test(css) ? css : css.replace(MARK, "");
  return `@layer tokens, pieces, grammar;\n${tokens}${used}`;
}

/** The text with each block written again, and the names and bytes of each. */
export function fill(text) {
  const out = [];
  const blocks = [];
  let open = false;
  for (const [i, line] of text.split("\n").entries()) {
    const fail = (words) => {
      throw new Error(`line ${i + 1}: ${words}`);
    };
    const begin = BEGIN.exec(line);
    if (line === END) {
      if (!open) fail("an end without a begin");
      open = false;
    } else if (begin && open) fail("a begin before the end");
    else if (!begin && line.includes("kit-block:"))
      fail(`not a marker. Write /* kit-block:begin <names> */ or ${END}`);
    else if (open) continue;
    out.push(line);
    if (!begin) continue;
    open = true;
    const names = begin[1].split(" ").filter(Boolean);
    let css;
    try {
      css = cssOf(names);
    } catch (error) {
      fail(error.message);
    }
    blocks.push({ names, bytes: Buffer.byteLength(css) });
    out.push(css.trimEnd());
  }
  if (open) throw new Error("the last block has no end");
  if (!blocks.length) throw new Error("no block");
  return { text: out.join("\n"), blocks };
}

/** One line for each fault of a file with a block. */
export function problemsIn(file, text) {
  try {
    if (fill(text).text !== text)
      throw new Error(`a block is stale. Run: ${COMMAND} ${file}`);
    return [];
  } catch (error) {
    return [`${file}: ${error.message}`];
  }
}

function trackedFiles() {
  const root = fileURLToPath(new URL("../../../../", import.meta.url));
  return execFileSync(
    "git",
    ["grep", "-lF", "kit-block:begin", "--", "*.css"],
    {
      cwd: root,
      encoding: "utf8",
    },
  )
    .trim()
    .split("\n")
    .map((file) => resolve(root, file));
}

function main([mode, ...named]) {
  if (mode !== "--write" && mode !== "--check") {
    console.error("Usage: node blocks.mjs --write|--check [file]...");
    return 2;
  }
  let status = 0;
  for (const file of named.length ? named : trackedFiles()) {
    let text = readFileSync(file, "utf8");
    if (mode === "--write" && problemsIn(file, text).length)
      try {
        text = fill(text).text;
        writeFileSync(file, text);
        console.log(`wrote ${file}`);
      } catch {
        // A file with a wrong marker stays as it is, and its problem prints.
      }
    const problems = problemsIn(file, text);
    if (problems.length) {
      console.error(problems.join("\n"));
      status = 1;
      continue;
    }
    for (const { names, bytes } of fill(text).blocks)
      console.log(`${file}: ${names.join(" ") || "tokens"}: ${bytes} bytes`);
  }
  return status;
}

if (resolve(process.argv[1]) === fileURLToPath(import.meta.url))
  process.exitCode = main(process.argv.slice(2));
