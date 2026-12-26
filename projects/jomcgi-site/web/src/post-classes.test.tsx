import { readdirSync, readFileSync } from "node:fs";
import figureStyles from "virtual:blog/figure-styles";
import { expect, it } from "vitest";
import { PAGES } from "./pages";
import { render as prerender } from "./prerender";

// The build makes the HTML of a post body from its markdown and the Svelte
// figures (blog-content.mjs). No page imports those files, so
// kit-classes.test.tsx does not see their class names (HOME-2745).
const KIT = "node_modules/@homelab/design-system-react/src";
const POSTS = "hub/src/lib/public/posts";

const files = (folder: string, end: string) =>
  readdirSync(folder, { recursive: true, encoding: "utf8" })
    .filter((name) => name.endsWith(end))
    .map((name) => `${folder}/${name}`);

/** The class names in the selectors of a sheet. */
function ruled(css: string) {
  const bare = css
    .replace(/\/\*[\s\S]*?\*\//g, "")
    .replace(/"[^"]*"|'[^']*'|url\([^)]*\)/g, "");
  return [...bare.matchAll(/[^{};]+(?=\{)/g)].flatMap(([selector]) =>
    [...selector.matchAll(/\.(-?[a-z_][\w-]*)/gi)].map(([, name]) => name!),
  );
}

const kit = new Set(
  files(KIT, ".css").flatMap((file) => ruled(readFileSync(file, "utf8"))),
);
const shared = (names: Iterable<string>) =>
  [...new Set(names)].filter((name) => kit.has(name)).sort();

/** The class names of each element in the built HTML of a post body. */
function used(html: string) {
  const box = document.createElement("div");
  box.innerHTML = html;
  return [...box.querySelectorAll("[class]")].flatMap((element) =>
    element.getAttribute("class")!.split(/\s+/),
  );
}

it("reads the kit and a fault", () => {
  for (const name of ["state", "bar", "num", "row", "why"])
    expect(kit).toContain(name);
  expect(shared(used('<svg><g class="post-bar bar"></g></svg>'))).toEqual([
    "bar",
  ]);
  expect(shared(ruled(".a > .num::before {} .post-num {}"))).toEqual(["num"]);
});

it.each(Object.keys(PAGES).filter((entry) => entry.startsWith("blog/")))(
  "the body of %s has no class with a name of the kit",
  (entry) => {
    const page = document.createElement("div");
    page.innerHTML = prerender(entry);
    const bodies = page.querySelectorAll(".blog-prose");
    expect(bodies).toHaveLength(1);
    expect(shared(used(bodies[0]!.innerHTML))).toEqual([]);
  },
);

it("the sheets of the figures and the replays have no name of the kit", () => {
  expect(ruled(figureStyles)).toContain("post-bar");
  expect(shared(ruled(figureStyles))).toEqual([]);
  const parts = files(POSTS, ".svelte");
  expect(parts.length).toBeGreaterThan(10);
  for (const part of parts) {
    const [, css = ""] =
      /<style>([\s\S]*)<\/style>/.exec(readFileSync(part, "utf8")) ?? [];
    expect(shared(ruled(css)), part).toEqual([]);
  }
});
