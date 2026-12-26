// Unit checks for colour.mjs, checks.mjs and search.mjs, for the names in the
// generated site palette, for the ramp of the focal hue, and for the contrast of
// the generated theme pairs.
//   node tools/selftest.mjs
import fs from "node:fs";
import * as c from "./colour.mjs";
import { check, OVERPRINT, overprintOf, tintsOf, viewsOf } from "./checks.mjs";
import { textOn } from "./search.mjs";
import { solveDirection } from "./solver.mjs";

let failed = 0;
let count = 0;
const ok = (name, pass, got) => {
  count += 1;
  if (pass) return;
  failed += 1;
  console.error(`FAIL ${name}: got ${JSON.stringify(got)}`);
};
const near = (name, got, want, tol) =>
  ok(
    name,
    [got].flat().every((x, i) => Math.abs(x - [want].flat()[i]) <= tol),
    got,
  );

// WCAG contrast
near("black on white", c.contrast("#000000", "#ffffff"), 21, 1e-9);
near("order does not matter", c.contrast("#ffffff", "#000000"), 21, 1e-9);
near("house ink", c.contrast("#16161a", "#fbfbfa"), 17.4, 0.05);
near("house muted ink", c.contrast("#63636b", "#fbfbfa"), 5.7, 0.05);
near("#767676 on white", c.contrast("#767676", "#ffffff"), 4.54, 0.005);

// OKLab reference values for the sRGB primaries (Ottosson 2020)
near("OKLab red", c.hexToLab("#ff0000"), [0.628, 0.225, 0.126], 5e-4);
near("OKLab green", c.hexToLab("#00ff00"), [0.866, -0.234, 0.179], 6e-4);
near("OKLab blue", c.hexToLab("#0000ff"), [0.452, -0.032, -0.312], 5e-4);
near("OKLab white", c.hexToLab("#ffffff"), [1, 0, 0], 1e-4);
near("OKLCH red hue", c.hexToLch("#ff0000")[2], 29.23, 0.02);
near("distance black to white", c.distance("#000000", "#ffffff"), 1, 1e-4);

// Round trips over a coarse cube
const steps = [0, 17, 64, 128, 200, 255];
const hex2 = (n) => n.toString(16).padStart(2, "0");
for (const r of steps)
  for (const g of steps)
    for (const b of steps) {
      const hex = `#${hex2(r)}${hex2(g)}${hex2(b)}`;
      const back = c.lchToHex(c.hexToLch(hex));
      const off = Math.max(
        ...c
          .hexToRgb(back)
          .map((x, i) => Math.abs(x - c.hexToRgb(hex)[i]) * 255),
      );
      ok(`round trip ${hex}`, off <= 1.01, back);
    }

// Gamut mapping keeps lightness and hue and lands in gamut
const [L, C, h] = c.fitChroma([0.7, 0.4, 150]);
ok("fitChroma keeps L and h", L === 0.7 && h === 150 && C < 0.4 && C > 0.1, [
  L,
  C,
  h,
]);
ok("fitChroma is in gamut", c.inGamut(c.labToLinear(c.lchToLab([L, C, h]))), C);

// Machado matrices: each row sums to 1, so greys stay grey
for (const [name, m] of Object.entries(c.MACHADO)) {
  for (const row of m)
    near(
      `${name} row sum`,
      row.reduce((a, b) => a + b),
      1,
      2e-6,
    );
  near(
    `${name} keeps greys apart as normal vision does`,
    c.distance("#333333", "#cccccc", name),
    c.distance("#333333", "#cccccc"),
    1e-4,
  );
}
ok(
  "protan and deutan bring red and green closer",
  ["protan", "deutan"].every(
    (v) =>
      c.distance("#d04030", "#409040", v) <
      0.7 * c.distance("#d04030", "#409040"),
  ),
);
ok(
  "tritan brings blue and green closer",
  c.distance("#0080c0", "#009080", "tritan") < c.distance("#0080c0", "#009080"),
);

