// public_schema.py must give the verdict of the reader of the pages. This test
// holds the reader to check_cases.json, and public_schema_test.py holds the
// check of the publisher to the same file.
import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import test from "node:test";
import { validate } from "./schema/validate.ts";

const cases = JSON.parse(
  await readFile(new URL("check_cases.json", import.meta.url), "utf8"),
);

/** Each pattern of the schema file, wherever its rule stands. */
function* patterns(rule) {
  if (rule === null || typeof rule !== "object") return;
  if (typeof rule.pattern === "string") yield rule.pattern;
  for (const child of Object.values(rule)) yield* patterns(child);
}

test("the reader can compile each pattern of the schema", async () => {
  const schema = JSON.parse(
    await readFile(
      new URL("schema/v1/snapshot.schema.json", import.meta.url),
      "utf8",
    ),
  );
  const found = [...patterns(schema)];
  assert.ok(found.length > 0);
  for (const pattern of found)
    assert.doesNotThrow(() => new RegExp(pattern, "u"), pattern);
});

function fits({ kind, json }) {
  let value;
  try {
    value = JSON.parse(json);
  } catch {
    return false;
  }
  return validate(kind, value);
}

for (const item of cases) {
  test(`the reader and ${item.name}`, () => {
    assert.equal(fits(item), item.fits);
  });
}

test("the experiment ledger is a separate, closed document", async () => {
  const doc = JSON.parse(
    await readFile(
      new URL("fixtures/experiments.json", import.meta.url),
      "utf8",
    ),
  );
  assert.ok(validate("experiments", doc));
  assert.ok(!validate("manifest", doc));
  assert.ok(!validate("story", doc));
  assert.deepEqual(
    new Set(doc.runs.map((run) => run.outcome)),
    new Set([
      "pr_merged",
      "pr_closed",
      "pr_open",
      "no_pr",
      "baseline_failed",
      "stopped",
    ]),
  );
  const run = doc.runs[0];
  run.bestMetrics[run.metric] = "wrong";
  assert.ok(!validate("experiments", doc));
  run.bestMetrics[run.metric] = 100;
  run.trials[0].patch = "private";
  assert.ok(!validate("experiments", doc));
});
