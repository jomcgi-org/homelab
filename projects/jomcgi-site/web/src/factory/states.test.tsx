import { readdirSync, readFileSync } from "node:fs";
import { render } from "@testing-library/react";
import { renderToStaticMarkup } from "react-dom/server";
import { expect, it } from "vitest";
import {
  states,
  type State,
} from "../../../../factory-storyboard/schema/types";
import { Pages } from "./Pages";
import { Status } from "./parts";
import { kitStates } from "./states";
import { fixtureSnapshot } from "./test-fixtures";

const shown: Record<State, [key: string, word: string, slug: string]> = {
  Working: ["running", "Running", "working"],
  "In review": ["review", "In review", "in-review"],
  "In merge queue": ["merging", "Merging", "in-merge-queue"],
  Shipped: ["shipped", "Shipped", "shipped"],
  Stopped: ["stopped", "Stopped", "stopped"],
};

it("gives each state of the story its own state of the kit", () => {
  expect(Object.keys(kitStates)).toEqual([...states]);
  expect(new Set(Object.values(kitStates)).size).toBe(states.length);
});

it.each(states)("draws the label of the kit: %s", (state) => {
  const [key, word] = shown[state];
  expect(renderToStaticMarkup(<Status state={state} />)).toBe(
    `<span class="state" data-state="${key}">${word}</span>`,
  );
});

it.each(states)("names a list with the word of the kit: %s", async (state) => {
  const [, word, slug] = shown[state];
  const snapshot = await fixtureSnapshot();
  const { container, rerender } = render(
    <Pages
      snapshot={snapshot}
      path="/factory/work"
      search={`?state=${slug}`}
    />,
  );
  expect(container.querySelector(".work-count")?.textContent).toBe(
    state === "In review"
      ? "1 issue in review."
      : `1 ${word.toLowerCase()} issue.`,
  );
  // The address keeps the name of the story.
  const tab = container.querySelector(`a[href="/factory/work?state=${slug}"]`);
  expect(tab?.textContent).toMatch(new RegExp(`^${word}`));
  rerender(
    <Pages
      snapshot={snapshot}
      path="/factory/work"
      search={`?state=${slug}&q=nothing-here`}
    />,
  );
  expect(container.textContent).toContain(
    `No ${word.toLowerCase()} issue has “nothing-here”`,
  );
});

const files = readdirSync("src", { recursive: true, encoding: "utf8" })
  .filter((name) => /\.(css|tsx?|js|svelte)$/.test(name))
  .map((name): [string, string] => [name, readFileSync(`src/${name}`, "utf8")]);

it("shares no custom property with the package, and has no rule for a label", () => {
  // A rule of the site has no layer, so it would win over the package.
  const css = readFileSync(
    "node_modules/@homelab/design-system-react/src/parts.css",
    "utf8",
  );
  const names = [...css.matchAll(/(--[\w-]+)\s*:/g)].map(([, name]) => name);
  expect(names).toContain("--ink");
  const shared = new RegExp(`(?<![\\w-])(?:${names.join("|")})(?![\\w-])`);
  const label = /\.state(?![\w-])/;
  expect(shared.test("color: var(--ink)")).toBe(true);
  expect(label.test(".facts .state::before {")).toBe(true);

  const sheets = files.filter(([name]) => name.endsWith(".css"));
  expect(sheets.map(([name]) => name)).toContain("factory/page.css");
  for (const [name, text] of files)
    if (!name.includes(".test.")) expect(text, name).not.toMatch(shared);
  for (const [name, text] of sheets) expect(text, name).not.toMatch(label);
});
