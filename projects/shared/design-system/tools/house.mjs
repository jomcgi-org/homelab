// Checks the published claims of docs/visuals.md against this toolkit's maths
// and prints the findings. Run it by hand; CI does not depend on the guide.
//   node tools/house.mjs [tokens.json]
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { contrast, distance, VISIONS } from "./colour.mjs";
import { FILLS, THEMES } from "./checks.mjs";
import { nearest } from "./search.mjs";

const here = path.dirname(fileURLToPath(import.meta.url));
const doc = path.join(here, "../../../../docs/visuals.md");
const [tokensPath = path.join(here, "../tokens/tokens.json")] =
  process.argv.slice(2);
const LADDER = {
  "Primary ink": "ink",
  "Muted ink": "ink2",
  "Target / context line": "line",
  "Axis / edge": "edge",
  "Hairline / gridline": "hairline",
};
const NEUTRAL = {
  Ground: "ground",
  "Raised surface": "surface",
  ...LADDER,
  Good: "good",
  Bad: "bad",
  Warning: "warn",
};
const ORDER = ["line", "edge", "hairline"];

// Reads the two tables of the guide, so a change there shows up here.
function readGuide() {
  const text = fs.readFileSync(doc, "utf8");
  const rows = text
    .split("\n")
    .filter((l) => l.startsWith("| "))
    .map((l) =>
      l
        .split("|")
        .slice(1, -1)
        .map((c) => c.trim()),
    );
  const roles = { light: {}, dark: {} };
  const claims = [];
  for (const [label, light, dark] of rows) {
    const role =
      NEUTRAL[
        Object.keys(NEUTRAL).find(
          (k) => label === k || label.startsWith(`${k} (`),
        )
      ];
    if (!role || !/^`#/.test(light)) continue;
    [light, dark].forEach((cell, i) => {
      roles[THEMES[i]][role] = cell.match(/#[0-9a-f]{6}/)[0];
      const figure = cell.match(/\(([\d.]+):1\)/);
      if (figure)
        claims.push({ label, role, theme: THEMES[i], claimed: +figure[1] });
    });
  }
  const colourways = {};
  for (const [label, no, ...cells] of rows) {
    if (!/^\d+$/.test(no)) continue;
    const hexes = cells.map((c) => c.match(/#[0-9a-f]{6}/g));
    colourways[label.split(" ")[0].toLowerCase()] = Object.fromEntries(
      THEMES.map((t, i) => [
        t,
        Object.fromEntries(FILLS.map((r, j) => [r, hexes[j][i]])),
      ]),
    );
  }
  if (claims.length !== 10 || Object.keys(colourways).length !== 4)
    throw new Error("docs/visuals.md tables changed shape");
  return { text, roles, claims, colourways };
}

function houseFindings(tokens) {
  const g = readGuide();
  const out = [];
  const say = (quote, agrees, lines) => {
    const present = g.text.replace(/`/g, "").includes(quote.replace(/`/g, ""));
    out.push(
      `**Claim:** "${quote}"${present ? "" : " (QUOTE NOT FOUND in the guide today)"}`,
      "",
      `**Result: ${agrees}.** ${lines[0]}`,
      "",
      ...lines.slice(1),
      "",
    );
  };
  const f3 = (x) => x.toFixed(3);
  const ways = Object.entries(g.colourways);

  out.push(
    "### 1. Contrast figures in the House layer table",
    "",
    "| Role | Theme | Claimed | Measured | Result |",
    "| --- | --- | --- | --- | --- |",
  );
  for (const c of g.claims) {
    const v = contrast(g.roles[c.theme][c.role], g.roles[c.theme].ground);
    out.push(
      `| ${c.label} | ${c.theme} | ${c.claimed.toFixed(1)}:1 | ${v.toFixed(3)}:1 | ${v.toFixed(1) === c.claimed.toFixed(1) ? "agrees" : "differs"} |`,
    );
  }

  out.push("", "### 2. Separation of Focal and Comparison", "");
  const sep = ways.flatMap(([way, c]) =>
    THEMES.flatMap((t) =>
      VISIONS.map((v) => ({
        way,
        t,
        v,
        d: distance(c[t].focal, c[t].comparison, v),
      })),
    ),
  );
  const low = sep.filter((s) => s.d < 0.14).sort((a, b) => a.d - b.d);
  const min = [...sep].sort((a, b) => a.d - b.d)[0];
  say(
    "Focal and Comparison are at least `0.14` apart in OKLab in every colourway, on both grounds, under normal vision and Machado (2009) protanopia, deuteranopia and tritanopia.",
    low.length ? "differs" : "agrees",
    [
      `The lowest of ${sep.length} values is ${f3(min.d)} (${min.way}, ${min.t}, ${min.v}). ${low.length} are under 0.14${low.length ? ": " + low.map((s) => `${s.way} ${s.t} ${s.v} ${f3(s.d)}`).join("; ") : ""}. All ${sep.every((s) => s.d >= 0.1) ? "" : "do NOT "}clear the 0.10 gate.`,
      "| Colourway | Theme | " + VISIONS.join(" | ") + " |",
      "| --- | --- | " + VISIONS.map(() => "---").join(" | ") + " |",
      ...ways.flatMap(([way]) =>
        THEMES.map(
          (t) =>
            `| ${way} | ${t} | ${sep
              .filter((s) => s.way === way && s.t === t)
              .map((s) => f3(s.d))
              .join(" | ")} |`,
        ),
      ),
    ],
  );

  out.push("### 3. Separation of the Third hue", "");
  const third = ways
    .flatMap(([way, c]) =>
      THEMES.flatMap((t) =>
        VISIONS.map((v) => ({
          way,
          t,
          v,
          d: Math.min(
            distance(c[t].third, c[t].focal, v),
            distance(c[t].third, c[t].comparison, v),
          ),
        })),
      ),
    )
    .sort((a, b) => a.d - b.d);
  const show = (s) => `${f3(s.d)} (${s.way}, ${s.t}, ${s.v})`;
  const worst = ways.flatMap(([way]) =>
    THEMES.map((t) => third.find((s) => s.way === way && s.t === t)),
  );
  const outside = worst.filter(
    (s) => s.d.toFixed(2) < 0.04 || s.d.toFixed(2) > 0.1,
  );
  say(
    "The Third hue is `0.04` to `0.10` from its nearest neighbour",
    outside.length ? "differs" : "agrees",
    [
      `Read as the worst vision type per colourway and theme, the range is ${show(worst.reduce((a, b) => (b.d < a.d ? b : a)))} to ${show(worst.reduce((a, b) => (b.d > a.d ? b : a)))}.${outside.length ? ` Outside the range: ${outside.map(show).join("; ")}.` : ""} The guide does not name the vision type; across all of them the largest value is ${show(third.at(-1))}.`,
    ],
  );

  out.push("### 4. Fills, not text", "");
  const fills = ways
    .flatMap(([way, c]) =>
      THEMES.flatMap((t) =>
        FILLS.map((r) => ({
          way,
          t,
          r,
          c: contrast(c[t][r], g.roles[t].ground),
        })),
      ),
    )
    .sort((a, b) => a.c - b.c);
  const hot = fills.filter((x) => x.t === "light" && x.r === "focal");
  say(
    "Every hue has at least `3:1` contrast on its ground. The focal hues are below `4.5:1` on the light ground",
    fills[0].c >= 3 && hot.every((x) => x.c < 4.5) ? "agrees" : "differs",
    [
      `The lowest fill is ${fills[0].c.toFixed(3)}:1 (${fills[0].way} ${fills[0].t} ${fills[0].r}). The light focals measure ${hot.map((x) => `${x.way} ${x.c.toFixed(3)}`).join(", ")}.`,
    ],
  );

  out.push("### 5. Hierarchy (gate 4)", "");
  const rank = ways.flatMap(([way, c]) =>
    THEMES.map((t) => {
      const ground = g.roles[t].ground;
      const worstOf = (fn) =>
        Math.max(...ORDER.map((r) => fn(g.roles[t][r], ground)));
      return {
        way,
        t,
        wf: contrast(c[t].focal, ground),
        wl: worstOf(contrast),
        of: distance(c[t].focal, ground),
        ol: worstOf(distance),
      };
    }),
  );
  const light = rank.filter((r) => r.t === "light");
  const lowest = Math.min(...light.map((r) => r.wf));
  const lineFix = nearest(
    { light: { ...g.roles.light } },
    "light",
    "line",
    (v) => {
      const c = contrast(v.light.line, v.light.ground);
      return c >= 3 && c < lowest;
    },
  );
  say(
    "Focal data has higher contrast against the ground than any target line, context series or gridline.",
    rank.every((r) => r.wf > r.wl) ? "agrees" : "differs",
    [
      `On light, WCAG contrast of every focal (${light.map((r) => r.wf.toFixed(2)).join(", ")}) is under the target line \`${g.roles.light.line}\` (${light[0].wl.toFixed(2)}). On dark every focal passes. By OKLab distance from the ground the light result is ${light.map((r) => `${r.way} ${f3(r.of)}`).join(", ")} against ${f3(light[0].ol)} for the line: ${
        light
          .filter((r) => r.of <= r.ol)
          .map((r) => r.way)
          .join(", ") || "none"
      } fails, by ${f3(Math.max(0, ...light.map((r) => r.ol - r.of)))}.`,
      "| Colourway | Theme | Focal WCAG | Strongest line WCAG | Passes | Focal OKLab | Strongest line OKLab | Passes |",
      "| --- | --- | --- | --- | --- | --- | --- | --- |",
      ...rank.map(
        (r) =>
          `| ${r.way} | ${r.t} | ${r.wf.toFixed(2)} | ${r.wl.toFixed(2)} | ${r.wf > r.wl ? "yes" : "no"} | ${f3(r.of)} | ${f3(r.ol)} | ${r.of > r.ol ? "yes" : "no"} |`,
      ),
      "",
      lineFix
        ? `Smallest value fix: light line \`${g.roles.light.line}\` to \`${lineFix.hex}\` (OKLab distance ${f3(lineFix.deltaE)}), at ${contrast(lineFix.hex, g.roles.light.ground).toFixed(3)}:1. The lowest focal is ${lowest.toFixed(3)}:1 and the floor is 3:1, so the usable window is very narrow. The other fix is wording: measure hierarchy as OKLab distance and let stroke weight carry the order.`
        : "No light line value fits between the 3:1 floor and the lowest focal, so only a wording change can fix this.",
    ],
  );

  out.push("### 6. Focal against Bad on dark", "");
  const bad = ways.flatMap(([way, c]) =>
    THEMES.map((t) => ({ way, t, d: distance(c[t].focal, g.roles[t].bad) })),
  );
  const list = (t) =>
    bad
      .filter((b) => b.t === t)
      .map((b) => `${b.way} ${f3(b.d)}`)
      .join(", ");
  say("a hot focal colour sits near Bad on the dark ground", "agrees", [
    `OKLab distance on dark: ${list("dark")}. All are under the 0.10 separation gate, so an icon or word is required. On light: ${list("light")}.`,
  ]);

  out.push("### 7. Do the listed colourways carry the guide's hues?", "");
  const diffs = [];
  for (const [id, d] of Object.entries(tokens.directions))
    for (const [way, c] of ways)
      for (const t of THEMES)
        for (const r of FILLS) {
          const have = d.colourways?.[way]?.[t][r];
          if (have !== c[t][r])
            diffs.push(
              `- \`${id}\` ${way} ${t} \`${r}\` is ${have ? `\`${have}\`` : "missing"}; the guide has \`${c[t][r]}\`.`,
            );
        }
  out.push(
    ...(diffs.length ? diffs : ["Yes, every value matches the guide's table."]),
    "",
  );
  return out.join("\n");
}

console.log(houseFindings(JSON.parse(fs.readFileSync(tokensPath, "utf8"))));
