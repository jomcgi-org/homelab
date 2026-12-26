// Writes named pieces of the kit into a marked block of a CSS file, and named
// scripts of the kit into a marked JS file. Finds each one that differs from the
// sources: README.md, "Blocks".
// Usage: node blocks.mjs --write [file]...
//        node blocks.mjs --check [file]...
// With no file it takes each tracked CSS or JS file that has a marker.
import { execFileSync } from "node:child_process";
import { existsSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { basename, dirname, extname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { scoped, SOURCES, TOKENS } from "./build.mjs";

const COMMAND = "node projects/shared/design-system/kit/blocks.mjs --write";
const BEGIN = /^\/\* kit-block:begin((?: [a-z][a-z0-9-]*)*) \*\/$/;
const END = "/* kit-block:end */";
/** The word of a marker that is no piece: the marks are files, for a page whose
 * policy refuses a `data:` image. */
const MARK_FILES = "mark-files";
/** The first line of a file with scripts of the kit. */
const SCRIPT = /^\/\* kit-script:((?: [a-z][a-z0-9-]*)+) \*\/$/;

const read = (path) => readFileSync(new URL(path, import.meta.url), "utf8");

const nameOf = (file) => basename(file, extname(file));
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

/** The names that the marker of a script can have. `kit` is in each file. */
export const SCRIPTS = SOURCES.script
  .map(nameOf)
  .filter((name) => name !== "kit");

/** The scripts that do nothing without another one: `chart` draws each form and
 * sends the drawings that `scrub` answers, and `motion` runs each draw. */
const SCRIPT_NEEDS = {
  ...Object.fromEntries(
    SCRIPTS.filter((name) => name.startsWith("chart-")).map((name) => [
      name,
      ["chart"],
    ]),
  ),
  plotted: ["motion"],
  scrub: ["chart"],
};

/** Reads a mark. `--mark-size` is a size and no image. */
const READS_MARK = /var\(--mark-(?!size\))/;
/** A line that declares a mark: its start, its name and its drawing. */
const MARK = /^( *--mark-([\w-]+): )url\("data:image\/svg\+xml,([^"]*)"\);\n/gm;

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
      `no piece ${unknown.join(", ")}. The names are: ${NAMES.join(", ")}. A marker can also have the word ${MARK_FILES}`,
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

/** The CSS with only the marks that it reads, each one as the address of a file
 * beside it, and the text of each file by its name. */
function withFiles(css) {
  const read = new Set(
    [...css.matchAll(/var\(--mark-([\w-]+)/g)].map(([, name]) => name),
  );
  const marks = new Map();
  const text = css.replace(MARK, (_, start, name, drawing) => {
    if (!read.has(name)) return "";
    const file = `mark-${name}.svg`;
    marks.set(file, `${decodeURIComponent(drawing)}\n`);
    return `${start}url("${file}");\n`;
  });
  return { css: text, marks };
}

/**
 * The text with each block written again, and the names and bytes of each.
 * `marks` has the text of each mark file, by its name. It is undefined when no
 * block has its marks in files.
 */
export function fill(text) {
  const out = [];
  const blocks = [];
  let marks;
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
      css = cssOf(names.filter((name) => name !== MARK_FILES));
    } catch (error) {
      fail(error.message);
    }
    if (names.includes(MARK_FILES)) {
      const own = withFiles(css);
      css = own.css;
      marks = new Map([...(marks ?? []), ...own.marks]);
    }
    blocks.push({ names, bytes: Buffer.byteLength(css) });
    out.push(css.trimEnd());
  }
  if (open) throw new Error("the last block has no end");
  if (!blocks.length) throw new Error("no block");
  return { text: out.join("\n"), blocks, marks };
}

/** The named scripts, each with what it needs, in the order of the kit. */
function scriptOf(names) {
  const unknown = names.filter((name) => !SCRIPTS.includes(name));
  if (unknown.length)
    throw new Error(
      `no script ${unknown.join(", ")}. The names are: ${SCRIPTS.join(", ")}`,
    );
  const wanted = new Set([
    "kit",
    ...names.flatMap((name) => [name, ...(SCRIPT_NEEDS[name] ?? [])]),
  ]);
  // Each script keeps the text of kit.js, so the formatter must leave it.
  return SOURCES.script
    .filter((file) => wanted.has(nameOf(file)))
    .map((file) => `// prettier-ignore\n${scoped(file)}`)
    .join("\n");
}

/** The text of a file with scripts, written again after its marker. */
export function fillScript(text) {
  const [first] = text.split("\n", 1);
  const marker = SCRIPT.exec(first);
  if (!marker)
    throw new Error("line 1: not a marker. Write /* kit-script: <names> */");
  const names = marker[1].trim().split(" ");
  const script = scriptOf(names);
  return {
    text: `${first}\n${script}`,
    blocks: [{ names, bytes: Buffer.byteLength(script) }],
  };
}

const isScript = (file) => extname(file) === ".js";
const filledOf = (file, text) =>
  isScript(file) ? fillScript(text) : fill(text);

/** One line for each fault of a file with a marker, and of the marks beside it. */
export function problemsIn(file, text) {
  let filled;
  try {
    filled = filledOf(file, text);
  } catch (error) {
    return [`${file}: ${error.message}`];
  }
  const repair = `Run: ${COMMAND} ${file}`;
  const problems = [];
  if (filled.text !== text)
    problems.push(
      `${isScript(file) ? "the script" : "a block"} is stale. ${repair}`,
    );
  if (filled.marks) {
    const beside = dirname(file);
    for (const [name, svg] of filled.marks) {
      const path = join(beside, name);
      if (!existsSync(path))
        problems.push(
          `no ${name} beside it. ${repair}. A kit_block_test has the file in marks`,
        );
      else if (readFileSync(path, "utf8") !== svg)
        problems.push(`${name} is stale. ${repair}`);
    }
    for (const name of readdirSync(beside).sort())
      if (/^mark-.*\.svg$/.test(name) && !filled.marks.has(name))
        problems.push(`no block reads ${name}. Run: rm ${join(beside, name)}`);
  }
  return problems.map((problem) => `${file}: ${problem}`);
}

/** Writes the kit into a file again, and the marks beside it. Returns the new
 * text of the file. */
function write(file, text) {
  let filled;
  try {
    filled = filledOf(file, text);
  } catch {
    // A file with a wrong marker stays as it is, and its problem prints.
    return text;
  }
  const files = [...(filled.marks ?? [])].map(([name, svg]) => [
    join(dirname(file), name),
    svg,
  ]);
  for (const [path, own] of [[file, filled.text], ...files]) {
    if (existsSync(path) && readFileSync(path, "utf8") === own) continue;
    writeFileSync(path, own);
    console.log(`wrote ${path}`);
  }
  return filled.text;
}

function trackedFiles() {
  const root = fileURLToPath(new URL("../../../../", import.meta.url));
  return execFileSync(
    "git",
    ["grep", "-lE", "kit-(block:begin|script:)", "--", "*.css", "*.js"],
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
    if (mode === "--write") text = write(file, text);
    const problems = problemsIn(file, text);
    if (problems.length) {
      console.error(problems.join("\n"));
      status = 1;
      continue;
    }
    for (const { names, bytes } of filledOf(file, text).blocks)
      console.log(`${file}: ${names.join(" ") || "tokens"}: ${bytes} bytes`);
  }
  return status;
}

if (resolve(process.argv[1]) === fileURLToPath(import.meta.url))
  process.exitCode = main(process.argv.slice(2));
