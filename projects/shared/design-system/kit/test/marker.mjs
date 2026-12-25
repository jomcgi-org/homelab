// The colour of the marker by calculation: the mix of the two roles in OKLab,
// with the shares that the stylesheet has.
import { readFileSync } from "node:fs";
import { viewsOf } from "../../tools/checks.mjs";
import {
  hexToLab,
  labToLinear,
  rgbToHex,
  toGamma,
} from "../../tools/colour.mjs";

const read = (path) => readFileSync(new URL(path, import.meta.url), "utf8");

/** The two rules of the marker, by their selector. */
export const RULES = Object.fromEntries(
  [
    [".hero h1 em", "../src/grammar/hero.css"],
    [".claim em", "../src/pieces/figure.css"],
  ].map(([selector, file]) => {
    const [, ...found] = read(file).split(`\n${selector} {\n`);
    if (found.length !== 1) throw new Error(`${found.length} of ${selector}`);
    return [selector, found[0].slice(0, found[0].indexOf("\n}"))];
  }),
);

/** The share of the focal hue in each theme, from the rule of the title. */
export const SHARES = Object.fromEntries(
  [
    ...RULES[".hero h1 em"].matchAll(
      /color-mix\(in oklab, var\(--focal\) (\d+)%, var\(--surface\)\)/g,
    ),
  ].map((match, i) => [["light", "dark"][i], match[1] / 100]),
);

/** The stroke of the roles of one theme, as a hex colour. */
export function strokeOf({ focal, surface }, theme) {
  const [hue, paper] = [focal, surface].map(hexToLab);
  const share = SHARES[theme];
  const lab = hue.map((value, i) => value * share + paper[i] * (1 - share));
  return rgbToHex(toGamma(labToLinear(lab)));
}

/** Survey and each of its colourways, with the roles of both themes. */
export const VIEWS = viewsOf(JSON.parse(read("../../tokens/tokens.json")));
