// The gates as data: `check(view)` returns one record per measurement.
// A view is one direction, or one of its colourways, with a light and a dark
// role map. gates.mjs prints the records; solve.mjs repairs the failures.
import {
  contrast,
  distance,
  hexToLch,
  hueGap,
  inArc,
  mix,
  overprint,
  VISIONS,
} from "./colour.mjs";

export const THEMES = ["light", "dark"];
export const TINTS = {
  tintFocal: "focal",
  tintComparison: "comparison",
  tintThird: "third",
};
export const TINT_SHARE = 0.08;
export const FILLS = ["focal", "comparison", "third"];
// The marks that focal must stand out from (gate 13).
export const LADDER = ["context", "edge", "hairline"];

export const tintsOf = (roles) =>
  Object.fromEntries(
    Object.entries(TINTS).map(([tint, hue]) => [
      tint,
      mix(roles.ground, roles[hue], TINT_SHARE),
    ]),
  );

// A direction that sets `overprint` in the seed draws the part of a column
// that two series share in this colour. The step is in OKLCH lightness.
export const OVERPRINT = { light: 0.13, dark: 0.15, chroma: 0.22 };
export const overprintOf = (roles, theme) =>
  overprint(roles.focal, roles.comparison, OVERPRINT[theme], OVERPRINT.chroma);

// One view for each direction, and one for each of its colourways.
export function viewsOf(tokens) {
  return Object.entries(tokens.directions).flatMap(([dir, d]) => {
    const base = {
      id: dir,
      dir,
      overprint: d.overprint,
      light: d.light,
      dark: d.dark,
    };
    const ways = Object.entries(d.colourways ?? {}).map(([colourway, c]) => ({
      id: `${dir}/${colourway}`,
      dir,
      colourway,
      overprint: d.overprint,
      light: { ...d.light, ...c.light },
      dark: { ...d.dark, ...c.dark },
    }));
    return [base, ...ways];
  });
}

export const GATES = {
  1: "Text ink on ground, surface, band",
  2: "Line and focus ring",
  3: "Status words",
  4: "Data fills",
  5: "Text on hue, action and highlight planes",
  6: "Text on the inverse plane",
  7: "Separation of focal and comparison",
  8: "Focal clarity",
  9: "Hue rule",
  10: "Constancy across themes",
  11: "Text on tints",
  12: "Overprint of focal and comparison",
  13: "Hierarchy: focal stands out most",
  14: "Context marks",
  15: "The interface is ink",
};

const PLANES = [
  ["onFocal", "focal", 4.5, 4.5],
  ["onComparison", "comparison", 4.5, 4.5],
  ["onThird", "third", 4.5, 4.5],
  ["onAction", "action", 4.5, 4.5],
  ["onHighlight", "highlight", 4.5, 7],
];

