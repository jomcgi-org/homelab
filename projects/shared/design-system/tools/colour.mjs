// Colour maths with no dependencies. Every function takes and returns plain
// values: hex is "#rrggbb", rgb and linear are [r, g, b] in 0..1, lab is
// OKLab [L, a, b], lch is OKLCH [L, C, h] with h in degrees 0..360.

const apply = (m, v) => m.map((r) => r[0] * v[0] + r[1] * v[1] + r[2] * v[2]);
const clamp01 = (x) => Math.min(1, Math.max(0, x));

// hex <-> sRGB <-> linear
export const hexToRgb = (hex) => {
  if (!/^#[0-9a-f]{6}$/i.test(hex))
    throw new Error(`not a #rrggbb colour: ${hex}`);
  return [1, 3, 5].map((i) => parseInt(hex.slice(i, i + 2), 16) / 255);
};
export const rgbToHex = (rgb) =>
  "#" +
  rgb
    .map((c) =>
      Math.round(clamp01(c) * 255)
        .toString(16)
        .padStart(2, "0"),
    )
    .join("");
export const toLinear = (rgb) =>
  rgb.map((c) => (c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4));
export const toGamma = (lin) =>
  lin.map((c) => (c <= 0.0031308 ? c * 12.92 : 1.055 * c ** (1 / 2.4) - 0.055));
const hexToLinear = (hex) => toLinear(hexToRgb(hex));

// linear sRGB <-> OKLab (Björn Ottosson, "A perceptual color space for image
// processing", 2020).
const RGB_LMS = [
  [0.4122214708, 0.5363325363, 0.0514459929],
  [0.2119034982, 0.6806995451, 0.1073969566],
  [0.0883024619, 0.2817188376, 0.6299787005],
];
const LMS_LAB = [
  [0.2104542553, 0.793617785, -0.0040720468],
  [1.9779984951, -2.428592205, 0.4505937099],
  [0.0259040371, 0.7827717662, -0.808675766],
];
const LAB_LMS = [
  [1, 0.3963377774, 0.2158037573],
  [1, -0.1055613458, -0.0638541728],
  [1, -0.0894841775, -1.291485548],
];
const LMS_RGB = [
  [4.0767416621, -3.3077115913, 0.2309699292],
  [-1.2684380046, 2.6097574011, -0.3413193965],
  [-0.0041960863, -0.7034186147, 1.707614701],
];
export const linearToLab = (lin) =>
  apply(LMS_LAB, apply(RGB_LMS, lin).map(Math.cbrt));
export const labToLinear = (lab) =>
  apply(
    LMS_RGB,
    apply(LAB_LMS, lab).map((x) => x ** 3),
  );
export const hexToLab = (hex) => linearToLab(hexToLinear(hex));

// OKLab <-> OKLCH
export const labToLch = ([L, a, b]) => [
  L,
  Math.hypot(a, b),
  ((Math.atan2(b, a) * 180) / Math.PI + 360) % 360,
];
export const lchToLab = ([L, C, h]) => {
  const r = (h * Math.PI) / 180;
  return [L, C * Math.cos(r), C * Math.sin(r)];
};
export const hexToLch = (hex) => labToLch(hexToLab(hex));

// sRGB gamut mapping: keep lightness and hue, reduce chroma until it fits.
export const inGamut = (lin, eps = 1e-4) =>
  lin.every((c) => c >= -eps && c <= 1 + eps);
export function fitChroma([L, C, h]) {
  if (inGamut(labToLinear(lchToLab([L, C, h])))) return [L, C, h];
  let lo = 0;
  let hi = C;
  for (let i = 0; i < 24; i++) {
    const mid = (lo + hi) / 2;
    if (inGamut(labToLinear(lchToLab([L, mid, h])))) lo = mid;
    else hi = mid;
  }
  return [L, lo, h];
}
export const lchToHex = (lch) =>
  rgbToHex(toGamma(labToLinear(lchToLab(fitChroma(lch))).map(clamp01)));

// WCAG 2.x relative luminance and contrast ratio
export const luminance = (hex) => {
  const [r, g, b] = hexToLinear(hex);
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
};
export const contrast = (x, y) => {
  const [hi, lo] = [luminance(x), luminance(y)].sort((a, b) => b - a);
  return (hi + 0.05) / (lo + 0.05);
};

// CIE L* from the luminance: how light a colour is on a grey screen.
export const greyLightness = (hex) => {
  const y = luminance(hex);
  return y > 216 / 24389 ? 116 * Math.cbrt(y) - 16 : (24389 / 27) * y;
};

// Steps of one hue for an amount, the weakest first. The weakest is the step
// nearest to the grounds that keeps `floor`:1 on each of them. The strongest
// has the OKLCH lightness `end`, and the others stand between at equal
// distances. Each step has the chroma of the hue, or the most that fits.
export const ramp = (hue, grounds, { end, floor, steps }) => {
  const [, C, h] = hexToLch(hue);
  const at = (L) => lchToHex([L, C, h]);
  const lowest = (L) => Math.min(...grounds.map((g) => contrast(at(L), g)));
  const away = Math.sign(end - hexToLch(grounds[0])[0]);
  let start = end;
  while (lowest(start - away * 0.001) >= floor) start -= away * 0.001;
  return Array.from({ length: steps }, (_, i) =>
    at(start + ((end - start) * i) / (steps - 1)),
  );
};

// Colour-vision deficiency at severity 1.0. Matrices: G. M. Machado, M. M.
// Oliveira and L. A. F. Fernandes, "A Physiologically-based Model for
// Simulation of Color Vision Deficiency", IEEE TVCG 15(6), 2009, table of
// pre-computed matrices, severity 1.0. Applied in linear RGB, then clipped.
export const MACHADO = {
  protan: [
    [0.152286, 1.052583, -0.204868],
    [0.114503, 0.786281, 0.099216],
    [-0.003882, -0.048116, 1.051998],
  ],
  deutan: [
    [0.367322, 0.860646, -0.227968],
    [0.280085, 0.672501, 0.047413],
    [-0.01182, 0.04294, 0.968881],
  ],
  tritan: [
    [1.255528, -0.076749, -0.178779],
    [-0.078411, 0.930809, 0.147602],
    [0.004733, 0.691367, 0.3039],
  ],
};
export const VISIONS = ["normal", ...Object.keys(MACHADO)];
const seenLab = (hex, vision) => {
  const lin = hexToLinear(hex);
  return linearToLab(
    vision === "normal" ? lin : apply(MACHADO[vision], lin).map(clamp01),
  );
};

// Euclidean distance in OKLab, as seen under a vision type.
export const distance = (x, y, vision = "normal") => {
  const a = seenLab(x, vision);
  const b = seenLab(y, vision);
  return Math.hypot(a[0] - b[0], a[1] - b[1], a[2] - b[2]);
};
export const hueGap = (a, b) => Math.abs(((a - b + 540) % 360) - 180);
// Is hue h inside the arc that runs clockwise from `from` to `to`?
export const inArc = (h, from, to) =>
  (h - from + 360) % 360 <= (to - from + 360) % 360;

// Two inks printed one over the other: the hue between them on the shorter
// arc, `step` darker than the darker ink, at `chroma` or the most that fits.
export const overprint = (a, b, step, chroma) => {
  const [x, y] = [hexToLch(a), hexToLch(b)];
  const turn = ((y[2] - x[2] + 540) % 360) - 180;
  return lchToHex([
    Math.max(0, Math.min(x[0], y[0]) - step),
    chroma,
    (x[2] + turn / 2 + 360) % 360,
  ]);
};

// t = 0 gives a, t = 1 gives b; mixed in gamma-encoded sRGB, as CSS
// color-mix(in srgb, ...) and an alpha overlay do.
export const mix = (a, b, t) => {
  const [x, y] = [hexToRgb(a), hexToRgb(b)];
  return rgbToHex(x.map((c, i) => c + (y[i] - c) * t));
};
