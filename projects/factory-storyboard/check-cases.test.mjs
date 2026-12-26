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