// Record: { view, theme, gate, name, roles, value, min, over, max, target,
// status }. A value may equal `min`, and it must be greater than `over`.
// status: pass | fail (hard) | warn (under a target) | exception | info
export function check(view) {
  const out = [];
  for (const theme of THEMES) {
    const t = view[theme];
    const add = (gate, name, roles, value, rule = {}) => {
      const low =
        (rule.min !== undefined && value < rule.min) ||
        (rule.over !== undefined && value <= rule.over);
      const high = rule.max !== undefined && value > rule.max;
      const status =
        rule.min === undefined &&
        rule.over === undefined &&
        rule.max === undefined &&
        rule.target === undefined
          ? "info"
          : low || high
            ? "fail"
            : rule.target !== undefined && value < rule.target
              ? "warn"
              : "pass";
      out.push({
        view: view.id,
        theme,
        gate,
        name,
        roles,
        value,
        ...rule,
        status,
      });
    };
    const on = (gate, role, grounds, min) => {
      for (const g of grounds)
        add(gate, `${role} on ${g}`, [role, g], contrast(t[role], t[g]), {
          min,
        });
    };

    on(1, "ink", ["ground", "surface", "band"], 7);
    on(1, "ink2", ["ground", "surface", "band"], 5);
    on(2, "line", ["ground", "surface"], 3);
    on(2, "focus", ["ground", "surface"], 3);
    for (const role of ["good", "bad", "warn"])
      on(3, role, ["ground", "surface"], 4.5);
    for (const role of FILLS) {
      on(4, role, ["ground", "surface"], 3);
      on(4, role, ["band"], undefined);
    }
    for (const [text, plane, min, target] of PLANES)
      add(
        5,
        `${text} on ${plane}`,
        [text, plane],
        contrast(t[text], t[plane]),
        { min, target },
      );
    on(6, "onInverse", ["inverse"], 7);
    on(6, "onInverse2", ["inverse"], 4.5);

    for (const v of VISIONS)
      add(
        7,
        `focal to comparison, ${v}`,
        ["focal", "comparison"],
        distance(t.focal, t.comparison, v),
        {
          min: 0.1,
          target: v === "normal" ? 0.14 : undefined,
        },
      );
    for (const v of VISIONS) {
      const [near, d] = ["focal", "comparison"]
        .map((r) => [r, distance(t.third, t[r], v)])
        .sort((a, b) => a[1] - b[1])[0];
      add(7, `third to nearest, ${v}`, ["third"], d, { target: 0.04, near });
    }

    const lch = Object.fromEntries(FILLS.map((r) => [r, hexToLch(t[r])]));
    add(8, "focal to ink", ["focal", "ink"], distance(t.focal, t.ink), {
      min: 0.1,
    });
    add(8, "focal chroma", ["focal"], lch.focal[1], { min: 0.08 });

    // Gate 9 never fails: a hue outside its arc is a stated exception.
    for (const role of FILLS) {
      const h = lch[role][2];
      const ok = role === "focal" ? inArc(h, 345, 62) : inArc(h, 150, 335);
      const note = ok
        ? ""
        : inArc(h, 62, 150)
          ? "in the yellow band 62-150"
          : role === "focal"
            ? "outside 345-62"
            : "outside 150-335";
      out.push({
        view: view.id,
        theme,
        gate: 9,
        name: `${role} hue`,
        roles: [role],
        value: h,
        note,
        status: ok ? "pass" : "exception",
      });
    }
    for (const role of FILLS) {
      const gap = hueGap(
        hexToLch(view.light[role])[2],
        hexToLch(view.dark[role])[2],
      );
      add(10, `${role} hue, light to dark`, [role], gap, { max: 20 });
    }

    for (const [tint, hex] of Object.entries(tintsOf(t)))
      for (const [role, min] of [
        ["ink", 7],
        ["ink2", 5],
        ["good", 4.5],
        ["bad", 4.5],
        ["warn", 4.5],
      ])
        add(
          11,
          `${role} on ${tint}`,
          [role, TINTS[tint]],
          contrast(t[role], hex),
          { min },
        );

    // Gate 12 measures the rule, so it also reads a seed that has no value yet.
    if (view.overprint) {
      const over = overprintOf(t, theme);
      for (const role of ["focal", "comparison"])
        for (const v of VISIONS)
          add(
            12,
            `to ${role}, ${v}`,
            ["overprint", role],
            distance(over, t[role], v),
            { min: 0.1 },
          );
      add(12, "to third", ["overprint", "third"], distance(over, t.third));
      add(
        12,
        "on surface",
        ["overprint", "surface"],
        contrast(over, t.surface),
      );
    }

    // The solver repairs nothing for gates 13 to 15: a failure stops solve.mjs.
    for (const g of ["ground", "surface"]) {
      const focal = distance(t.focal, t[g]);
      add(13, `focal to ${g}`, ["focal", g], focal);
      for (const r of LADDER)
        add(
          13,
          `focal over ${r} on ${g}`,
          ["focal", r, g],
          focal - distance(t[r], t[g]),
          { over: 0 },
        );
    }
    on(14, "context", ["ground", "surface"], 3);
    on(14, "context", ["band"], undefined);
    for (const role of ["action", "select", "focus"])
      add(15, `${role} to ink`, [role, "ink"], distance(t[role], t.ink), {
        max: 0,
      });
  }
  return out;
}

// Soft gates: one summary per view and theme. They never fail a run.
export function soft(view) {
  return THEMES.map((theme) => {
    const t = view[theme];
    const cr = (r) => contrast(t[r], t.ground);
    return {
      view: view.id,
      theme,
      wcag: {
        focal: cr("focal"),
        context: cr("context"),
        edge: cr("edge"),
        hairline: cr("hairline"),
      },
      wcagPass: LADDER.every((r) => cr("focal") > cr(r)),
      focalToBad: distance(t.focal, t.bad),
      inkGap: cr("ink") - cr("ink2"),
      ink: cr("ink"),
      ink2: cr("ink2"),
      select: Math.min(
        contrast(t.select, t.ground),
        contrast(t.select, t.surface),
      ),
      action: Math.min(
        contrast(t.action, t.ground),
        contrast(t.action, t.surface),
      ),
    };
  });
}
