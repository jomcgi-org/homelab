import { describe, expect, it } from "vitest";
import { match, redirected } from "./routes.js";

const at = (path) => new URL(path, "https://example.test");

describe("match", () => {
  it.each([
    ["/library", "library", {}],
    ["/world", "world", {}],
    ["/book/fixture-book", "book", { book: "fixture-book" }],
    [
      "/book/fixture%20book/c/fixture-chunk",
      "chunk",
      { book: "fixture book", chunk: "fixture-chunk" },
    ],
    ["/entity/fixture-person", "entity", { id: "fixture-person" }],
    ["/adventure/fixture-adventure/", "adventure", { id: "fixture-adventure" }],
    ["/entities", "entities", {}],
    ["/explore", "explore", {}],
    ["/", "home", {}],
  ])("%s is the %s view", (path, surface, params) => {
    expect(match(path)).toMatchObject({ surface, params });
  });

  it.each(["/chat", "/api/grimoire/books", "/book", "/entity/a/b", "/img/x"])(
    "%s is not a view",
    (path) => {
      expect(match(path).surface).toBe("missing");
    },
  );

  it("keeps the hub route ids the layout reads", () => {
    expect(match("/book/a").id).toBe("/public/app/grimoire/book/[book]");
    expect(match("/library").id).toBe("/public/app/grimoire/library");
  });
});

describe("redirected", () => {
  it("opens the Library at the root", () => {
    expect(redirected(at("/"))).toBe("/library");
  });
  it("folds the old Entities and Explore pages into World", () => {
    expect(redirected(at("/entities?q=ignored"))).toBe("/world");
    expect(redirected(at("/explore?focus=fixture-person&lens=story"))).toBe(
      "/world?e=fixture-person&lens=story",
    );
  });
  it("leaves a real view alone", () => {
    expect(redirected(at("/world?e=1"))).toBeNull();
    expect(redirected(at("/nowhere"))).toBeNull();
  });
});