// Hue helpers and mixing
near("hue gap wraps", c.hueGap(350, 10), 20, 1e-9);
ok(
  "hot arc wraps",
  c.inArc(350, 345, 62) &&
    c.inArc(10, 345, 62) &&
    !c.inArc(100, 345, 62) &&
    !c.inArc(340, 345, 62),
);
ok(
  "mix ends and middle",
  c.mix("#000000", "#ffffff", 0) === "#000000" &&
    c.mix("#000000", "#ffffff", 1) === "#ffffff" &&
    c.mix("#000000", "#ffffff", 0.5) === "#808080",
);

// The gates must catch a bad palette, and text choice must pick the better side
const good = {
  ground: "#ffffff",
  surface: "#ffffff",
  band: "#f1f1f1",
  ink: "#131315",
  ink2: "#55555b",
  line: "#77777d",
  edge: "#b9b9bb",
  hairline: "#e2e2e2",
  good: "#22633f",
  bad: "#a82323",
  warn: "#8c4517",
  focal: "#f85c31",
  comparison: "#2c82e1",
  third: "#9148ac",
  context: "#8f8f94",
  onFocal: "#131315",
  onComparison: "#131315",
  onThird: "#ffffff",
  action: "#131315",
  onAction: "#ffffff",
  select: "#131315",
  focus: "#131315",
  inverse: "#131315",
  onInverse: "#ffffff",
  onInverse2: "#c4c4c6",
  highlight: "#fde7df",
  onHighlight: "#131315",
};
const failing = (patch) =>
  new Set(
    check({ id: "t", light: { ...good, ...patch }, dark: good })
      .filter((r) => r.status === "fail")
      .map((r) => r.gate),
  );
ok("a good palette passes", failing({}).size === 0, [...failing({})]);
for (const [gate, patch] of [
  [1, { ink2: "#8a8a90" }],
  [2, { focus: "#cccccc" }],
  [3, { warn: "#d08040" }],
  [4, { third: "#e0c0f0" }],
  [5, { onThird: "#131315" }],
  [6, { onInverse2: "#444444" }],
  [7, { comparison: "#e05028" }],
  [8, { focal: "#555555" }],
  [10, { comparison: "#9148ac" }],
  [11, { ink2: "#77777d" }],
])
  ok(`gate ${gate} catches a bad value`, failing(patch).has(gate), [
    ...failing(patch),
  ]);
// Gates 13 to 15: the exact measurements that fail, and no others
const failedNames = (view) =>
  check(view)
    .filter((r) => r.status === "fail")
    .map((r) => `${r.gate} ${r.name}`);
const onBoth = (text) => [`${text} on ground`, `${text} on surface`];
for (const [name, patch, want] of [
  [
    "gate 13 catches a context mark that stands out more than focal",
    { context: good.line },
    onBoth("13 focal over context"),
  ],
  [
    "gate 13 catches a context mark that stands out as much as focal",
    { context: good.focal },
    onBoth("13 focal over context"),
  ],
  [
    "gate 13 catches a strong edge",
    { edge: good.line },
    onBoth("13 focal over edge"),
  ],
  [
    "gate 13 catches a strong hairline",
    { hairline: good.line },
    onBoth("13 focal over hairline"),
  ],
  [
    "gate 14 catches a weak context mark",
    { context: "#a0a0a5" },
    onBoth("14 context"),
  ],
  [
    "gate 15 catches a hued action",
    { action: "#1f4fb0" },
    ["15 action to ink"],
  ],
  [
    "gate 15 catches a hued selection",
    { select: "#1f4fb0" },
    ["15 select to ink"],
  ],
  [
    "gate 15 catches a focus ring in another grey",
    { focus: good.ink2 },
    ["15 focus to ink"],
  ],
]) {
  const got = failedNames({
    id: "t",
    light: { ...good, ...patch },
    dark: good,
  });
  ok(name, JSON.stringify(got) === JSON.stringify(want), got);
}
// Each background is measured: a surface near the focal hue fails, not the ground
const onTint = failedNames({
  id: "t",
  light: { ...good, surface: "#ffb59c" },
  dark: good,
}).filter((name) => name.startsWith("13"));
ok(
  "gate 13 measures the surface apart from the ground",
  JSON.stringify(onTint) ===
    JSON.stringify(["13 focal over context on surface"]),
  onTint,
);
// The dark theme and a colourway are measured too
const pale = viewsOf({
  directions: {
    t: {
      light: good,
      dark: { ...good, context: good.line },
      colourways: { pale: { light: { focal: "#ff8a66" }, dark: {} } },
    },
  },
}).map((view) => [
  view.id,
  check(view)
    .filter((r) => r.status === "fail" && r.gate === 13)
    .map((r) => r.theme),
]);
ok(
  "gate 13 measures each theme and each colourway",
  JSON.stringify(pale) ===
    JSON.stringify([
      ["t", ["dark", "dark"]],
      ["t/pale", ["light", "light", "dark", "dark"]],
    ]),
  pale,
);
const yellow = check({
  id: "t",
  light: { ...good, focal: "#b08a00" },
  dark: good,
}).filter((r) => r.status === "exception");
ok(
  "gate 9 reports a yellow focal as an exception",
  yellow.length === 1 && yellow[0].gate === 9,
  yellow,
);
ok(
  "text on a dark plane is light",
  textOn("#9148ac", good) === "#ffffff",
  textOn("#9148ac", good),
);
ok(
  "tints stay near the ground",
  c.distance(tintsOf(good).tintFocal, good.ground) < 0.05,
);

