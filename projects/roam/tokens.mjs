// Keeps the Survey tokens that Roam gives to agents and widgets equal to the
// files that projects/shared/design-system generates.
//   node projects/roam/tokens.mjs --write   writes each marked block again
// tokens.test.mjs fails when a block differs, or when a file types a colour.
//
// A marked block is the text between two comments, in Markdown or in CSS:
//   <!-- design-tokens:begin roam-widget.md -->
//   <!-- design-tokens:end -->
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const here = path.dirname(fileURLToPath(import.meta.url));
const source = path.join(here, "../shared/design-system/tokens/survey");

// The blocks that a file must hold.
const BLOCKS = {
  "roam-agents.md": ["roam-widget.md", "roam-widget.css"],
  "skills/multiplayer-widget.md": ["roam-widget.css", "roam-colourways.md"],
  "fixtures/r0-survey-widget.html": ["roam-widget.css"],
};
const BEGIN =
  /^(\s*)(?:<!--|\/\*) design-tokens:begin ([a-z-]+\.(?:css|md)) (?:-->|\*\/)$/;
const END = /^\s*(?:<!--|\/\*) design-tokens:end (?:-->|\*\/)$/;
const COLOUR =
  /(?<![\w&])#(?:[0-9a-f]{3,4}|[0-9a-f]{6}|[0-9a-f]{8})\b|\b(?:rgb|hsl)a?\(|\b(?:hwb|(?:ok)?lab|(?:ok)?lch|color)\(/i;

// Each file that gives guidance or a widget to a person or an agent.
export const guidanceFiles = () =>
  [
    "roam-agents.md",
    ...["skills", "prompts", "fixtures"].flatMap((folder) =>
      fs
        .readdirSync(path.join(here, folder), { recursive: true })
        .map((file) => path.join(folder, file)),
    ),
  ].filter((file) => fs.statSync(path.join(here, file)).isFile());

export const readGuidance = (file) =>
  fs.readFileSync(path.join(here, file), "utf8");

// The text with each marked block taken from the token source, the names of
// the blocks, and the numbers of the lines outside them that type a colour.
export function fill(text) {
  const out = [];
  const blocks = [];
  const colours = [];
  let open = false;
  text.split("\n").forEach((line, i) => {
    const begin = line.match(BEGIN);
    if (END.test(line)) {
      if (!open) throw new Error(`line ${i + 1}: an end without a begin`);
      open = false;
    } else if (open) {
      if (begin) throw new Error(`line ${i + 1}: a begin before the end`);
      return;
    } else if (COLOUR.test(line)) colours.push(i + 1);
    out.push(line);
    if (!begin) return;
    const [, indent, name] = begin;
    open = true;
    blocks.push(name);
    const block = fs.readFileSync(path.join(source, name), "utf8").trimEnd();
    out.push(...block.split("\n").map((row) => (row ? indent + row : row)));
  });
  if (open) throw new Error("the last block has no end");
  return { text: out.join("\n"), blocks, colours };
}

export function problemsIn(file, text) {
  let filled;
  try {
    filled = fill(text);
  } catch (error) {
    return [`${file}: ${error.message}`];
  }
  return [
    ...(BLOCKS[file] ?? [])
      .filter((name) => !filled.blocks.includes(name))
      .map((name) => `${file}: no block ${name}`),
    ...(filled.text === text
      ? []
      : [
          `${file}: a block is stale. Run: node projects/roam/tokens.mjs --write`,
        ]),
    ...filled.colours.map(
      (line) => `${file}:${line}: a colour outside a marked block`,
    ),
  ];
}

if (process.argv[2] === "--write")
  for (const file of guidanceFiles()) {
    const before = readGuidance(file);
    const { text } = fill(before);
    if (text === before) continue;
    fs.writeFileSync(path.join(here, file), text);
    console.log(`wrote ${file}`);
  }
