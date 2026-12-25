// Fails when the colours of the theme differ from the token source, or when
// sheetTheme.ts types a colour of its own.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";

const source = "projects/shared/design-system/tokens/survey/astryx-theme.json";
const app = "projects/grimoire/web/friends";
const copy = `${app}/src/theme/colours.generated.json`;
const read = (path) =>
  readFileSync(new URL(`../../../../${path}`, import.meta.url));

test("colours.generated.json is an exact copy of the generated pairs", () => {
  assert.ok(
    read(copy).equals(read(source)),
    `${copy} is stale. From the repository root, run: cp ${source} ${copy}, then: cd ${app} && pnpm theme`,
  );
});

test("sheetTheme.ts types no colour", () => {
  const typed =
    /#[0-9a-f]{3,8}\b|\b(?:rgba?|hsla?|hwb|lab|lch|oklab|oklch|color|color-mix|light-dark)\(/i;
  assert.doesNotMatch(String(read(`${app}/src/theme/sheetTheme.ts`)), typed);
});