// The solver moves the value that fails, and never the ground under it
const moved = (patch) => {
  try {
    return solveDirection("t", {
      light: { ...good, ...patch },
      dark: good,
    }).changes.map((change) => `${change.theme} ${change.role}`);
  } catch (error) {
    return [`threw: ${error.message}`];
  }
};
for (const [name, patch, want] of [
  ["the solver leaves a good palette alone", {}, []],
  ["the solver moves a weak line", { line: "#bbbbbb" }, ["light line"]],
  [
    "the solver moves a pale hue and the text on it",
    { third: "#e0c0f0" },
    ["light third", "light onThird"],
  ],
  [
    "the solver moves a focal that is close to ink, not the ink",
    { focal: "#3a1c14" },
    ["light focal", "light onFocal"],
  ],
  [
    "the solver leaves a context mark that stands out too much",
    { context: good.line },
    [],
  ],
  ["the solver leaves a weak context mark", { context: "#a0a0a5" }, []],
  ["the solver leaves a hued action", { action: "#1f4fb0" }, []],
])
  ok(name, JSON.stringify(moved(patch)) === JSON.stringify(want), moved(patch));

// Overprint: the hue between the two inks, darker than both, and a gate on it
const over = c.hexToLch(overprintOf(good, "light"));
const [inkA, inkB] = [c.hexToLch(good.focal), c.hexToLch(good.comparison)];
near(
  "overprint is a step darker than the darker ink",
  over[0],
  Math.min(inkA[0], inkB[0]) - OVERPRINT.light,
  0.004,
);
ok(
  "overprint hue is between the inks",
  c.hueGap(over[2], inkA[2]) < c.hueGap(inkA[2], inkB[2]) &&
    c.hueGap(over[2], inkB[2]) < c.hueGap(inkA[2], inkB[2]),
  over,
);
near(
  "overprint hue is half way on the shorter arc",
  c.hueGap(over[2], inkA[2]),
  c.hueGap(inkA[2], inkB[2]) / 2,
  1.5,
);
ok("overprint keeps its chroma", over[1] > 0.17, over);
ok(
  "overprint does not depend on the order",
  c.overprint("#f85c31", "#2c82e1", 0.13, 0.22) ===
    c.overprint("#2c82e1", "#f85c31", 0.13, 0.22),
);
const printed = (patch) =>
  new Set(
    check({
      id: "t",
      overprint: true,
      light: { ...good, ...patch },
      dark: good,
    })
      .filter((r) => r.status === "fail")
      .map((r) => r.gate),
  );
