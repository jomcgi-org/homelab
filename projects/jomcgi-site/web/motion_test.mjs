// Fails when a time or a curve of the site differs from the house kit.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";

const root = new URL("../../../", import.meta.url);
const read = (path) => readFileSync(new URL(path, root), "utf8");
const kit = read("projects/shared/design-system/kit/src/pieces/motion.css");
const site = read("projects/jomcgi-site/web/src/palette.css");

/** The value of a custom property, which the file sets one time. */
function value(css, name) {
  const found = [...css.matchAll(new RegExp(`${name}:([^;]+);`, "g"))];
  assert.equal(found.length, 1, name);
  return found[0][1].replace(/\s+/g, " ").trim();
}

test("the times, the scale and the curves equal those of the kit", () => {
  // The site has names of its own: DESIGN.md, "Colour".
  for (const [own, name] of [
    ["--site-motion-press", "--m-press"],
    ["--site-motion-fast", "--m-fast"],
    ["--site-motion-base", "--m-base"],
    ["--site-motion-press-scale", "--m-press-scale"],
    ["--site-ease-out", "--e-out"],
    ["--site-ease-spring", "--e-spring"],
  ])
    assert.equal(value(site, own), value(kit, name), own);
});

test("the ripple and the wait of a touch have the time of Press", () => {
  const page = read("projects/jomcgi-site/web/src/home-page.tsx");
  const [, time] = page.match(/const PRESS_MS = (\d+);/);
  assert.equal(`${time}ms`, value(kit, "--m-press"));
  assert.match(page, /duration: PRESS_MS,/);
  assert.match(page, /setTimeout\(waiting, PRESS_MS\)/);
});
