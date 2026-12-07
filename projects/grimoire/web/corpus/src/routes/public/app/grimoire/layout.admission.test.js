import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";

// Regression guard for the gate's admission path. TurnstileGate has no
// default `admit`, so the gate must pass the corpus admission helper, and
// every view must sit behind the gate: the corpus service refuses every read
// without the admission cookie.
const grimoireDir = new URL(".", import.meta.url);
const layout = readFileSync(new URL("+layout.svelte", grimoireDir), "utf8");

describe("grimoire app shell gate", () => {
  it("admits through the corpus admission route", () => {
    expect(layout).toMatch(/from "\$lib\/public\/grimoire\/admission\.js"/);
    expect(layout).not.toMatch(/chat\/admission\.js/);
    const gate = layout.match(/<TurnstileGate[\s\S]*?\/>/);
    expect(gate).not.toBeNull();
    expect(gate[0]).toMatch(/\{admit\}/);
  });

  it("renders no view outside the gate", () => {
    expect(layout).toMatch(/\{#if \$admitted\}/);
    expect(layout).not.toMatch(/isUngated/);
  });
});
