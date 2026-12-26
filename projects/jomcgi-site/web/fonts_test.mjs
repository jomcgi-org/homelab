// Fails when a font file or a font stack of the site differs from the house kit,
// or when a corner is not 2px.
import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { readdirSync, readFileSync } from "node:fs";
import test from "node:test";

const root = new URL("../../../", import.meta.url);
const read = (path) => readFileSync(new URL(path, root), "utf8");
const fonts = new URL("projects/jomcgi-site/web/src/assets/fonts/", root);
const css = read("projects/jomcgi-site/web/src/palette.css");
const files = readdirSync(fonts).filter((name) => name.endsWith(".woff2"));

test("each font file has the bytes of the kit's file", () => {
  // FROZEN in sri_test.py has one line for each file: "name": "hash".
  const frozen = new Map(
    [
      ...read("projects/factory/discord/libs/sri_test.py").matchAll(
        /^ {4}"([^"]+\.woff2)": "(sha384-[^"]+)",$/gm,
      ),
    ].map(([, name, hash]) => [name, hash]),
  );
  assert.equal(files.length, 4);
  for (const name of files) {
    const digest = createHash("sha384")
      .update(readFileSync(new URL(name, fonts)))
      .digest("base64");
    assert.equal(`sha384-${digest}`, frozen.get(name), name);
  }
});

test("palette.css loads each font file, and no other", () => {
  const loaded = [...css.matchAll(/url\("\.\/assets\/fonts\/([^"]+)"\)/g)];
  assert.deepEqual(loaded.map(([, name]) => name).sort(), files.sort());
  assert.equal([...css.matchAll(/url\(/g)].length, files.length);
});

/** The value of a custom property, which palette.css sets one time. */
function value(name) {
  const found = [...css.matchAll(new RegExp(`${name}:([^;]+);`, "g"))];
  assert.equal(found.length, 1, name);
  return found[0][1].trim();
}

test("the font stacks equal those of seed.json", () => {
  const seed = JSON.parse(read("projects/shared/design-system/seed.json"));
  for (const [name, role] of [
    ["--font-family-body", "text"],
    ["--font-family-heading", "display"],
    ["--font-family-code", "mono"],
  ])
    assert.deepEqual(
      value(name)
        .split(",")
        .map((family) => family.trim().replaceAll('"', "")),
      seed.fonts[role],
      name,
    );
});

test("each corner token is 2px", () => {
  for (const name of ["inner", "element", "container", "full"])
    assert.equal(value(`--radius-${name}`), "2px", name);
});
