// @vitest-environment happy-dom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { mount, unmount } from "svelte";
import EntitySearch from "./EntitySearch.svelte";

let component;
let searches;
let chosen;

beforeEach(() => {
  vi.useFakeTimers();
  searches = [];
  chosen = [];
  vi.stubGlobal("fetch", (url, { signal }) => {
    const { searchParams } = new URL(url, "https://grimoire.invalid");
    return new Promise((resolve, reject) => {
      signal.addEventListener("abort", () => reject(signal.reason));
      searches.push({
        text: searchParams.get("q"),
        type: searchParams.get("type"),
        finds: (...names) =>
          resolve(
            Response.json({
              items: names.map((name) => ({
                id: name,
                name,
                entity_type: "npc",
              })),
            }),
          ),
        fails: () => resolve(Response.json({}, { status: 503 })),
      });
    });
  });
  component = mount(EntitySearch, {
    target: document.body,
    props: { onselect: (id) => chosen.push(id) },
  });
});

afterEach(async () => {
  await unmount(component);
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

const box = () => document.querySelector("input");
const results = () =>
  [...document.querySelectorAll('[role="option"]')].map((row) =>
    row.textContent.trim(),
  );
const waits = () => document.querySelector(".spin") !== null;
const settle = () => vi.advanceTimersByTimeAsync(0);
async function type(text) {
  box().value = text;
  box().dispatchEvent(new Event("input", { bubbles: true }));
  await vi.advanceTimersByTimeAsync(200);
}
async function enter() {
  box().dispatchEvent(
    new KeyboardEvent("keydown", { key: "Enter", bubbles: true }),
  );
  await settle();
}

describe("EntitySearch", () => {
  it("finds an entity and reports the chosen one", async () => {
    await type("mira");
    expect(searches.map((search) => search.text)).toEqual(["mira"]);
    expect(waits()).toBe(true);
    searches[0].finds("Mira", "Mirabel");
    await settle();
    expect(waits()).toBe(false);
    expect(results()).toEqual(["Mira", "Mirabel"]);
    await enter();
    expect(chosen).toEqual(["Mira"]);
    expect(results()).toEqual([]);
  });

  it("stays closed when the answer to a cleared text comes late", async () => {
    await type("mira");
    await type("");
    expect(waits()).toBe(false);
    searches[0].finds("Mira");
    await settle();
    expect(results()).toEqual([]);
    expect(document.body.textContent).not.toContain("Search failed");
  });

  it("closes the list when the text is cleared", async () => {
    await type("mira");
    searches[0].finds("Mira");
    await settle();
    expect(box().getAttribute("aria-expanded")).toBe("true");
    await type("");
    expect(results()).toEqual([]);
    expect(box().getAttribute("aria-expanded")).toBe("false");
    // The old results are gone, so a focus does not bring them back.
    box().dispatchEvent(new FocusEvent("focus"));
    await settle();
    expect(results()).toEqual([]);
    expect(searches).toHaveLength(1);
  });

  it("drops an answer that a new search overtakes", async () => {
    await type("mira");
    searches[0].finds("Mira");
    // The answer is here, but nothing read it yet.
    [...document.querySelectorAll("button")]
      .find((chip) => chip.textContent.trim() === "Spell")
      .click();
    await settle();
    expect(results()).toEqual([]);
    expect(waits()).toBe(true);
    expect(searches[1].type).toBe("spell");
    searches[1].finds("Mirage");
    await settle();
    expect(results()).toEqual(["Mirage"]);
  });

  it("shows only the answer to the last text", async () => {
    await type("mira");
    await type("mirabel");
    searches[1].finds("Mirabel");
    await settle();
    searches[0].finds("Mira");
    await settle();
    expect(results()).toEqual(["Mirabel"]);
    expect(document.body.textContent).not.toContain("Search failed");
  });

  it("offers no result of another text when a search fails", async () => {
    await type("mira");
    searches[0].finds("Mira");
    await settle();
    await type("brannoch");
    // Until the answer comes, the list does not flicker.
    expect(results()).toEqual(["Mira"]);
    searches[1].fails();
    await settle();
    expect(document.body.textContent).toContain("Search failed. Try again.");
    expect(waits()).toBe(false);
    expect(results()).toEqual([]);
    await enter();
    expect(chosen).toEqual([]);

    await type("brannoch s");
    expect(document.body.textContent).not.toContain("Search failed");
    searches[2].finds("Brannoch Stone");
    await settle();
    expect(results()).toEqual(["Brannoch Stone"]);
  });
});
