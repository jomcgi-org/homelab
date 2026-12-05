// @vitest-environment happy-dom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { mount, tick, unmount } from "svelte";
import App from "./App.svelte";
import { installNetwork, installChallenge } from "./fixtures.js";
import { expireAdmission } from "$lib/public/grimoire/admission.js";

// Every view path of the plan's "Page ownership" table, through the real
// router, layouts, gate and admission helper, against invented fixtures.
let component;
let target;
let requests;
const paths = {
  library: "/library",
  world: "/world?e=fixture-person",
  entity: "/entity/fixture-person",
  adventure: "/adventure/fixture-adventure",
  book: "/book/fixture-book",
  chunk: "/book/fixture-book/c/fixture-chunk",
  entities: "/entities",
  explore: "/explore?focus=fixture-person",
};
const expected = {
  library: "The Lantern Atlas",
  world: "Mira of the Lantern",
  entity: "Mira of the Lantern",
  adventure: "The Paper Tide",
  book: "Mira keeps a lantern",
  chunk: "Mira keeps a lantern",
  entities: "Mira of the Lantern",
  explore: "Mira of the Lantern",
};
const ADMISSION = { path: "/api/grimoire/admission", method: "POST" };

async function settle() {
  for (let turn = 0; turn < 3; turn += 1) {
    await tick();
    await new Promise((resolve) => setTimeout(resolve, 30));
  }
  await tick();
}
async function show(path, state = "normal") {
  requests = installNetwork(state);
  history.replaceState({}, "", path);
  component = mount(App, { target });
  await settle();
}
async function admit() {
  const button = [...target.querySelectorAll("button")].find(
    (el) => el.textContent === "Solve fixture challenge",
  );
  expect(button).toBeTruthy();
  button.click();
  await settle();
}
beforeEach(() => {
  target = document.createElement("div");
  document.body.append(target);
  installChallenge();
  vi.spyOn(window, "matchMedia").mockImplementation((query) => ({
    matches: query.includes("reduce"),
    media: query,
    addEventListener() {},
    removeEventListener() {},
  }));
  vi.stubGlobal(
    "IntersectionObserver",
    class {
      observe() {}
      disconnect() {}
      unobserve() {}
    },
  );
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe() {}
      disconnect() {}
    },
  );
  vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockImplementation(
    () =>
      new Proxy(
        { measureText: () => ({ width: 80 }) },
        { get: (o, key) => o[key] ?? (() => {}) },
      ),
  );
});
afterEach(async () => {
  if (component) await unmount(component);
  component = null;
  target.remove();
  expireAdmission();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("corpus view DOM", () => {
  for (const surface of Object.keys(paths)) {
    it(`renders ${paths[surface]} behind the gate`, async () => {
      await show(paths[surface]);
      // Nothing of the corpus is requested or shown before admission.
      expect(requests).toEqual([]);
      expect(target.textContent).toContain("solve to");
      expect(target.textContent).not.toContain(expected[surface]);
      await admit();
      expect(requests[0]).toEqual(ADMISSION);
      expect(target.textContent).toContain(expected[surface]);
      expect(target.querySelector("h1, h2")).toBeTruthy();
      expect(target.querySelectorAll("a[href]").length).toBeGreaterThan(0);
      for (const request of requests)
        expect(request.path).toMatch(/^\/api\/grimoire\//);
    });
  }

  it("keeps the redirects and the reader anchor of the hub paths", async () => {
    await show(paths.entities);
    expect(location.pathname + location.search).toBe("/world");
    await unmount(component);
    await show(paths.explore);
    expect(location.pathname + location.search).toBe("/world?e=fixture-person");
    await unmount(component);
    await show("/");
    expect(location.pathname).toBe("/library");
    await unmount(component);
    await show(paths.chunk);
    await admit();
    expect(location.pathname + location.search + location.hash).toBe(
      "/book/fixture-book?from=0#c-fixture-chunk",
    );
    expect(target.querySelector("#c-fixture-chunk")).toBeTruthy();
  });

  it("points every image at the gated chunk image route", async () => {
    await show(paths.book);
    await admit();
    await unmount(component);
    await show(paths.library);
    const sources = [...document.querySelectorAll("img")].map((img) =>
      img.getAttribute("src"),
    );
    expect(sources).toContain("/api/grimoire/chunks/fixture-image/image");
    for (const source of sources)
      expect(source).toMatch(/^\/api\/grimoire\/chunks\/[^/]+\/image$/);
  });

  it("stays admitted across views and navigates without a reload", async () => {
    await show(paths.library);
    await admit();
    const link = target.querySelector('a[href="/world"]');
    expect(link).toBeTruthy();
    link.dispatchEvent(
      new MouseEvent("click", { bubbles: true, cancelable: true }),
    );
    await settle();
    expect(location.pathname).toBe("/world");
    expect(target.textContent).toContain("Mira of the Lantern");
    expect(requests.filter((r) => r.path === ADMISSION.path)).toHaveLength(1);
  });

  it("does not fetch or mount the corpus after rejected admission", async () => {
    await show(paths.world, "rejected");
    await admit();
    expect(target.textContent).toContain("Verification failed");
    expect(requests).toEqual([ADMISSION]);
  });

  it("returns to the gate when the service refuses the cookie", async () => {
    await show(paths.library);
    await admit();
    await unmount(component);
    await show(paths.library, "expired");
    expect(requests.length).toBeGreaterThan(0);
    expect(target.textContent).toContain("solve to");
    expect(target.textContent).not.toContain("The Lantern Atlas");
  });

  it("shows the locked notice for a copyrighted book", async () => {
    await show(paths.book, "locked");
    await admit();
    expect(target.textContent).toContain("Not available to read here");
    expect(target.querySelector('a[href="/library"]')).toBeTruthy();
  });

  for (const surface of ["library", "world", "entity", "adventure", "book"]) {
    it(`renders ${surface} failure in the DOM`, async () => {
      await show(paths[surface], "error");
      await admit();
      expect(target.textContent).toMatch(
        /could not|couldn't|unavailable|failed|try again/i,
      );
    });
  }

  it("renders a not-found page for an unknown path, with no request", async () => {
    await show("/chat");
    expect(target.textContent).toContain("Not found");
    expect(requests).toEqual([]);
  });
});
