// Runs solve, gates and emit again in a temporary folder and compares the
// result with tokens/, byte for byte. Exit code 1 on any difference, on a
// missing file and on a file that no tool writes.
//   node tools/drift.mjs [tokens folder]
import { spawnSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";

const here = path.dirname(fileURLToPath(import.meta.url));
const seed = path.join(here, "../seed.json");
const [checkedIn = path.join(here, "../tokens")] = process.argv.slice(2);

// statSync follows links, because Bazel can link a test input.
const filesIn = (root) =>
  fs
    .readdirSync(root, { recursive: true })
    .filter((file) => fs.statSync(path.join(root, file)).isFile())
    .sort();

const fresh = fs.mkdtempSync(
  path.join(process.env.TEST_TMPDIR ?? os.tmpdir(), "design-tokens-"),
);
try {
  // solve.mjs counts the revision up from the file that it replaces.
  const tokens = path.join(fresh, "tokens.json");
  fs.writeFileSync(
    tokens,
    fs.readFileSync(path.join(checkedIn, "tokens.json")),
  );
  for (const [tool, ...args] of [
    ["solve.mjs", seed, tokens],
    ["gates.mjs", tokens],
    ["emit.mjs", tokens],
  ]) {
    const run = spawnSync(process.execPath, [path.join(here, tool), ...args], {
      encoding: "utf8",
    });
    if (run.status !== 0)
      throw new Error(
        `${tool} failed\n${run.error ?? ""}${run.stdout}${run.stderr}`,
      );
  }

  const want = filesIn(fresh);
  const have = filesIn(checkedIn);
  const problems = [
    ...want
      .filter((file) => !have.includes(file))
      .map((file) => `missing: ${file}`),
    ...have
      .filter((file) => !want.includes(file))
      .map((file) => `no tool writes this file: ${file}`),
    ...want
      .filter((file) => have.includes(file))
      .filter(
        (file) =>
          !fs
            .readFileSync(path.join(fresh, file))
            .equals(fs.readFileSync(path.join(checkedIn, file))),
      )
      .map((file) => `stale: ${file}`),
  ];
  for (const problem of problems) console.error(problem);
  if (problems.length) {
    console.error(
      "Run solve.mjs, gates.mjs and emit.mjs, then commit tokens/. See README.md.",
    );
    process.exitCode = 1;
  } else {
    console.log(`${want.length} generated files match a fresh run`);
  }
} finally {
  fs.rmSync(fresh, { recursive: true, force: true });
}
