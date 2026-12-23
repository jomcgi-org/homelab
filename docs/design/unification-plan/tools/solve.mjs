// Tunes the seed colours until every hard gate passes, with the fewest and
// smallest moves. Always starts from the seed file, so a run is repeatable.
//   node tools/solve.mjs [seed.json] [tokens.json]
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { contrast, distance } from "./colour.mjs";
import { check, overprintOf, THEMES, tintsOf, viewsOf } from "./checks.mjs";
import { nearest as search, textOn, withRole } from "./search.mjs";

const here = path.dirname(fileURLToPath(import.meta.url));
const [seedPath = path.join(here, "../showcase-src/seed-tokens.json"), outPath = path.join(here, "../tokens/tokens.json")] =
  process.argv.slice(2);

// Owner-approved values (docs/visuals.md). The solver never moves them.
const FROZEN = new Set(["ink", "plate"]);
// Listed colourway values to use in place of a near-miss seed, if they pass.
const PREFER = {
  manual: {
    light: { focal: "#f85c31", comparison: "#2c82e1", third: "#9148ac" },
    dark: { focal: "#f99175", comparison: "#62a4f4", third: "#af6cc9" },
  },
};
const PLANES = { onFocal: "focal", onComparison: "comparison", onThird: "third", onAction: "action", onHighlight: "highlight" };
// Interface roles that repeat a data hue in the seed keep following it.
const FOLLOWERS = ["select", "focus"];

const fails = (view, theme, role, gates) =>
  check(view).some((r) => r.status === "fail" && r.theme === theme && r.roles.includes(role) && gates.includes(r.gate));

const HUE_GATES = [1, 2, 3, 4, 6, 7, 8, 10];
const nearest = (view, theme, role) =>
  search(view, theme, role, (v) => !fails(v, theme, role, HUE_GATES));

function solveDirection(id, d) {
  const changes = [];
  const cur = { id, dir: id, light: { ...d.light }, dark: { ...d.dark } };
  const set = (theme, role, final, why) => {
    const seed = d[theme][role];
    if (final === cur[theme][role]) return;
    cur[theme][role] = final;
    changes.push({ role, theme, seed, final, deltaE: +distance(seed, final).toFixed(4), why });
  };

  if (!FROZEN.has(id)) {
    for (const theme of THEMES) {
      for (const [role, hex] of Object.entries(PREFER[id]?.[theme] ?? {}))
        if (!fails(withRole(cur, theme, role, hex), theme, role, HUE_GATES)) set(theme, role, hex, "listed Peach value from docs/visuals.md");
      for (const role of Object.keys(d[theme]).filter((r) => !PLANES[r])) {
        if (!fails(cur, theme, role, HUE_GATES.filter((g) => g !== 7))) continue;
        const hit = nearest(cur, theme, role);
        if (!hit) throw new Error(`${id} ${theme}: no value for ${role} passes`);
        set(theme, role, hit.hex, "contrast floor");
      }
      if (fails(cur, theme, "focal", [7])) {
        const options = ["focal", "comparison"].map((r) => nearest(cur, theme, r)).filter(Boolean);
        if (!options.length) throw new Error(`${id} ${theme}: no single move separates focal and comparison`);
        // Fewest values first (a move can drag followers and plane text), then distance.
        const dragged = ({ role, hex }) => {
          const text = Object.keys(PLANES).find((t) => PLANES[t] === role);
          return FOLLOWERS.filter((f) => d[theme][f] === d[theme][role]).length + (contrast(cur[theme][text], hex) < 4.5 ? 1 : 0);
        };
        const pick = options.sort((a, b) => dragged(a) - dragged(b) || a.deltaE - b.deltaE)[0];
        const worst = check(cur).filter((r) => r.theme === theme && r.gate === 7 && r.status === "fail").sort((a, b) => a.value - b.value)[0];
        set(theme, pick.role, pick.hex, `${worst.name} was ${worst.value.toFixed(3)}, floor 0.10`);
        for (const f of FOLLOWERS)
          if (d[theme][f] === d[theme][pick.role]) set(theme, f, pick.hex, `follows ${pick.role}, as in the seed`);
      }
    }
  }
  const repairText = (theme, roles, record) => {
    for (const [text, plane] of Object.entries(PLANES)) {
      if (contrast(roles[text], roles[plane]) >= 4.5) continue;
      record(text, textOn(roles[plane], roles), `was ${contrast(roles[text], roles[plane]).toFixed(2)}:1 on ${plane}`);
    }
  };
  for (const theme of THEMES) repairText(theme, cur[theme], (role, hex, why) => set(theme, role, hex, why));

  const derived = (roles, theme) => ({ ...tintsOf(roles), ...(d.overprint && { overprint: overprintOf(roles, theme) }) });
  const out = { ...d };
  for (const theme of THEMES) out[theme] = { ...cur[theme], ...derived(cur[theme], theme) };
  if (d.colourways) {
    out.colourways = {};
    for (const [name, c] of Object.entries(d.colourways)) {
      out.colourways[name] = {};
      for (const theme of THEMES) {
        const roles = { ...cur[theme], ...c[theme] };
        repairText(theme, roles, (role, hex, why) => {
          changes.push({ role, theme, colourway: name, seed: roles[role], final: hex, deltaE: +distance(roles[role], hex).toFixed(4), why: `${why}; seed inherited from the base block` });
          roles[role] = hex;
        });
        const { onFocal, onComparison, onThird } = roles;
        out.colourways[name][theme] = { ...c[theme], onFocal, onComparison, onThird, ...derived(roles, theme) };
      }
    }
  }
  out.changes = changes;
  return out;
}

const seed = JSON.parse(fs.readFileSync(seedPath, "utf8"));
const previous = fs.existsSync(outPath) ? JSON.parse(fs.readFileSync(outPath, "utf8")) : { revision: 0 };
const next = {
  schema: "tokens-1",
  revision: previous.revision,
  about: "Verified colour roles for the ten directions. Generated by tools/solve.mjs from showcase-src/seed-tokens.json; do not edit by hand. tint* roles are the hue mixed at 8% over ground in sRGB. Each direction lists its changes from the seed (deltaE is OKLab distance).",
  roles: {
    ...seed.roles,
    tintFocal: "focal at 8% over ground; a ground for text",
    tintComparison: "comparison at 8% over ground; a ground for text",
    tintThird: "third at 8% over ground; a ground for text",
    overprint: "focal and comparison printed one over the other: the hue between them, darker than both; the fill of the part of a column that the two series share. Only in a direction that sets overprint",
  },
  directions: Object.fromEntries(Object.entries(seed.directions).map(([id, d]) => [id, solveDirection(id, d)])),
};

const failures = viewsOf(next).flatMap(check).filter((r) => r.status === "fail");
for (const f of failures) console.error(`FAIL ${f.view} ${f.theme} gate ${f.gate} ${f.name} ${f.value.toFixed(3)}`);
if (failures.length) process.exit(1);

// The revision moves only when the content does.
if (JSON.stringify(next) === JSON.stringify(previous)) {
  console.log(`tokens unchanged at revision ${next.revision}`);
} else {
  next.revision += 1;
  fs.mkdirSync(path.dirname(outPath), { recursive: true });
  fs.writeFileSync(outPath, JSON.stringify(next, null, 1) + "\n");
  console.log(`wrote tokens revision ${next.revision}`);
}
for (const [id, d] of Object.entries(next.directions))
  for (const c of d.changes) console.log(`  ${id}${c.colourway ? "/" + c.colourway : ""} ${c.theme} ${c.role} ${c.seed} -> ${c.final} dE ${c.deltaE} (${c.why})`);
