// The marker under the key numbers of a claim: its two rules and its colour.
// The page check does not see a gradient, so it measures the words on the
// ground behind the stroke. The contrast on the stroke is measured here, and
// marker.browser.test.mjs shows that a page paints this colour.
import assert from "node:assert/strict";
import { test } from "node:test";
import { contrast } from "../../tools/colour.mjs";
import { HOSTS } from "./chat-host.mjs";
import { DEEPER, EDGES, LOOKS, SHARES, strokeOf, VIEWS } from "./marker.mjs";

const THEMES = ["light", "dark"];

test("the title and the claim have one stroke", () => {
  assert.equal(LOOKS[".claim em"], LOOKS[".hero h1 em"]);
  // The stops count from the end of the box, which is lower in the text font.
  assert.deepEqual(
    EDGES[".claim em"].map((edge) => edge.toFixed(3)),
    EDGES[".hero h1 em"].map((edge) => (edge + DEEPER).toFixed(3)),
  );
  assert.deepEqual(SHARES, { light: 0.24, dark: 0.3 });
});

test("the stroke of Survey is the mix of its two roles", () => {
  const [survey] = VIEWS;
  assert.deepEqual(
    THEMES.map((theme) => strokeOf(survey[theme], theme)),
    ["#fdd2d0", "#543745"],
  );
});

test("ink on the stroke has 4.5:1 or more in each colourway and theme", () => {
  assert.equal(VIEWS.length, 5);
  for (const view of VIEWS)
    for (const theme of THEMES) {
      const roles = view[theme];
      const { foreground: ink, card: surface } = HOSTS[theme].variables;
      // A page of the kit, and a figure in the chat host.
      for (const plane of [roles, { ...roles, ink, surface }]) {
        const ratio = contrast(plane.ink, strokeOf(plane, theme));
        assert.ok(ratio >= 4.5, `${view.id} ${theme}: ${ratio.toFixed(2)}`);
      }
    }
});
