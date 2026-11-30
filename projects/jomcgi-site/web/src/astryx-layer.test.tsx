import { readFileSync } from "node:fs";
import { expect, it } from "vitest";
import {
  SLIDE_RULES_ID,
  slideRulesCss,
} from "../node_modules/@astryxdesign/core/dist/Layer/layerSlideRules.js";
import { render as prerender } from "./prerender";

const compact = (css: string) =>
  css
    .replace(/\/\*[\s\S]*?\*\//g, "")
    .replace(/\s+/g, "")
    .replace(/;}/g, "}")
    .toLowerCase();

it("ships the Astryx layer position rules as a file, for the site policy", () => {
  // Astryx adds these rules in a style element at runtime. The policy
  // style-src 'self' blocks that, so the page links the same text. After an
  // Astryx upgrade, write slideRulesCss() to astryx-layer-rules.css again.
  expect(compact(readFileSync("src/astryx-layer-rules.css", "utf8"))).toBe(
    compact(slideRulesCss()),
  );
});

it("stops Astryx from adding the style element on the Factory page", () => {
  // ensureSlideRules() adds nothing when an element has this id.
  const page = document.createElement("div");
  page.innerHTML = prerender("factory/index.html");
  expect(page.querySelector(`#${SLIDE_RULES_ID}`)).not.toBeNull();
});
