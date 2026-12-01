import { readFileSync } from "node:fs";
import { expect, it } from "vitest";
import {
  SLIDE_RULES_ID,
  slideRulesCss,
} from "../node_modules/@astryxdesign/core/dist/Layer/layerSlideRules.js";
import { highlightStylesCss } from "../node_modules/@astryxdesign/core/dist/CodeBlock/highlightStyles.js";
import { render as prerender } from "./prerender";

// The formatter changes only the space around punctuation and the last
// semicolon of a block. Every other character must match, case included.
const compact = (css: string) =>
  css
    .replace(/\/\*[\s\S]*?\*\//g, "")
    .replace(/\s+/g, " ")
    .replace(/\s*([{}:;,])\s*/g, "$1")
    .replace(/\(\s+/g, "(")
    .replace(/\s+\)/g, ")")
    .replace(/;}/g, "}")
    .trim();

it("ships the Astryx layer position rules as a file, for the site policy", () => {
  // Astryx adds these rules in a style element at runtime. The policy
  // style-src 'self' blocks that, so the page links the same text. After an
  // Astryx upgrade, write slideRulesCss() to astryx-layer-rules.css again.
  expect(compact(readFileSync("src/astryx-layer-rules.css", "utf8"))).toBe(
    compact(slideRulesCss()),
  );
});

it("ships the Astryx code colours as a file, for the site policy", () => {
  // The CodeBlock adds these rules in a style element. A local patch
  // (bazel/patches) makes it skip that when the page has the mark below.
  expect(compact(readFileSync("src/astryx-highlight-styles.css", "utf8"))).toBe(
    compact(highlightStylesCss()),
  );
});

it("marks each page in the site frame so Astryx adds no style element", () => {
  for (const page of ["factory/index.html", "cv.html", "blog.html"]) {
    const root = document.createElement("div");
    root.innerHTML = prerender(page);
    expect(root.querySelector(`#${SLIDE_RULES_ID}`), page).not.toBeNull();
    expect(
      root.querySelector("[data-astryx-highlight-styles]"),
      page,
    ).not.toBeNull();
  }
});
