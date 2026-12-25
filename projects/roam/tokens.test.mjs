import assert from "node:assert/strict";
import test from "node:test";
import { guidanceFiles, problemsIn, readGuidance } from "./tokens.mjs";

const files = guidanceFiles();
const skill = "skills/multiplayer-widget.md";
const change = (file, from, to) => {
  const text = readGuidance(file);
  assert.ok(text.includes(from), `${file} has ${from}`);
  return text.replace(from, to);
};

test("the guidance and the proof widget carry the tokens of the token source", () => {
  for (const file of [
    "roam-agents.md",
    skill,
    "prompts/widget.md",
    "fixtures/r0-survey-widget.html",
  ])
    assert.ok(files.includes(file), `${file} is checked`);
  assert.deepEqual(
    files.flatMap((file) => problemsIn(file, readGuidance(file))),
    [],
  );
});

test("a block that differs is reported", () => {
  for (const [file, from, to] of [
    ["roam-agents.md", "| `--focal` |", "| `--accent` |"],
    [skill, "  --focal: light-dark(", "  --focal: light-dark( "],
    [skill, "| `--overprint` |", "| `--print` |"],
    ["fixtures/r0-survey-widget.html", '"Source Sans 3"', '"Inter"'],
  ])
    assert.deepEqual(problemsIn(file, change(file, from, to)), [
      `${file}: a block is stale. Run: node projects/roam/tokens.mjs --write`,
    ]);
});

test("a colour outside a block is reported with its line", () => {
  for (const colour of ["#f85d2e", "#FFF", "#0d142080", "rgb(0 0 0)", "oklch("])
    assert.deepEqual(problemsIn("prompts/x.md", `a\nuse ${colour} here`), [
      "prompts/x.md:2: a colour outside a marked block",
    ]);
  assert.deepEqual(
    problemsIn("prompts/x.md", "# Title\n#headline &#123; var(--focal)"),
    [],
  );
});

test("a block that is absent or not closed is reported", () => {
  assert.deepEqual(problemsIn(skill, "# No tokens"), [
    `${skill}: no block roam-widget.css`,
    `${skill}: no block roam-colourways.md`,
  ]);
  assert.deepEqual(
    problemsIn(skill, "/* design-tokens:begin roam-widget.css */"),
    [`${skill}: the last block has no end`],
  );
});
