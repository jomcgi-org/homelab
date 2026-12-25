import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import { format } from "prettier";
import { cssOf, fill, NAMES, problemsIn } from "../blocks.mjs";
import { build, SOURCES, TOKENS } from "../build.mjs";

const read = (path) =>
  readFileSync(new URL(`../${path}`, import.meta.url), "utf8");
const FILE = "test/block/page.css";
const page = read(FILE);
const FIXTURE = ["base", "state", "button", "spec", "callout"];
const others = NAMES.filter((name) => name !== "base");
const plain = (css) => css.replace(/\/\*[\s\S]*?\*\//g, "");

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
    ["rows"],
    ["table-bars"],
    ["toggle"],
    ["actionbar"],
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

test("a block has each rule of its files, in the order of the kit", () => {
  const squeeze = (css) => plain(css).replace(/\s+/g, "");
  const layers = (css) => squeeze(css).split(/@layer(?=\w+\{)/);
  const [, , pieces, grammar] = layers(cssOf(NAMES));
  const [, , kitPieces, kitGrammar] = layers(build()["kit.css"]);
  const fonts = squeeze(read("src/pieces/fonts.css"));
  assert.equal(pieces, kitPieces.replace(fonts, ""));
  // The chart forms and print.css have no piece of their name.
  const alone = SOURCES.grammar.filter(
    (file) => file !== "tokens.css" && !SOURCES.pieces.includes(file),
  );
  assert.ok(alone.includes("print.css"));
  assert.equal(
    grammar,
    alone.reduce(
      (css, file) => css.replace(squeeze(read(`src/grammar/${file}`)), ""),
      kitGrammar,
    ),
  );
});

test("without base, only page and hero lose a rule: the look of h1 to h3", () => {
  const lost = (name) => cssOf(["base", name]).length - cssOf([name]).length;
  assert.deepEqual(
    others.filter((name) => lost(name) !== lost("state")),
    // The action bar takes the properties of page.
    ["page", "hero", "actionbar"],
  );
});

test("the formatter does not change a block", async () => {
  for (const names of [[], ["button"], FIXTURE, NAMES, others]) {
    const css = cssOf(names);
    assert.equal(await format(css, { parser: "css" }), css, `${names}`);
  }
});
