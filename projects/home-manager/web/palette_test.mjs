// Fails when the copy of the Survey roles differs from the token source.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";

const source = "projects/shared/design-system/tokens/survey/roles.css";
const copy = "projects/home-manager/web/src/roles.generated.css";
const read = (path) =>
  readFileSync(new URL(`../../../${path}`, import.meta.url));

test("roles.generated.css is an exact copy of the Survey roles", () => {
  assert.ok(
    read(copy).equals(read(source)),
    `${copy} is stale. From the repository root, run: cp ${source} ${copy}`,
  );
});
