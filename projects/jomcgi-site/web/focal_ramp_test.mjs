// Fails when the copy of the ramp of the focal hue differs from the token source.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";

const source = "projects/shared/design-system/tokens/survey/focal-ramp.css";
const copy = "projects/jomcgi-site/web/src/focal-ramp.generated.css";
const read = (path) =>
  readFileSync(new URL(`../../../${path}`, import.meta.url));

test("focal-ramp.generated.css is an exact copy of the generated ramp", () => {
  assert.ok(
    read(copy).equals(read(source)),
    `${copy} is stale. From the repository root, run: cp ${source} ${copy}`,
  );
});
