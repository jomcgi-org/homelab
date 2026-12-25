// Fails when the copy of the site palette differs from the token source.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";

const source = "projects/shared/design-system/tokens/survey/astryx-palette.css";
const copy = "projects/factory-landing/web/src/palette.generated.css";
const read = (path) =>
  readFileSync(new URL(`../../../${path}`, import.meta.url));

test("palette.generated.css is an exact copy of the generated palette", () => {
  assert.ok(
    read(copy).equals(read(source)),
    `${copy} is stale. From the repository root, run: cp ${source} ${copy}`,
  );
});
