// Writes a short token table for each direction into 02-aesthetic-directions.md,
// between `<!-- tokens:<id>:begin -->` and `<!-- tokens:<id>:end -->`.
// Source: tokens/tokens.json. Run again after any token change.
import { readFileSync, writeFileSync } from "node:fs";
import { contrast, hexToLch } from "./colour.mjs";

const here = new URL("..", import.meta.url).pathname;
const tokens = JSON.parse(readFileSync(here + "tokens/tokens.json", "utf8"));
const docPath = here + "02-aesthetic-directions.md";
let doc = readFileSync(docPath, "utf8");

const ratio = (a, b) => `${contrast(a, b).toFixed(1)}:1`;
const hue = (hex) => `${Math.round(hexToLch(hex)[2])}°`;
const cell = (t, role, on = "ground") =>
  on ? `\`${t[role]}\` ${ratio(t[role], t[on])}` : `\`${t[role]}\``;

const ROWS = [
  ["Ground", "ground", null, "The page"],
  ["Surface", "surface", null, "Panels and controls"],
  ["Band", "band", null, "Header strips, wells, zebra bars"],
  ["Ink", "ink", "ground", "Text and the interface"],
  ["Secondary ink", "ink2", "ground", "Labels and notes"],
  ["Line", "line", "ground", "Control edges, context series"],
  ["Hairline", "hairline", null, "Separators, gridlines"],
  ["Focal", "focal", "ground", "The series the claim is about"],
  ["Comparison", "comparison", "ground", "What the focal is measured against"],
  ["Third", "third", "ground", "One more named series"],
  ["Select", "select", "ground", "The current tab, row or step"],
  ["Focus", "focus", "ground", "The focus ring"],
  ["Inverse plane", "inverse", null, "Bands, readout glass"],
  ["Text on inverse", "onInverse", "inverse", "Text on that plane"],
];

function table(id) {
  const d = tokens.directions[id];
  const light = { ...d.light }, dark = { ...d.dark };
  const out = ["| Role | Light | Dark | Job |", "| --- | --- | --- | --- |"];
  for (const [name, role, on, job] of ROWS) {
    if (d.colourways && !d.colourwaysWhen && ["focal", "comparison", "third"].includes(role)) continue;
    out.push(`| ${name} | ${cell(light, role, on)} | ${cell(dark, role, on)} | ${job} |`);
  }
  const notes = [];
  if (d.colourways) {
    out.push("", "| Colourway | Focal | Comparison | Third |", "| --- | --- | --- | --- |");
    for (const [name, c] of Object.entries(d.colourways)) {
      const pair = (role) =>
        `\`${c.light[role]}\` ${ratio(c.light[role], light.ground)} / \`${c.dark[role]}\` ${ratio(c.dark[role], dark.ground)}`;
      out.push(`| ${name[0].toUpperCase()}${name.slice(1)} | ${pair("focal")} | ${pair("comparison")} | ${pair("third")} |`);
    }
    notes.push("Each colourway cell is light / dark. All four are the listed values.");
  }
  if (!d.colourways || d.colourwaysWhen) {
    notes.push(
      `Measured OKLCH hues, light / dark: focal ${hue(light.focal)} / ${hue(dark.focal)}, ` +
        `comparison ${hue(light.comparison)} / ${hue(dark.comparison)}, third ${hue(light.third)} / ${hue(dark.third)}.`,
    );
  }
  notes.push("A ratio is the contrast against the ground, or against the inverse plane for its text.");
  return [...out, "", notes.join(" ")].join("\n");
}

for (const id of Object.keys(tokens.directions)) {
  const begin = `<!-- tokens:${id}:begin -->`, end = `<!-- tokens:${id}:end -->`;
  if (!doc.includes(begin)) doc = doc.replace(`<!-- tokens:${id} -->`, `${begin}\n${end}`);
  const a = doc.indexOf(begin), b = doc.indexOf(end);
  if (a < 0 || b < 0) throw new Error(`no marker for ${id}`);
  doc = doc.slice(0, a + begin.length) + "\n" + table(id) + "\n" + doc.slice(b);
}
writeFileSync(docPath, doc);
console.log(`token tables written from revision ${tokens.revision}`);
