import { expect, test } from "vitest";
import { fill, problemsIn } from "../../kit/blocks.mjs";
import { cssFaults, scriptFaults } from "../../kit/test/rules.mjs";
import { filesOf, HOME, read } from "./files.ts";

const STYLE = "react/src/parts.css";
const SOURCES = filesOf("react/src").filter((file) => file !== STYLE);

/** Each quoted text, and each address in a style. A path is one of these. */
const quoted = (text: string) =>
  [...text.matchAll(/(["'`])(.*?)\1|url\(([^"')]+)\)/g)].map(
    (match) => match[2] ?? match[3] ?? "",
  );

/** The folders of the design system that a file names. */
function foldersIn(file: string, text: string) {
  return quoted(text).flatMap((part) => {
    if (/^\.\.?\//.test(part)) {
      const { href } = new URL(part, new URL(file, HOME));
      return href.startsWith(HOME.href)
        ? [href.slice(HOME.href.length).split("/")[0]]
        : [];
    }
    const named = /design-system[-/](\w+)/.exec(part);
    return named ? [named[1]] : [];
  });
}

/** One line for each file of the folders that names a folder it may not. */
const wrongImports = (
  files: [file: string, text: string][],
  refused: string[],
) =>
  files.flatMap(([file, text]) =>
    foldersIn(file, text)
      .filter((folder) => refused.includes(folder ?? ""))
      .map((folder) => `${file} reads ${folder}/`),
  );

const withText = (files: string[]) =>
  files.map((file): [string, string] => [file, read(file)]);

test("no source of the system reads react/ or astryx/", () => {
  const files = ["tokens", "tools", "kit", "check"].flatMap(filesOf);
  // The sandbox has the files, and not only the names of the folders.
  for (const file of [
    "tokens/survey/roles.css",
    "tools/emit.mjs",
    "kit/build.mjs",
    "kit/src/pieces/state.css",
    "check/check.mjs",
  ])
    expect(files).toContain(file);
  const refused = ["react", "astryx"];
  expect(wrongImports(withText(files), refused)).toEqual([]);

  for (const [file, text] of [
    ["kit/build.mjs", 'import { WORDS } from "../react/src/states.ts";'],
    ["kit/src/pieces/state.css", '@import "../../../astryx/theme.css";'],
    ["kit/src/pieces/state.css", "a { mask: url(../../../react/a.svg); }"],
    ["check/check.mjs", 'await import("@homelab/design-system-react");'],
    ["tools/emit.mjs", 'load("//projects/shared/design-system/astryx:a.bzl")'],
  ] as [string, string][])
    expect(wrongImports([[file, text]], refused)).toHaveLength(1);
});

test("react/ reads nothing of astryx/", () => {
  // This file holds the planted faults.
  const files = filesOf("react").filter((file) => !file.includes("rules.test"));
  expect(files).toContain("react/src/index.ts");
  expect(files).toContain("react/package.json");
  expect(wrongImports(withText(files), ["astryx"])).toEqual([]);
  expect(
    wrongImports(
      [["react/src/a.ts", 'import "../../astryx/a.ts";']],
      ["astryx"],
    ),
  ).toEqual(["react/src/a.ts reads astryx/"]);
});

/** Each module that a source imports and that is not React or beside it. */
const otherModules = (text: string) =>
  [...text.matchAll(/(?:\bfrom|\bimport)\s*\(?\s*"([^"]+)"/g)]
    .map((match) => match[1] ?? "")
    .filter((name) => name !== "react" && !/^\.\/[\w.]+$/.test(name));

test("the package needs React, and no other UI library", () => {
  expect(SOURCES.length).toBeGreaterThan(4);
  for (const file of SOURCES) expect(otherModules(read(file))).toEqual([]);
  const { dependencies, peerDependencies } = JSON.parse(
    read("react/package.json"),
  );
  expect(dependencies).toBeUndefined();
  expect(Object.keys(peerDependencies)).toEqual(["react"]);

  expect(otherModules('import { Badge } from "@astryxdesign/core";')).toEqual([
    "@astryxdesign/core",
  ]);
  expect(otherModules('import "@astryxdesign/core/reset.css";')).toHaveLength(
    1,
  );
});

/** What a stylesheet has outside its blocks, without the comments. */
const ownRules = (css: string) =>
  css
    .replace(/\/\* kit-block:begin[\s\S]*?\/\* kit-block:end \*\//g, "")
    .replace(/\/\*[\s\S]*?\*\//g, "")
    .trim();

test("the style is one block of the kit, and no rule of its own", () => {
  const css = read(STYLE);
  expect(filesOf("react").filter((file) => file.endsWith(".css"))).toEqual([
    STYLE,
  ]);
  expect(problemsIn(STYLE, css)).toEqual([]);
  expect(fill(css).blocks.map(({ names }) => names)).toEqual([
    [
      ...["callout", "part"],
      ...["state", "foot", "page", "hero", "stats", "figure", "meter"],
      "chart",
      ...["chart-hbars", "chart-multiples", "chart-paired", "scrub"],
      ...["motion", "button", "steps", "rows", "row-link", "sheet"],
      ...["table", "units"],
      ...["flow", "key", "table-bars"],
    ],
  ]);
  expect(ownRules(css)).toBe("");

  const changed = css.replace("--mark-size: 14px", "--mark-size: 15px");
  expect(changed).not.toBe(css);
  expect(problemsIn(STYLE, changed)).toHaveLength(1);
  expect(ownRules(`${css}\n.state { gap: 0; }`)).toBe(".state { gap: 0; }");
});

/** The sheet says where its row is and how far a finger pulled it, in custom
 * properties of its own name. The CSS of the kit reads them, so they are no
 * look. */
const PLACE =
  /\.style\.(?:getPropertyValue|setProperty|removeProperty)\(\s*(?:"--sheet-[a-z]+"|`--sheet-\$\{\w+\}`)/g;

/** The unit plot says how wide its view is, in a custom property of its own
 * name. The CSS of the kit reads it, so it is no look. */
const WIDTH = /\.style\.setProperty\(\s*"--unit-[a-z]+"/g;

/** The colours, the fonts and the styles that a script sets. */
const looks = (text: string) => [
  ...scriptFaults(text.replace(PLACE, "(").replace(WIDTH, "(")),
  ...(text.match(/\bfont\w*/gi) ?? []),
];

/** The one place where a script sets a style. */
const LOOK = "const look = page?.style;";

test("no script of the package has a colour, a font or a style", () => {
  for (const file of SOURCES) {
    // The name of a file, such as Mark.tsx, is no colour.
    const text = read(file)
      .replace(LOOK, "")
      .replace(/ from "[^"]+"/g, "");
    expect(looks(text), file).toEqual([]);
  }
  expect(SOURCES.filter((file) => read(file).includes(LOOK))).toEqual([
    "react/src/Page.tsx",
  ]);
  // It sets the letter of the sheet, and it turns Arrive off.
  const page = read("react/src/Page.tsx");
  expect(page.match(/\blook\b.*/g)).toEqual([
    LOOK.slice("const ".length),
    "look?.setProperty(name, value);",
  ]);
  expect(new Set(page.match(/"--[^"]*"/g))).toEqual(
    new Set(['"--sheet"', '"--arrive"']),
  );
  for (const text of [
    'const ink = "#14181f";',
    'const tone = "crimson";',
    "<span style={{ top: 0 }} />",
    'element.setAttribute("style", "top: 0");',
    'const text = { fontFamily: "Source Sans 3" };',
    'sheet.style.setProperty("top", "0");',
    'sheet.style.setProperty("--ink", "0");',
    "sheet.style.setProperty(name, value);",
    'sheet.style.setProperty("--sheet-top", "0"); sheet.style.top = 0;',
    'view.style.setProperty("width", "0");',
    'view.style.setProperty("--ink", "0");',
    "view.style.setProperty(name, value);",
    'view.style.setProperty("--unit-view", "0"); view.style.width = 0;',
  ])
    expect(looks(text), text).not.toEqual([]);
  expect(looks('sheet.style.setProperty("--sheet-top", "0");')).toEqual([]);
  expect(looks('view.style.setProperty("--unit-view", "0");')).toEqual([]);
  expect(cssFaults(".state { color: #14181f; }")).toHaveLength(1);
});
