// Compares the two colour tables of docs/visuals.md with the token file.
// Prints one line for each difference. Exit code 1 on any difference, and on a
// table that it cannot find.
//   node tools/guide.mjs [guide.md] [tokens.json]
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { FILLS, THEMES, viewsOf } from "./checks.mjs";
import { contrast } from "./colour.mjs";

const here = path.dirname(fileURLToPath(import.meta.url));
const [
  guidePath = path.join(here, "../../../../docs/visuals.md"),
  tokensPath = path.join(here, "../tokens/tokens.json"),
] = process.argv.slice(2);

// The house direction. Its name is also the first row of the colourway table.
const HOUSE = "survey";
// The fixed neutral layer and the states: a page author takes these from the
// house table. The guide gives the data hues in the colourway table, and it
// names the other roles in prose, without a value.
const HOUSE_ROLES = [
  "ground",
  "surface",
  "band",
  "ink",
  "ink2",
  "line",
  "context",
  "edge",
  "hairline",
  "good",
  "bad",
  "warn",
];

const guide = fs.readFileSync(guidePath, "utf8").split("\n");
const views = Object.fromEntries(
  viewsOf(JSON.parse(fs.readFileSync(tokensPath, "utf8")))
    .filter((view) => view.dir === HOUSE)
    .map((view) => [view.colourway ?? HOUSE, view]),
);

const differences = [];
const differ = (table, row, theme, inGuide, inTokens) =>
  differences.push(
    `${table} | ${row} | ${theme} | guide: ${inGuide} | tokens: ${inTokens}`,
  );
const counts = { values: 0, figures: 0 };

const cellsOf = (line) =>
  line
    .split("|")
    .slice(1, -1)
    .map((cell) => cell.trim());

// The rows of the table that has all these columns, with the cells in the
// order of `columns`.
function rowsOf(table, columns) {
  const start = guide.findIndex((line) => {
    const cells = cellsOf(line);
    return columns.every((column) => cells.includes(column));
  });
  if (start < 0) {
    console.error(
      `${table}: the guide has no table with the columns ${columns.join(", ")}`,
    );
    process.exit(1);
  }
  const at = columns.map((column) => cellsOf(guide[start]).indexOf(column));
  const rows = [];
  for (const line of guide.slice(start + 2)) {
    if (!line.startsWith("|")) break;
    const cells = cellsOf(line);
    rows.push(at.map((i) => cells[i] ?? ""));
  }
  return rows;
}

function checkHouse() {
  const table = "House layer";
  const view = views[HOUSE];
  const seen = new Set();
  for (const [label, token, ...cells] of rowsOf(table, [
    "Role",
    "Token",
    "Light",
    "Dark",
  ])) {
    const role = token.replaceAll("`", "");
    const row = `${label} (${role})`;
    seen.add(role);
    THEMES.forEach((theme, i) => {
      const want = view[theme][role];
      const [, value, figure] =
        cells[i].match(/^`(#[0-9a-f]{6})`(?: \((\d+\.\d):1\))?$/) ?? [];
      counts.values += 1;
      if (!want || value !== want)
        differ(table, row, theme, value ?? `"${cells[i]}"`, want ?? "no role");
      if (!want || !figure) return;
      counts.figures += 1;
      // The token has the value that the row must show, so a wrong value does
      // not also report its figure.
      const measured = contrast(want, view[theme].ground).toFixed(1);
      if (figure !== measured)
        differ(table, row, theme, `${figure}:1`, `${measured}:1`);
    });
  }
  for (const role of HOUSE_ROLES)
    if (!seen.has(role))
      differ(
        table,
        role,
        THEMES.join(" / "),
        "no row",
        THEMES.map((theme) => view[theme][role]).join(" / "),
      );
}

function checkColourways() {
  const table = "Colourways";
  const seen = new Set();
  for (const [label, ...cells] of rowsOf(table, [
    "Colourway",
    "Focal (light / dark)",
    "Comparison (light / dark)",
    "Third (light / dark)",
  ])) {
    const way = label.split(" ")[0].toLowerCase();
    seen.add(way);
    FILLS.forEach((role, i) => {
      // A colour name can stand before the two values.
      const pair = cells[i].match(
        /^[^`]*`(#[0-9a-f]{6})` \/ `(#[0-9a-f]{6})`$/,
      );
      THEMES.forEach((theme, j) => {
        const want = views[way]?.[theme][role];
        const value = pair?.[j + 1];
        counts.values += 1;
        if (!want || value !== want)
          differ(
            table,
            `${label} (${role})`,
            theme,
            value ?? `"${cells[i]}"`,
            want ?? "no colourway",
          );
      });
    });
  }
  for (const [way, view] of Object.entries(views))
    if (!seen.has(way))
      differ(
        table,
        way,
        THEMES.join(" / "),
        "no row",
        THEMES.map((theme) =>
          FILLS.map((role) => view[theme][role]).join(" "),
        ).join(" / "),
      );
}

checkHouse();
checkColourways();
if (differences.length) {
  console.error(differences.join("\n"));
  console.error(
    `Differences between docs/visuals.md and the tokens: ${differences.length}. Change the guide, or change seed.json and run the tools.`,
  );
  process.exit(1);
}
console.log(
  `docs/visuals.md agrees with the tokens: ${counts.values} values and ${counts.figures} contrast figures`,
);
