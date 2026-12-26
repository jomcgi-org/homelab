import { existsSync, readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { expect, it } from "vitest";
import { PAGES } from "./pages";

// Every rule of the house kit package is in each page that imports it. A class
// of the site with a name of the kit gets the look of that part (HOME-2726).
const KIT = "node_modules/@homelab/design-system-react";

/** Sheets with a name of the kit, on pages that do not load the package. */
const APART: Record<string, string> = {
  "src/home.css": "The home page draws its own hardware unit.",
  "src/leaderboard.css": "The leaderboard keeps the names of the hub page.",
};

const read = (file: string) => readFileSync(file, "utf8");

/** The file of an import, or nothing for another package or a virtual file. */
function resolve(from: string, name: string) {
  if (name === "@homelab/design-system-react")
    return join(KIT, JSON.parse(read(`${KIT}/package.json`)).exports["."]);
  if (!name.startsWith(".")) return;
  const path = join(from, "..", name.replace(/\?.*$/, ""));
  const file = ["", ".ts", ".tsx", ".js", ".mjs", "/index.ts", "/index.tsx"]
    .map((end) => path + end)
    .find((name) => /\.\w+$/.test(name) && existsSync(name));
  if (!file) throw new Error(`${from}: no file for ${name}`);
  return file;
}

/** Each file that a page loads, now or on demand. */
function graph(entry: string) {
  const files = new Set([entry]);
  for (const file of files) {
    if (!/\.(html|css|svelte|m?js|tsx?)$/.test(file)) continue;
    const names = file.endsWith(".html")
      ? /<script\b[^>]*\bsrc="([^"]+)"/g
      : /\b(?:import|export)\b(?!\s+type\b)(?:[^"'`;]*?\bfrom)?\s*\(?\s*["']([^"']+)["']/g;
    for (const [, name] of read(file).matchAll(names)) {
      const next = resolve(file, name!);
      if (next) files.add(next);
    }
  }
  return [...files];
}

/** The class names in the selectors of a sheet. */
function ruled(css: string) {
  const bare = css
    .replace(/\/\*[\s\S]*?\*\//g, "")
    .replace(/"[^"]*"|'[^']*'|url\([^)]*\)/g, "");
  return [...bare.matchAll(/[^{};]+(?=\{)/g)].flatMap(([selector]) =>
    [...selector.matchAll(/\.(-?[a-z_][\w-]*)/gi)].map(([, name]) => name!),
  );
}

/** The class names that the markup of a file writes out. */
function marked(text: string) {
  const values = text.matchAll(/\bclass(?:Name)?=("[^"]*"|\{[^}]*\})/g);
  return [...values].flatMap(([, value]) =>
    [...value!.matchAll(/["'`]([^"'`]*)/g)].flatMap(([, names]) =>
      names!.split(/\s+/),
    ),
  );
}

const pages = Object.keys(PAGES).map((entry) => ({
  entry,
  files: graph(entry),
}));
const withKit = pages.filter(({ files }) =>
  files.some((file) => file.startsWith(KIT)),
);
const kit = new Set(
  withKit
    .flatMap(({ files }) => files)
    .filter((file) => file.startsWith(KIT) && file.endsWith(".css"))
    .flatMap((file) => ruled(read(file))),
);
const shared = (file: string, text = read(file)) =>
  [...new Set((file.endsWith(".css") ? ruled : marked)(text))].filter((name) =>
    kit.has(name),
  );

it("reads the pages, the kit and a fault", () => {
  expect(withKit.map(({ entry }) => entry)).toContain("factory/index.html");
  const [factory] = withKit;
  for (const file of ["factory/page.css", "dashboard-chart.css", "site.css"])
    expect(factory!.files).toContain(`src/${file}`);
  expect([...kit]).toContain("state");

  expect(shared("a.css", "/* .state */ .a > .state::before {}")).toEqual([
    "state",
  ]);
  expect(shared("a.css", ".state-list { background: url(a.state) }")).toEqual(
    [],
  );
  expect(shared("a.tsx", '<p className="state big">')).toEqual(["state"]);
  expect(shared("a.tsx", '<p className={on ? "state" : "off"}>')).toEqual([
    "state",
  ]);
  expect(shared("a.tsx", '<State state="running" />')).toEqual([]);
});

it.each(withKit)("$entry has no class with a name of the kit", ({ files }) => {
  const faults = files
    .filter((file) => !file.startsWith(KIT))
    .flatMap((file) =>
      shared(file).map((name) => `${file}: "${name}" is a class of the kit`),
    );
  expect(faults).toEqual([]);
});

it("has no other sheet with a name of the kit", () => {
  const faults = readdirSync("src", { recursive: true, encoding: "utf8" })
    .map((name) => `src/${name}`)
    .filter((file) => file.endsWith(".css") && !(file in APART))
    .flatMap((file) =>
      shared(file).map((name) => `${file}: "${name}" is a class of the kit`),
    );
  expect(faults).toEqual([]);
});