ok("gate 12 passes a good pair of inks", !printed({}).has(12), [
  ...printed({}),
]);
ok(
  "gate 12 catches inks too dark to print over",
  printed({ comparison: "#020208" }).has(12),
  [...printed({ comparison: "#020208" })],
);
ok(
  "gate 12 applies only where a direction asks",
  !failing({ comparison: "#020208" }).has(12),
);

// The site palette defines no name that a site keeps for itself. The comment of
// the file lists those names, so only a declaration counts.
const namesIn = (css) =>
  [
    ...css
      .replace(/\/\*[\s\S]*?\*\//g, "")
      .matchAll(/(?<![\w-])(--[\w-]+)\s*:/g),
  ].map((match) => match[1]);
const keptBySite = (css) =>
  namesIn(css).filter((name) =>
    /^--(dial|portrait|hikes|factory|lb-provider)-/.test(name),
  );
const sitePalette = fs.readFileSync(
  new URL("../tokens/survey/astryx-palette.css", import.meta.url),
  "utf8",
);
ok(
  "the site palette has the text colour and the data hues",
  ["color-text-primary", "data-focal", "data-comparison", "data-third"].every(
    (name) => namesIn(sitePalette).includes(`--${name}`),
  ),
  namesIn(sitePalette),
);
ok(
  "the site palette leaves each exception to the site",
  keptBySite(sitePalette).length === 0,
  keptBySite(sitePalette),
);
for (const name of [
  "--dial-bug",
  "--portrait-red-0",
  "--hikes-effort-0",
  "--factory-review",
  "--lb-provider-1",
]) {
  const found = keptBySite(
    sitePalette.replace(/\}\s*$/, `  ${name}: #14233a;\n}\n`),
  );
  ok(`the site palette check finds ${name}`, found.includes(name), found);
}

