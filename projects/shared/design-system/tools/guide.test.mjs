// The guide agrees with the tokens, and guide.mjs reports each planted fault.
//   node --test tools/guide.test.mjs
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

const here = path.dirname(fileURLToPath(import.meta.url));
const guide = fs.readFileSync(
  path.join(here, "../../../../docs/visuals.md"),
  "utf8",
);
const { survey } = JSON.parse(
  fs.readFileSync(path.join(here, "../tokens/tokens.json"), "utf8"),
).directions;
const PLANTED = "#123456";

function run(...args) {
  const { status, stdout, stderr } = spawnSync(
    process.execPath,
    [path.join(here, "guide.mjs"), ...args],
    { encoding: "utf8" },
  );
  return { status, stdout, stderr };
}

function runOn(t, text) {
  const folder = fs.mkdtempSync(
    path.join(process.env.TEST_TMPDIR ?? os.tmpdir(), "guide-"),
  );
  t.after(() => fs.rmSync(folder, { recursive: true }));
  const copy = path.join(folder, "visuals.md");
  fs.writeFileSync(copy, text);
  return run(copy);
}

// Runs the check on a copy of the guide. Each fault is the start of one row
// and a function that gives the new row, or nothing to remove it. A difference
// that the guide has without the fault fails the first test only.
function plant(t, faults) {
  const lines = guide.split("\n");
  for (const [start, change] of faults) {
    const at = lines.flatMap((line, i) => (line.startsWith(start) ? [i] : []));
    assert.equal(at.length, 1, `one row starts with ${start}`);
    const row = change(lines[at[0]]);
    assert.notEqual(row, lines[at[0]], `the fault changes ${start}`);
    lines.splice(at[0], 1, ...(row === undefined ? [] : [row]));
  }
  const { status, stderr } = runOn(t, lines.join("\n"));
  t.diagnostic(stderr);
  assert.equal(status, 1);
  const unplanted = run().stderr.split("\n");
  return stderr
    .trim()
    .split("\n")
    .slice(0, -1)
    .filter((line) => !unplanted.includes(line));
}

const remove = () => undefined;
// Replaces the value at `index` of the row: light is 0 in the house table.
const recolour = (index) => (row) => {
  let i = 0;
  return row.replace(/#[0-9a-f]{6}/g, (hex) => (i++ === index ? PLANTED : hex));
};

test("the guide agrees with the tokens", () => {
  const { status, stdout, stderr } = run();
  assert.equal(status, 0, stderr);
  assert.match(stdout, /agrees/);
});

test("a wrong value, a wrong figure and a missing row of the house table", (t) => {
  let stated;
  const found = plant(t, [
    ["| Band ", recolour(0)],
    [
      "| Primary ink ",
      (row) =>
        row.replace(/\(([\d.]+):1\)/, (_, figure) => {
          stated = figure;
          return `(${(Number(figure) + 0.1).toFixed(1)}:1)`;
        }),
    ],
    ["| Bad ", remove],
  ]);
  assert.deepEqual(found, [
    `House layer | Band (header strip, code, zebra row) (band) | light | guide: ${PLANTED} | tokens: ${survey.light.band}`,
    `House layer | Primary ink (ink) | light | guide: ${(Number(stated) + 0.1).toFixed(1)}:1 | tokens: ${stated}:1`,
    `House layer | bad | light / dark | guide: no row | tokens: ${survey.light.bad} / ${survey.dark.bad}`,
  ]);
});

test("a wrong value and a missing row of the colourway table", (t) => {
  const { peach, russet } = survey.colourways;
  const hues = (roles) =>
    [roles.focal, roles.comparison, roles.third].join(" ");
  const found = plant(t, [
    ["| Peach ", recolour(3)],
    ["| Russet ", remove],
  ]);
  assert.deepEqual(found, [
    `Colourways | Peach (comparison) | dark | guide: ${PLANTED} | tokens: ${peach.dark.comparison}`,
    `Colourways | russet | light / dark | guide: no row | tokens: ${hues(russet.light)} / ${hues(russet.dark)}`,
  ]);
});

test("a cell that the check cannot read, and a role that no token has", (t) => {
  const found = plant(t, [
    ["| Good ", (row) => row.replace("`#", "`")],
    ["| Warning ", (row) => row.replace("`warn`", "`warning`")],
  ]);
  assert.deepEqual(
    found.map((line) => line.split(" | ").slice(0, 3).join(" | ")),
    [
      "House layer | Good (good) | light",
      "House layer | Warning (warning) | light",
      "House layer | Warning (warning) | dark",
      "House layer | warn | light / dark",
    ],
  );
});

test("a guide without the house table", (t) => {
  const { status, stderr } = runOn(t, "# Visual Storytelling Guide\n");
  assert.equal(status, 1);
  assert.match(stderr, /House layer: the guide has no table/);
});
