import { describe, expect, it } from "vitest";

// Every colour of the page comes from palette.generated.css, so a check of the
// token pairs finds a contrast fault with no browser.

const sources = import.meta.glob<string>(
  ["./*.{css,ts,tsx,mjs}", "!./*.test.tsx"],
  { query: "?raw", import: "default", eager: true },
);
const generated = sources["./palette.generated.css"]!;
const local = sources["./palette.css"]!;
const page = withoutComments(local + sources["./page.css"]!);

type Mode = "light" | "dark";
type Colour = Record<Mode, string>;

function withoutComments(css: string): string {
  return css.replace(/\/\*[\s\S]*?\*\//g, "");
}

function declarations(css: string): [string, string][] {
  return [
    ...withoutComments(css).matchAll(/(--[a-z0-9-]+)\s*:\s*([^;}]+)/gi),
  ].map(([, name, value]) => [name!, value!.trim()]);
}

function colours(css: string): Map<string, Colour> {
  return new Map(
    declarations(css).flatMap(([name, value]) => {
      const pair = value.match(
        /^light-dark\((#[0-9a-f]{6}),\s*(#[0-9a-f]{6})\)$/i,
      );
      return pair ? [[name, { light: pair[1]!, dark: pair[2]! }]] : [];
    }),
  );
}

function luminance(hex: string): number {
  const [r, g, b] = [1, 3, 5].map((i) => {
    const channel = parseInt(hex.slice(i, i + 2), 16) / 255;
    return channel <= 0.04045
      ? channel / 12.92
      : ((channel + 0.055) / 1.055) ** 2.4;
  });
  return 0.2126 * r! + 0.7152 * g! + 0.0722 * b!;
}

function contrast(a: string, b: string): number {
  const [low, high] = [luminance(a), luminance(b)].sort((x, y) => x - y);
  return (high! + 0.05) / (low! + 0.05);
}

const BODY = "--color-background-body";
const GROUNDS = [
  BODY,
  "--color-background-surface",
  "--color-background-card",
  "--color-background-muted",
];
const TEXT = ["--color-text-primary", "--color-text-secondary"];

// WCAG AA: text 4.5:1, a line or an outline that has a meaning 3:1.
// --color-border is a hairline between list items and has no floor.
const PAIRS: [string, string, number][] = [
  ...TEXT.flatMap((text) =>
    GROUNDS.map((ground): [string, string, number] => [text, ground, 4.5]),
  ),
  ["--color-text-accent", BODY, 4.5],
  ["--color-on-accent", "--color-accent", 4.5],
  ["--color-accent", BODY, 3],
  ["--color-icon-accent", BODY, 3],
  ["--focus-outline-color", BODY, 3],
  ["--color-border-emphasized", BODY, 3],
];

function failures(css: string): string[] {
  const palette = colours(css);
  return (["light", "dark"] as const).flatMap((mode) =>
    PAIRS.flatMap(([front, back, floor]) => {
      const [a, b] = [palette.get(front)?.[mode], palette.get(back)?.[mode]];
      if (!a || !b) return [`${mode}: ${front} on ${back} has no value`];
      const ratio = contrast(a, b);
      return ratio < floor
        ? [`${mode}: ${front} on ${back} is ${ratio.toFixed(2)}:1`]
        : [];
    }),
  );
}

describe("contrast", () => {
  it("computes WCAG ratios", () => {
    const grey = (pair: string) => `#${pair.repeat(3)}`;
    expect(contrast(grey("00"), grey("ff"))).toBeCloseTo(21, 5);
    expect(contrast(grey("77"), grey("ff"))).toBeCloseTo(4.48, 2);
  });

  it("meets the floor of each pair in light and in dark", () => {
    expect(failures(generated + local)).toEqual([]);
  });

  it("reports text that takes the colour of a hairline", () => {
    const value = (name: string) =>
      declarations(generated).find(([found]) => found === name)![1];
    const planted = generated.replace(
      `--color-text-secondary: ${value("--color-text-secondary")}`,
      `--color-text-secondary: ${value("--color-border")}`,
    );
    expect(planted).not.toBe(generated);
    expect(failures(planted + local)).toHaveLength(2 * GROUNDS.length);
  });

  it("checks each colour that the page uses", () => {
    const checked = new Set([...PAIRS.flat(), "--color-border"]);
    const used = [...page.matchAll(/var\((--(?:color|focus)-[\w-]+)/g)].map(
      ([, name]) => name!,
    );
    expect(used.length).toBeGreaterThan(0);
    expect(used.filter((name) => !checked.has(name))).toEqual([]);
  });
});

describe("the stylesheets", () => {
  it("declare each custom property once", () => {
    const names = declarations(generated + local).map(([name]) => name);
    expect(names.filter((name, i) => names.indexOf(name) !== i)).toEqual([]);
  });

  it("keep each colour value in palette.generated.css", () => {
    const literal =
      /#[0-9a-f]{3,8}\b|\b(?:rgba?|hsla?|hwb|lab|lch|oklab|oklch|color|color-mix|light-dark)\(/i;
    const files = Object.keys(sources);
    expect(files).toEqual(
      expect.arrayContaining(["./App.tsx", "./page.css", "./palette.css"]),
    );
    expect(files.filter((file) => literal.test(sources[file]!))).toEqual([
      "./palette.generated.css",
    ]);
    // A colour property takes a token, so a colour name cannot hide in one.
    const typed = [
      ...page.matchAll(
        /[;{\s]((?:color|background|border|outline(?!-offset)|fill|stroke)[a-z-]*)\s*:\s*([^;}]+)/g,
      ),
    ].filter(
      ([, , value]) =>
        !/^(?:\d+px solid )?var\(--(?:color-[\w-]+|focus-outline-color)\)$/.test(
          value!.trim(),
        ),
    );
    expect(typed.map(([, property]) => property)).toEqual([]);
  });

  it("have no text under 14 px and no capitals", () => {
    const sizes = [
      ...page.matchAll(/[;{\s]font(?:-size)?\s*:\s*([\d.]+)(\w+)/g),
    ].map(([, size, unit]) => [Number(size), unit]);
    expect(sizes.length).toBe(page.match(/[;{\s]font(?:-size)?\s*:/g)!.length);
    expect(
      sizes.filter(([size, unit]) => unit !== "rem" || Number(size) < 0.875),
    ).toEqual([]);
    expect(page).not.toMatch(/text-transform|small-caps/);
  });
});
