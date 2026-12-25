// Finds replacement colours: the nearest value that a rule accepts.
import { contrast, distance, hexToLch, lchToHex } from "./colour.mjs";

const range = (from, to, step) =>
  Array.from(
    { length: Math.round((to - from) / step) + 1 },
    (_, i) => from + i * step,
  );
const withRole = (view, theme, role, hex) => ({
  ...view,
  [theme]: { ...view[theme], [role]: hex },
});

// Nearest colour to the current value of `role` for which accept(view) is
// true: lightness only, then lightness and chroma, then hue within 6 degrees.
export function nearest(view, theme, role, accept) {
  const from = view[theme][role];
  const [L, C, h] = hexToLch(from);
  const dL = range(-0.25, 0.25, 0.0025);
  const shift = (dc, dh) =>
    dL.flatMap((l) =>
      dc.flatMap((c) => dh.map((d) => [L + l, Math.max(0, C + c), h + d])),
    );
  const tiers = [
    () => shift([0], [0]),
    () => shift(range(-0.08, 0.06, 0.005), [0]),
    () => shift(range(-0.08, 0.06, 0.01), [-6, -3, 3, 6]),
  ];
  for (const tier of tiers) {
    const hexes = [
      ...new Set(
        tier()
          .filter(([l]) => l > 0 && l < 1)
          .map(lchToHex),
      ),
    ]
      .map((hex) => ({ role, hex, deltaE: distance(from, hex) }))
      .sort((a, b) => a.deltaE - b.deltaE);
    const hit = hexes.find((c) => accept(withRole(view, theme, role, c.hex)));
    if (hit) return hit;
  }
  return null;
}

// Text on a plane: the direction's own ink or paper; pure black or white
// only when neither reaches 4.5:1.
export function textOn(plane, roles) {
  const best = (list) =>
    list
      .map((hex) => [hex, contrast(hex, plane)])
      .sort((a, b) => b[1] - a[1])[0];
  const tone = best([roles.ink, roles.ground, roles.surface]);
  return tone[1] >= 4.5 ? tone[0] : best(["#000000", "#ffffff"])[0];
}