// The ramp of the focal hue, as docs/visuals.md asks for an amount: one hue, an
// order by lightness that a grey screen shows, and more contrast for more.
const pairsIn = (css) =>
  [
    ...css.matchAll(/(--[\w-]+): (?:light-dark\((#\w+), (#\w+)\)|(#\w+));/g),
  ].map(([, name, light, dark, both]) => [name, light ?? both, dark ?? both]);
const ramps = pairsIn(
  fs.readFileSync(
    new URL("../tokens/survey/focal-ramp.css", import.meta.url),
    "utf8",
  ),
);
ok(
  "the ramp has three steps",
  ramps.map(([name]) => name).join() ===
    [1, 2, 3].map((i) => `--data-focal-step-${i}`).join(),
  ramps,
);
const site = new Map(
  pairsIn(sitePalette).map(([name, ...pair]) => [name, pair]),
);
const rampFaults = (steps, focal, grounds, ink) => {
  const lightness = steps.map(c.greyLightness);
  const away = Math.sign(c.greyLightness(focal) - c.greyLightness(grounds[0]));
  return [
    ...steps.flatMap((step) => [
      c.hueGap(c.hexToLch(step)[2], c.hexToLch(focal)[2]) > 1 && "hue",
      (c.hexToLch(step)[1] < 0.08 || c.distance(step, ink) < 0.1) && "clarity",
      grounds.some((ground) => c.contrast(step, ground) < 3) && "contrast",
    ]),
    ...lightness
      .slice(1)
      .map((x, i) => (x - lightness[i]) * away < 12 && "order"),
  ].filter(Boolean);
};
for (const [i, theme] of ["light", "dark"].entries()) {
  const steps = ramps.map((row) => row[i + 1]);
  const focal = site.get("--data-focal")[i];
  const ink = site.get("--color-text-primary")[i];
  const grounds = ["body", "surface", "card", "muted"].map(
    (name) => site.get(`--color-background-${name}`)[i],
  );
  const faults = (change) => rampFaults(change(steps), focal, grounds, ink);
  const good = faults((s) => s);
  ok(`the ramp is one hue in order (${theme})`, good.length === 0, good);
  const bad = {
    order: ([low, mid, high]) => [mid, low, high],
    hue: ([low, , high]) => [low, site.get("--data-comparison")[i], high],
    contrast: ([, mid, high]) => [grounds[3], mid, high],
    clarity: ([low, mid]) => [low, mid, ink],
  };
  for (const [fault, change] of Object.entries(bad))
    ok(
      `the ramp check finds a bad ${fault} (${theme})`,
      faults(change).includes(fault),
      faults(change),
    );
}

// The theme pairs keep the WCAG floor of each use: text 4.5:1 on its ground or
// its fill, and a control edge or a ring 3:1. Disabled text has no floor.
const themePairs = JSON.parse(
  fs.readFileSync(
    new URL("../tokens/survey/astryx-theme.json", import.meta.url),
    "utf8",
  ),
);
const GROUNDS = ["body", "surface", "card", "popover", "muted"].map(
  (name) => `--color-background-${name}`,
);
const STATES = ["success", "warning", "error"];
const STATUSES = ["info", ...STATES];
// The muted fill of a state: 11% of its colour over the ground, as in the
// callout of the kit. An app theme writes the same mix.
const withTints = (pairs, share = 0.11) => ({
  ...pairs,
  ...Object.fromEntries(
    STATES.map((name) => [
      `--color-${name}-muted`,
      [0, 1].map((i) =>
        c.mix(
          pairs["--color-background-body"][i],
          pairs[`--color-${name}`][i],
          share,
        ),
      ),
    ]),
  ),
});
const onGrounds = (names, floor) =>
  names.flatMap((name) => GROUNDS.map((ground) => [name, ground, floor]));
const THEME_FLOORS = [
  ...onGrounds(
    ["primary", "secondary", "accent", ...STATUSES].map(
      (name) => `--color-text-${name}`,
    ),
    4.5,
  ),
  ["--color-on-accent", "--color-accent", 4.5],
  ["--color-text-gray", "--color-background-gray", 4.5],
  ...STATUSES.flatMap((name) => [
    [`--color-on-${name}`, `--color-${name}`, 4.5],
    [`--color-text-${name}`, `--color-${name}-muted`, 4.5],
    [`--color-on-${name}-muted`, `--color-${name}-muted`, 4.5],
  ]),
  ...onGrounds(["--focus-outline-color", "--color-border-emphasized"], 3),
  // The rings of a selected control and of a control with a state.
  ...["accent", "success", "warning", "error"].flatMap((name) =>
    ["body", "surface"].map((ground) => [
      `--color-${name}`,
      `--color-background-${ground}`,
      3,
    ]),
  ),
];
const underFloor = (themed, pairs = withTints(themed)) =>
  ["light", "dark"].flatMap((theme, i) =>
    THEME_FLOORS.map(([front, back, floor]) => [
      `${theme} ${front} on ${back}`,
      c.contrast(pairs[front][i], pairs[back][i]),
      floor,
    ])
      .filter(([, value, floor]) => value < floor)
      .map(([name, value]) => `${name} is ${value.toFixed(2)}:1`),
  );
ok(
  "the theme pairs meet each contrast floor",
  underFloor(themePairs).length === 0,
  underFloor(themePairs),
);
for (const [name, value, want] of [
  ["--color-text-warning", themePairs["--color-border"], 12],
  ["--color-border-emphasized", themePairs["--color-border"], 10],
  ["--color-on-accent", themePairs["--color-text-secondary"], 2],
  ["--color-on-info", themePairs["--color-text-primary"], 2],
  ["--color-on-error-muted", themePairs["--color-border"], 2],
  ["--color-text-gray", themePairs["--color-border"], 2],
  // The ring on two grounds, and the text on the fill of the same colour.
  ["--color-success", themePairs["--color-border"], 6],
]) {
  const found = underFloor({ ...themePairs, [name]: value });
  ok(`the contrast check finds a weak ${name}`, found.length === want, found);
}
{
  // The two texts of three states, in both modes, on a tint that is too strong.
  const found = underFloor(themePairs, withTints(themePairs, 0.4));
  ok(
    "the contrast check finds a tint that is too strong",
    found.length === 12 && found.every((line) => /-muted is /.test(line)),
    found,
  );
}

console.log(`${count - failed} of ${count} checks pass`);
process.exit(failed ? 1 : 0);
