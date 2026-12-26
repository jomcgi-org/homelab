import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import {
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { after, test } from "node:test";
import { fileURLToPath } from "node:url";
import { format } from "prettier";
import {
  cssOf,
  fill,
  fillScript,
  NAMES,
  problemsIn,
  SCRIPTS,
} from "../blocks.mjs";
import { build, scoped, SOURCES, TOKENS } from "../build.mjs";

const read = (path) =>
  readFileSync(new URL(`../${path}`, import.meta.url), "utf8");
const FILE = "test/block/page.css";
const page = read(FILE);
const FIXTURE = ["base", "state", "button", "spec", "callout"];
const others = NAMES.filter((name) => name !== "base");
const plain = (css) => css.replace(/\/\*[\s\S]*?\*\//g, "");

const out = mkdtempSync(join(process.env.TEST_TMPDIR ?? tmpdir(), "blocks-"));
after(() => rmSync(out, { recursive: true, force: true }));
/**
 * A copy of the reader with a strict policy, which a test can change. It is
 * a copy by content, because a file of a build can be read-only and a copy
 * of the file keeps that mode.
 */
function strictCopy(name) {
  const from = new URL("strict/", import.meta.url);
  const folder = join(out, name);
  mkdirSync(folder);
  for (const entry of readdirSync(from))
    writeFileSync(join(folder, entry), readFileSync(new URL(entry, from)));
  return folder;
}
const COMMAND = "node projects/shared/design-system/kit/blocks.mjs --write";
/** Runs `--write` as a person does. */
const write = (file) =>
  execFileSync(
    process.execPath,
    [fileURLToPath(new URL("../blocks.mjs", import.meta.url)), "--write", file],
    { encoding: "utf8" },
  );

const change = (from, to) => {
  assert.ok(page.includes(from), from);
  return page.replace(from, to);
};
const faultOf = (text) => {
  const problems = problemsIn(FILE, text);
  assert.equal(problems.length, 1);
  return problems[0];
};

test("the block of the fixture equals a fresh build", () => {
  assert.deepEqual(problemsIn(FILE, page), []);
  assert.deepEqual(
    fill(page).blocks.map(({ names }) => names),
    [FIXTURE],
  );
});

test("a changed byte in a block is a problem that names the command", () => {
  const stale = `${FILE}: a block is stale. Run: node projects/shared/design-system/kit/blocks.mjs --write ${FILE}`;
  for (const [from, to] of [
    ["--ink: light-dark(#14181f", "--ink: light-dark(#14181e"],
    ["  .btn {", "  .btn  {"],
    [" 11%, var(--ground)", " 12%, var(--ground)"],
    ["/* kit-block:end */", "\n/* kit-block:end */"],
  ]) {
    const text = change(from, to);
    assert.equal(faultOf(text), stale);
    assert.equal(fill(text).text, page);
  }
  // The rules of the reader are its own.
  assert.deepEqual(problemsIn(FILE, change("760px;", "700px;")), []);
});

test("a wrong marker is a problem", () => {
  const [begin, end] = [
    "/* kit-block:begin base state button spec callout */",
    "/* kit-block:end */",
  ];
  assert.match(faultOf(change(end, "")), /: the last block has no end$/);
  assert.match(faultOf(change(begin, "")), /an end without a begin$/);
  assert.match(faultOf(change(end, begin)), /a begin before the end$/);
  assert.match(faultOf(change(begin, begin.replace(" b", "  b"))), /marker/);
  assert.match(faultOf(change(end, end.replace(" */", "*/"))), /marker/);
  assert.match(faultOf("a {}\n"), /: no block$/);
});

test("an unknown name fails with the names, and no block has the fonts", () => {
  for (const name of ["buton", "fonts", "print"])
    assert.throws(
      () => cssOf(["base", name]),
      new RegExp(
        `^Error: no piece ${name}\\. The names are: base, page, .*rows`,
      ),
    );
});

test("a block with no name has the token file, and nothing else", () => {
  const { text, blocks } = fill("/* kit-block:begin */\n/* kit-block:end */\n");
  assert.deepEqual(blocks[0].names, []);
  assert.ok(text.includes(`@layer tokens {\n${read(TOKENS)}}\n`));
  assert.doesNotMatch(text, /@layer (?!tokens \{)/);
});

test("each name alone defines what it reads, and loads no file", () => {
  assert.ok(NAMES.length > 20);
  for (const names of [FIXTURE, ...NAMES.map((name) => [name])]) {
    const css = plain(cssOf(names));
    const set = new Set(css.match(/--[\w-]+(?=\s*:)/g));
    // A var() with a comma has a fallback.
    const read = [...css.matchAll(/var\(\s*(--[\w-]+)\s*\)/g)].map((m) => m[1]);
    assert.ok(read.length);
    assert.deepEqual(
      [...new Set(read)].filter((name) => !set.has(name)),
      [],
      `${names}`,
    );
    assert.doesNotMatch(css, /@font-face|@import|url\((?!"data:)/, `${names}`);
  }
});

test("a block has the marks of the kit only when a piece reads a mark", () => {
  const marks = read("src/grammar/tokens.css").match(/^ *--mark-.*url\(.*;$/gm);
  assert.equal(marks.length, 10);
  const heldBy = (names) =>
    cssOf(names)
      .split("\n")
      .filter((line) => marks.includes(line.slice(2)));
  const readers = [
    ["state"],
    ["stats"],
    ["part"],
    // These three read a mark of their own, and actionbar reads that of toggle.
    // The two pieces after rows read the mark of rows.
    ["rows"],
    ["row-link"],
    ["sheet"],
    ["table-bars"],
    ["toggle"],
    ["actionbar"],
    // The cross of a held answer.
    ["units"],
  ];
  // All of them, in the order of the kit.
  for (const names of [FIXTURE, ...readers])
    assert.deepEqual(
      heldBy(names),
      marks.map((line) => `  ${line}`),
      `${names}`,
    );
  // A page whose policy allows no image can hold each other block.
  const plainOnes = NAMES.filter((name) => !readers.flat().includes(name));
  assert.ok(plainOnes.length > 10);
  for (const names of [
    [],
    ["base", "button", "callout"],
    ["base", "button", "callout", "spec"],
    ...plainOnes.map((name) => [name]),
  ]) {
    const css = cssOf(names);
    assert.doesNotMatch(css, /url\(|http:/, `${names}`);
    assert.equal(css.includes("--mark-size: 14px;"), names.length > 0);
  }
});

/** The block of the names with `mark-files`, and its mark files. */
const inFiles = (names) => {
  const marker = `/* kit-block:begin ${[...names, "mark-files"].join(" ")} */`;
  return fill(`${marker}\n/* kit-block:end */\n`);
};

test("with mark-files a block declares the marks that it reads, and no other", () => {
  const drawings = new Map(
    [
      ...cssOf(NAMES).matchAll(/--mark-([\w-]+): url\("data:[^,]*,(.*)"\);/g),
    ].map(([, name, drawing]) => [name, decodeURIComponent(drawing)]),
  );
  assert.equal(drawings.size, 14);
  const states =
    "queued running review merging merged shipped blocked failed stopped";
  for (const [names, read] of [
    ["state", states],
    ["base rows spec", "chevron"],
    ["state rows", `${states} chevron`],
    // These two read a mark through another custom property.
    ["part", "queued blocked"],
    ["table-bars", "sort sorted"],
    ["stats", "pillar"],
    ["actionbar", "check"],
    ["units", "failed chevron"],
    ["base button callout", ""],
  ]) {
    const { text, marks } = inFiles(names.split(" "));
    const files = read.split(" ").filter(Boolean);
    assert.deepEqual(
      [...marks],
      files.map((name) => [`mark-${name}.svg`, `${drawings.get(name)}\n`]),
      names,
    );
    assert.deepEqual(
      [...text.matchAll(/--mark-([\w-]+): url\("(.*)"\);/g)].map((m) => m[2]),
      files.map((name) => `mark-${name}.svg`),
      names,
    );
  }
  assert.deepEqual([...inFiles([]).marks], []);
});

test("mark-files changes the marks of a block, and nothing else", async () => {
  const bare = (css) => css.replace(/^ *--mark-[\w-]+: url\(.*\n/gm, "");
  for (const names of [FIXTURE, NAMES, ...NAMES.map((name) => [name])]) {
    const [, css] = inFiles(names).text.split(/ mark-files \*\/\n/);
    assert.doesNotMatch(css, /data:|http:/, `${names}`);
    assert.equal(
      bare(css),
      `${bare(cssOf(names))}/* kit-block:end */\n`,
      `${names}`,
    );
  }
  const { text } = inFiles(NAMES);
  assert.equal(await format(text, { parser: "css" }), text);
  // Without the word a block has no file.
  assert.equal(fill(page).marks, undefined);
  assert.throws(() => cssOf(["mark-file"]), /also have the word mark-files$/);
});

test("a mark file that is absent, stale or not read is a problem", () => {
  const folder = strictCopy("marks");
  const file = join(folder, "page.css");
  const css = readFileSync(file, "utf8");
  const mark = join(folder, "mark-chevron.svg");
  const drawing = readFileSync(mark, "utf8");
  const files = readdirSync(folder);
  assert.match(drawing, /^<svg [^\n]*<\/svg>\n$/);
  assert.deepEqual(problemsIn(file, css), []);

  rmSync(mark);
  assert.deepEqual(problemsIn(file, css), [
    `${file}: no mark-chevron.svg beside it. Run: ${COMMAND} ${file}. A kit_block_test has the file in marks`,
  ]);
  assert.match(write(file), /^wrote .*mark-chevron\.svg\n.* bytes\n$/);
  assert.equal(readFileSync(mark, "utf8"), drawing);

  writeFileSync(mark, drawing.trim());
  assert.deepEqual(problemsIn(file, css), [
    `${file}: mark-chevron.svg is stale. Run: ${COMMAND} ${file}`,
  ]);
  write(file);
  assert.deepEqual(problemsIn(file, css), []);

  // The command does not remove a file: it can be one of the page.
  const other = join(folder, "mark-other.svg");
  writeFileSync(other, drawing);
  assert.deepEqual(problemsIn(file, css), [
    `${file}: no block reads mark-other.svg. Run: rm ${other}`,
  ]);
  rmSync(other);

  // The style and its marks come back together.
  writeFileSync(file, css.replace("  .row {", "  .row  {"));
  rmSync(mark);
  write(file);
  assert.equal(readFileSync(file, "utf8"), css);
  assert.deepEqual(readdirSync(folder), files);
});

test("a block has each rule of its files, in the order of the kit", () => {
  const squeeze = (css) => plain(css).replace(/\s+/g, "");
  const layers = (css) => squeeze(css).split(/@layer(?=\w+\{)/);
  const [, , pieces, grammar] = layers(cssOf(NAMES));
  const [, , kitPieces, kitGrammar] = layers(build()["kit.css"]);
  const fonts = squeeze(read("src/pieces/fonts.css"));
  assert.equal(pieces, kitPieces.replace(fonts, ""));
  // print.css is the one file with no name.
  assert.deepEqual(
    SOURCES.grammar.filter((file) => !NAMES.includes(file.slice(0, -4))),
    ["tokens.css", "print.css"],
  );
  assert.equal(
    grammar,
    kitGrammar.replace(squeeze(read("src/grammar/print.css")), ""),
  );
});

test("a chart form is a name that brings the chart and its own rules", () => {
  const forms = NAMES.filter((name) => name.startsWith("chart-"));
  assert.ok(forms.length >= 3);
  const squeeze = (css) => plain(css).replace(/\s+/g, "");
  const chart = squeeze(cssOf(["chart"]));
  for (const name of forms) {
    const own = squeeze(read(`src/grammar/${name}.css`));
    const form = squeeze(cssOf([name]));
    assert.ok(own);
    assert.equal(form.replace(own, ""), chart, name);
    assert.equal(cssOf([name]), cssOf(["chart", name]));
  }
});

test("without base, a block loses the rules of base.css and no other rule", () => {
  const lost = (name) => cssOf(["base", name]).length - cssOf([name]).length;
  assert.ok(lost("state") > 0);
  assert.deepEqual(
    others.filter((name) => lost(name) !== lost("state")),
    [],
  );
});

test("the formatter does not change a block", async () => {
  for (const names of [[], ["button"], FIXTURE, NAMES, others]) {
    const css = cssOf(names);
    assert.equal(await format(css, { parser: "css" }), css, `${names}`);
  }
});

/** The text of a file with these scripts. */
const scriptWith = (names) =>
  fillScript(`/* kit-script: ${names.join(" ")} */\n`).text;
/** The names of the scripts that a text holds, in its order. */
const scriptsIn = (text) =>
  SOURCES.script
    .map((file) => [file.slice(0, -3), text.indexOf(scoped(file))])
    .filter(([, at]) => at >= 0)
    .sort(([, a], [, b]) => a - b)
    .map(([name]) => name);

test("a script file holds the global, the named scripts and what they need", () => {
  for (const [names, held] of [
    [["tabs", "part", "motion"], "kit motion part tabs"],
    [["part"], "kit part"],
    [["plotted"], "kit motion plotted"],
    [["scrub"], "kit chart scrub"],
    [["chart-hbars"], "kit chart-hbars chart"],
    [["tabs", "tabs"], "kit tabs"],
  ])
    assert.equal(scriptsIn(scriptWith(names)).join(" "), held);
  // Each form of a chart needs the chart.
  for (const name of SCRIPTS.filter((name) => name.startsWith("chart-")))
    assert.ok(scriptsIn(scriptWith([name])).includes("chart"), name);

  // With all names the file is kit.js, and only the lines of the tool come in.
  const [, ...lines] = scriptWith(SCRIPTS).split("\n");
  assert.equal(
    lines.filter((line) => line !== "// prettier-ignore").join("\n"),
    build()["kit.js"],
  );
  assert.ok(SCRIPTS.length > 10 && !SCRIPTS.includes("kit"));
});

test("a script file with a wrong marker or an unknown name is a problem", () => {
  const faultOf = (text) => {
    const problems = problemsIn("kit.js", text);
    assert.equal(problems.length, 1);
    return problems[0];
  };
  for (const text of [
    "",
    "/* kit-script: */\n",
    "/* kit-script:part */\n",
    "\n/* kit-script: part */\n",
    " /* kit-script: part */\n",
  ])
    assert.equal(
      faultOf(text),
      "kit.js: line 1: not a marker. Write /* kit-script: <names> */",
    );
  for (const name of ["tab", "kit", "rows"])
    assert.match(
      faultOf(`/* kit-script: part ${name} */\n`),
      new RegExp(
        `^kit\\.js: no script ${name}\\. The names are: actionbar, .*part, .*tabs$`,
      ),
    );
});

test("a stale script file is a problem, and the command writes it again", async () => {
  const file = join(strictCopy("script"), "kit.js");
  const script = readFileSync(file, "utf8");
  assert.deepEqual(scriptsIn(script), ["kit", "motion", "part", "tabs"]);
  assert.deepEqual(problemsIn(file, script), []);
  assert.equal(await format(script, { parser: "babel" }), script);
  for (const stale of [
    script.replace("const WAIT = 400;", "const WAIT = 500;"),
    `${script}\n`,
    script.replace(" tabs */", " */"),
  ]) {
    assert.notEqual(stale, script);
    assert.deepEqual(problemsIn(file, stale), [
      `${file}: the script is stale. Run: ${COMMAND} ${file}`,
    ]);
  }
  writeFileSync(file, `${script.split("\n", 1)[0]}\n`);
  assert.match(
    write(file),
    /^wrote .*kit\.js\n.*: part motion tabs: \d+ bytes/,
  );
  assert.equal(readFileSync(file, "utf8"), script);
});
