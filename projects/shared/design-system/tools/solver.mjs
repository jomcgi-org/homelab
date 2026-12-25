// The repair of one direction: tunes its seed colours until every hard gate
// passes, with the fewest and smallest moves. solve.mjs runs it for a file.
import { contrast, distance } from "./colour.mjs";
import { check, overprintOf, THEMES, tintsOf } from "./checks.mjs";
import { nearest as search, textOn } from "./search.mjs";

const PLANES = {
  onFocal: "focal",
  onComparison: "comparison",
  onThird: "third",
  onAction: "action",
  onHighlight: "highlight",
};
const failing = (view, theme, gates) =>
  check(view).filter(
    (r) => r.status === "fail" && r.theme === theme && gates.includes(r.gate),
  );
// A candidate value is good when no failing measurement names its role.
const fails = (view, theme, role, gates) =>
  failing(view, theme, gates).some((r) => r.roles.includes(role));
// A record names its subject first: "line on ground" measures `line`. The
// solver moves the subject of a failing measurement and never the ground
// under it, so `ground`, `surface`, `band` and `inverse` are fixed inputs.
const failsAsSubject = (view, theme, role, gates) =>
  failing(view, theme, gates).some((r) => r.roles[0] === role);

// Gates 11 to 15 are not here on purpose. A failure there needs a person, so
// solve.mjs prints it and stops.
const HUE_GATES = [1, 2, 3, 4, 6, 7, 8, 10];
const nearest = (view, theme, role) =>
  search(view, theme, role, (v) => !fails(v, theme, role, HUE_GATES));

export function solveDirection(id, d) {
  const changes = [];
  const cur = { id, dir: id, light: { ...d.light }, dark: { ...d.dark } };
  const set = (theme, role, final, why) => {
    const seed = d[theme][role];
    if (final === cur[theme][role]) return;
    cur[theme][role] = final;
    changes.push({
      role,
      theme,
      seed,
      final,
      deltaE: +distance(seed, final).toFixed(4),
      why,
    });
  };

  for (const theme of THEMES) {
    for (const role of Object.keys(d[theme]).filter((r) => !PLANES[r])) {
      if (
        !failsAsSubject(
          cur,
          theme,
          role,
          HUE_GATES.filter((g) => g !== 7),
        )
      )
        continue;
      const hit = nearest(cur, theme, role);
      if (!hit) throw new Error(`${id} ${theme}: no value for ${role} passes`);
      set(theme, role, hit.hex, "contrast floor");
    }
    if (fails(cur, theme, "focal", [7])) {
      const options = ["focal", "comparison"]
        .map((r) => nearest(cur, theme, r))
        .filter(Boolean);
      if (!options.length)
        throw new Error(
          `${id} ${theme}: no single move separates focal and comparison`,
        );
      // Fewest values first (a move can drag its plane text), then distance.
      const dragged = ({ role, hex }) => {
        const text = Object.keys(PLANES).find((t) => PLANES[t] === role);
        return contrast(cur[theme][text], hex) < 4.5 ? 1 : 0;
      };
      const pick = options.sort(
        (a, b) => dragged(a) - dragged(b) || a.deltaE - b.deltaE,
      )[0];
      const worst = check(cur)
        .filter((r) => r.theme === theme && r.gate === 7 && r.status === "fail")
        .sort((a, b) => a.value - b.value)[0];
      set(
        theme,
        pick.role,
        pick.hex,
        `${worst.name} was ${worst.value.toFixed(3)}, floor 0.10`,
      );
    }
  }
  const repairText = (theme, roles, record) => {
    for (const [text, plane] of Object.entries(PLANES)) {
      if (contrast(roles[text], roles[plane]) >= 4.5) continue;
      record(
        text,
        textOn(roles[plane], roles),
        `was ${contrast(roles[text], roles[plane]).toFixed(2)}:1 on ${plane}`,
      );
    }
  };
  for (const theme of THEMES)
    repairText(theme, cur[theme], (role, hex, why) =>
      set(theme, role, hex, why),
    );

  const derived = (roles, theme) => ({
    ...tintsOf(roles),
    ...(d.overprint && { overprint: overprintOf(roles, theme) }),
  });
  const out = { ...d };
  for (const theme of THEMES)
    out[theme] = { ...cur[theme], ...derived(cur[theme], theme) };
  if (d.colourways) {
    out.colourways = {};
    for (const [name, c] of Object.entries(d.colourways)) {
      out.colourways[name] = {};
      for (const theme of THEMES) {
        const roles = { ...cur[theme], ...c[theme] };
        repairText(theme, roles, (role, hex, why) => {
          changes.push({
            role,
            theme,
            colourway: name,
            seed: roles[role],
            final: hex,
            deltaE: +distance(roles[role], hex).toFixed(4),
            why: `${why}; seed inherited from the base block`,
          });
          roles[role] = hex;
        });
        const { onFocal, onComparison, onThird } = roles;
        out.colourways[name][theme] = {
          ...c[theme],
          onFocal,
          onComparison,
          onThird,
          ...derived(roles, theme),
        };
      }
    }
  }
  out.changes = changes;
  return out;
}
