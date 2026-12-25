import {
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { describe, expect, it } from "vitest";
import figureStyles from "virtual:blog/figure-styles";

const replayDir = "hub/src/lib/public/posts";
const replays = readdirSync(replayDir)
  .filter((name) => name.endsWith(".svelte"))
  .map((name) => join(replayDir, name));

// Every colour on the site comes from these tokens, so checking token pairs
// catches contrast regressions before merge, with no browser. The Kargo dev
// stage still runs axe in a real browser for anything tokens cannot show.

type Mode = "light" | "dark";
type Colour = Record<Mode, string>;

const HEX = "#(?:[0-9a-f]{3}|[0-9a-f]{6})";

/** "#abc" → "#aabbcc"; "#aabbcc" unchanged. */
function longHex(hex: string): string {
  const digits = hex.slice(1).toLowerCase();
  return digits.length === 3
    ? `#${[...digits].map((d) => d + d).join("")}`
    : `#${digits}`;
}

/**
 * The light and dark values of a colour, or undefined when the value is in a
 * form this check cannot read (rgb(), a named colour, var(), and so on).
 */
export function colour(value: string): Colour | undefined {
  const pair = value.match(
    new RegExp(`^light-dark\\(\\s*(${HEX})\\s*,\\s*(${HEX})\\s*\\)$`, "i"),
  );
  if (pair) return { light: longHex(pair[1]!), dark: longHex(pair[2]!) };
  const single = value.match(new RegExp(`^(${HEX})$`, "i"));
  if (single) return { light: longHex(single[1]!), dark: longHex(single[1]!) };
  return undefined;
}

/**
 * Every custom property declared in a stylesheet, whatever its value. A
 * declaration ends at `;` or at the block's closing brace.
 */
export function declarations(css: string): [string, string][] {
  return [...css.matchAll(/(--[a-z0-9-]+)\s*:\s*([^;}]+)/gi)].map(
    ([, name, value]) => [name!, value!.trim()],
  );
}

export function customProperties(css: string): Map<string, string> {
  const found = new Map<string, string>();
  for (const [, name, value] of css.matchAll(
    /(--[a-z0-9-]+)\s*:\s*([^;}]+)/gi,
  )) {
    found.set(name!, value!.trim());
  }
  return found;
}

/** Every stylesheet under a directory, at any depth. */
export function stylesheets(dir: string): string[] {
  return readdirSync(dir, { withFileTypes: true }).flatMap((entry) => {
    const path = join(dir, entry.name);
    if (entry.isDirectory()) return stylesheets(path);
    return /\.(css|svelte)$/.test(entry.name) ? [path] : [];
  });
}

// CSS named colour keywords (CSS Color 4), which a font or other token could
// otherwise carry.
const NAMED_COLOURS = new Set(
  `
  aliceblue antiquewhite aqua aquamarine azure beige bisque black
  blanchedalmond blue blueviolet brown burlywood cadetblue chartreuse
  chocolate coral cornflowerblue cornsilk crimson cyan darkblue darkcyan
  darkgoldenrod darkgray darkgreen darkgrey darkkhaki darkmagenta
  darkolivegreen darkorange darkorchid darkred darksalmon darkseagreen
  darkslateblue darkslategray darkslategrey darkturquoise darkviolet deeppink
  deepskyblue dimgray dimgrey dodgerblue firebrick floralwhite forestgreen
  fuchsia gainsboro ghostwhite gold goldenrod gray green greenyellow grey
  honeydew hotpink indianred indigo ivory khaki lavender lavenderblush
  lawngreen lemonchiffon lightblue lightcoral lightcyan lightgoldenrodyellow
  lightgray lightgreen lightgrey lightpink lightsalmon lightseagreen
  lightskyblue lightslategray lightslategrey lightsteelblue lightyellow lime
  limegreen linen magenta maroon mediumaquamarine mediumblue mediumorchid
  mediumpurple mediumseagreen mediumslateblue mediumspringgreen
  mediumturquoise mediumvioletred midnightblue mintcream mistyrose moccasin
  navajowhite navy oldlace olive olivedrab orange orangered orchid
  palegoldenrod palegreen paleturquoise palevioletred papayawhip peachpuff
  peru pink plum powderblue purple rebeccapurple red rosybrown royalblue
  saddlebrown salmon sandybrown seagreen seashell sienna silver skyblue
  slateblue slategray slategrey snow springgreen steelblue tan teal thistle
  tomato turquoise violet wheat white whitesmoke yellow yellowgreen
  transparent currentcolor
  `
    .trim()
    .split(/\s+/),
);

function luminance(hex: string): number {
  const [r, g, b] = [1, 3, 5].map((i) => {
    const channel = parseInt(hex.slice(i, i + 2), 16) / 255;
    return channel <= 0.03928
      ? channel / 12.92
      : ((channel + 0.055) / 1.055) ** 2.4;
  });
  return 0.2126 * r! + 0.7152 * g! + 0.0722 * b!;
}

export function contrast(a: string, b: string): number {
  const [hi, lo] = [luminance(a), luminance(b)].sort((x, y) => y - x);
  return (hi! + 0.05) / (lo! + 0.05);
}

// The two files are one palette: the checked copy of the design tokens, and the
// names of the site. The comment of the copy also has names with a colon, so
// the comments go before a declaration is read.
const PALETTE = ["palette.generated.css", "palette.css"].map((name) =>
  join("src", name),
);
const paletteCss = PALETTE.map((path) => readFileSync(path, "utf8"))
  .join("\n")
  .replace(/\/\*[\s\S]*?\*\//g, "");
const declared = customProperties(paletteCss);

// Every colour token has one role, and each role has its WCAG minimum:
// text 4.5:1 (1.4.3) and non-text UI 3:1 (1.4.11) on every background.
// `on-accent` text sits on the accent fill instead. Decorative borders, such
// as the dividers between list items, have no minimum under 1.4.11.
type ColourRole =
  | "text"
  | "on-accent"
  | "non-text"
  | "data"
  | "background"
  | "decorative"
  | "on-glass"
  | "glass"
  | "home-background"
  | "home-indicator";
// Non-colour tokens have a role too, with a strict syntax that no colour
// matches, so a colour cannot hide as one.
type OtherRole = "font" | "radius" | "shadow";
type Role = ColourRole | OtherRole;

const SYNTAX: Record<OtherRole, RegExp> = {
  font: /^(?:"[^"#()]+"|[a-z][a-z0-9-]*)(?:\s*,\s*(?:"[^"#()]+"|[a-z][a-z0-9-]*))*$/i,
  radius: /^(?:0|\d+(?:\.\d+)?(?:px|rem|em|%))$/,
  shadow: /^none$/,
};
const isOther = (role: Role): role is OtherRole => role in SYNTAX;

/** A non-colour token's value matches its syntax and names no colour. */
function validOther(role: OtherRole, value: string): boolean {
  const words = value.toLowerCase().match(/[a-z][a-z0-9-]*/g) ?? [];
  return SYNTAX[role].test(value) && !words.some((w) => NAMED_COLOURS.has(w));
}

const ROLES: Record<string, Role> = {
  "--lb-fail": "non-text",
  "--lb-provider-1": "non-text",
  "--lb-provider-2": "non-text",
  "--lb-provider-3": "non-text",
  "--lb-provider-4": "non-text",
  "--lb-provider-5": "non-text",
  "--lb-provider-6": "non-text",
  "--lb-provider-7": "non-text",
  "--lb-provider-8": "non-text",
  "--color-stars-low": "non-text",
  "--color-stars-mid": "non-text",
  "--color-stars-high": "non-text",
  "--factory-review": "non-text",
  "--factory-stopped": "non-text",
  "--dial-connector": "data",
  "--dial-reviewer": "data",
  "--dial-substrate": "data",
  "--dial-bug": "data",
  "--dial-edge": "decorative",
  "--color-accent": "non-text",
  "--color-on-accent": "on-accent",
  "--color-text-accent": "text",
  "--color-icon-accent": "non-text",
  "--color-background-body": "background",
  "--color-background-surface": "background",
  "--color-background-card": "background",
  "--color-background-muted": "background",
  "--color-text-primary": "text",
  "--color-text-secondary": "text",
  "--color-border": "decorative",
  "--color-border-emphasized": "non-text",
  "--focus-outline-color": "non-text",
  "--data-focal": "data",
  "--data-comparison": "data",
  "--data-third": "data",
  // The token source puts context marks on ground or surface only, not on band.
  "--color-context": "data",
  "--color-blog-success": "text",
  "--color-blog-warning": "text",
  "--font-family-code": "font",
  "--font-family-body": "font",
  "--font-family-diagram": "font",
  "--font-family-heading": "font",
  "--font-family-home": "font",
  "--font-family-home-code": "font",
  "--home-housing": "home-background",
  "--home-panel-muted": "home-background",
  "--home-edge": "decorative",
  "--home-line": "decorative",
  "--home-green": "home-indicator",
  "--home-green-ink": "decorative",
  "--home-glass": "glass",
  "--home-glass-text": "on-glass",
  "--home-glass-dim": "on-glass",
  "--home-mask": "decorative",
  "--portrait-light-0": "decorative",
  "--portrait-light-1": "decorative",
  "--portrait-light-2": "decorative",
  "--portrait-light-3": "decorative",
  "--portrait-light-4": "decorative",
  "--portrait-dark-0": "decorative",
  "--portrait-dark-1": "decorative",
  "--portrait-dark-2": "decorative",
  "--portrait-dark-3": "decorative",
  "--portrait-dark-4": "decorative",
  "--portrait-blue-0": "decorative",
  "--portrait-blue-1": "decorative",
  "--portrait-red-0": "decorative",
  "--portrait-red-1": "decorative",
  "--portrait-magenta-0": "decorative",
  "--portrait-magenta-1": "decorative",
  "--portrait-green-0": "decorative",
  "--portrait-green-1": "decorative",
  "--portrait-warm-0": "decorative",
  "--portrait-warm-1": "decorative",
  "--radius-inner": "radius",
  "--radius-element": "radius",
  "--radius-container": "radius",
  "--radius-full": "radius",
  "--radius-page": "radius",
  "--shadow-low": "shadow",
  "--shadow-med": "shadow",
  "--shadow-high": "shadow",
  "--hikes-effort-0": "decorative",
  "--hikes-effort-1": "decorative",
  "--hikes-effort-2": "decorative",
  "--hikes-effort-3": "decorative",
  "--hikes-effort-4": "decorative",
};

const palette = new Map(
  [...declared]
    .filter(([name]) => !isOther(ROLES[name] ?? "text"))
    .map(([name, value]) => [name, colour(value)] as const),
);

const withRole = (role: ColourRole) =>
  Object.keys(ROLES).filter((token) => ROLES[token] === role);
const backgrounds = withRole("background");

const PAIRS: [string, string, number][] = [
  ...withRole("on-glass").flatMap((token) =>
    withRole("glass").map((bg): [string, string, number] => [token, bg, 4.5]),
  ),
  ...withRole("text").flatMap((token) =>
    withRole("home-background").map((bg): [string, string, number] => [
      token,
      bg,
      4.5,
    ]),
  ),
  ...[...withRole("non-text"), ...withRole("home-indicator")].flatMap((token) =>
    withRole("home-background").map((bg): [string, string, number] => [
      token,
      bg,
      3,
    ]),
  ),
  ...withRole("text").flatMap((token) =>
    backgrounds.map((bg): [string, string, number] => [token, bg, 4.5]),
  ),
  ...withRole("non-text").flatMap((token) =>
    backgrounds.map((bg): [string, string, number] => [token, bg, 3]),
  ),
  // A data hue is drawn on the dial's surface and named beside a word on the
  // page, so it meets 3:1 on those grounds. The house focal hue
  // (docs/visuals.md) does not reach 3:1 on the muted fill, and is not
  // used there.
  ...withRole("data").flatMap((token) =>
    [
      "--color-background-body",
      "--color-background-surface",
      "--color-background-card",
    ].map((bg): [string, string, number] => [token, bg, 3]),
  ),
  ...withRole("on-accent").map((token): [string, string, number] => [
    token,
    "--color-accent",
    4.5,
  ]),
];

describe("replay visual keys", () => {
  const rule = (file: string, selector: string) => {
    const sheet = new CSSStyleSheet();
    sheet.replaceSync(
      readFileSync(join(replayDir, file), "utf8").match(
        /<style>([\s\S]*?)<\/style>/,
      )![1]!,
    );
    return [...sheet.cssRules].find(
      (r) => (r as CSSStyleRule).selectorText === selector,
    ) as CSSStyleRule;
  };
  it.each(["light", "dark"] as const)(
    "distinguishes copied tokens and trace series in %s mode",
    (mode) => {
      const value = (file: string, selector: string, property: string) =>
        rule(file, selector).style.getPropertyValue(property);
      const ink = (file: string, selector: string, property: string) =>
        palette.get(
          value(file, selector, property).match(/var\((--[\w-]+)\)/)![1]!,
        )![mode];
      const output = "CodeOutput.svelte";
      const copied = ink(output, ".copied", "background");
      expect(
        contrast(copied, ink(output, "pre", "background")),
      ).toBeGreaterThanOrEqual(3);
      expect(
        contrast(copied, ink(output, ".copied", "color")),
      ).toBeGreaterThanOrEqual(4.5);
      expect(value(output, ".copied", "text-decoration")).toContain(
        "underline",
      );
      const trace = "DraftTrace.svelte";
      const lookup = ink(trace, "rect.lookup", "fill");
      const draft = ink(trace, "rect.draft", "stroke");
      expect(draft).not.toBe(lookup);
      expect(lookup).toBe(ink(trace, ".key.lookup::before", "background"));
      expect(draft).toBe(ink(trace, ".key.draft::before", "border-color"));
      expect(ink(trace, "rect.draft", "fill")).toBe(
        ink(trace, ".key.draft::before", "background"),
      );
      expect(value(trace, "rect.draft", "stroke-width")).not.toBe("0");
      for (const background of backgrounds)
        for (const series of [lookup, draft])
          expect(
            contrast(series, palette.get(background)![mode]),
          ).toBeGreaterThanOrEqual(3);
    },
  );
});

describe("token contrast", () => {
  it("declares each custom property of the palette once", () => {
    // A second declaration under another selector could carry an unchecked
    // value while the check sees only the last one.
    const names = declarations(paletteCss).map(([name]) => name);
    expect(names.filter((name, i) => names.indexOf(name) !== i)).toEqual([]);
  });

  it("gives every custom property of the palette exactly one role", () => {
    expect([...declared.keys()].sort()).toEqual(Object.keys(ROLES).sort());
  });

  it("can read each colour token's light and dark value", () => {
    for (const [name, value] of declared) {
      const role = ROLES[name]!;
      if (isOther(role)) {
        expect(validOther(role, value), `${name} (${role}): ${value}`).toBe(
          true,
        );
      } else {
        expect(colour(value), `${name}: ${value}`).toBeDefined();
      }
    }
  });

  it("finds every custom property, so an unlisted colour fails the role check", () => {
    const css = `--warning: #fff; --brand: rgb(0 0 0); --radius-page: 0;
      :root { --last: #000 }`;
    expect([...customProperties(css).keys()]).toEqual([
      "--warning",
      "--brand",
      "--radius-page",
      "--last",
    ]);
    expect(validOther("font", '"Avenir Next", system-ui, sans-serif')).toBe(
      true,
    );
    expect(validOther("font", "red")).toBe(false);
    expect(validOther("font", '"Iowan", rebeccapurple')).toBe(false);
    expect(colour("#fff")).toEqual({ light: "#ffffff", dark: "#ffffff" });
    expect(colour("rgb(0 0 0)")).toBeUndefined();
    for (const role of ["font", "radius", "shadow"] as const) {
      expect("#fff").not.toMatch(SYNTAX[role]);
      expect("rgb(0 0 0)").not.toMatch(SYNTAX[role]);
    }
  });

  it("serves no stylesheets, scripts, SVG or HTML from public/", () => {
    // public/ is copied into the site unchecked, so anything that can carry
    // colour or code must live under src, where the checks run.
    const files = (dir: string): string[] =>
      readdirSync(dir, { withFileTypes: true }).flatMap((entry) =>
        entry.isDirectory()
          ? files(join(dir, entry.name))
          : [join(dir, entry.name)],
      );
    expect(
      files("public").filter((path) => /\.(?:css|m?js|svg|html?)$/i.test(path)),
    ).toEqual([]);
  });

  it("finds stylesheets at any depth", () => {
    const dir = mkdtempSync(join(tmpdir(), "sheets-"));
    mkdirSync(join(dir, "components"));
    writeFileSync(join(dir, "top.css"), "a {}");
    writeFileSync(join(dir, "components", "card.css"), "b {}");
    expect(stylesheets(dir).sort()).toEqual(
      [join(dir, "components", "card.css"), join(dir, "top.css")].sort(),
    );
  });

  it("keeps colours and inline styles out of the TypeScript sources", () => {
    const LITERAL =
      /#[0-9a-f]{3,8}\b|\b(?:rgba?|hsla?|hwb|lab|lch|oklab|oklch|color|color-mix|light-dark)\(/i;
    const sources = (dir: string): string[] =>
      readdirSync(dir, { withFileTypes: true }).flatMap((entry) => {
        const path = join(dir, entry.name);
        if (entry.isDirectory()) return sources(path);
        return /\.([jt]sx?|svelte)$/.test(entry.name) &&
          !/\.test\.tsx?$/.test(entry.name)
          ? [path]
          : [];
      });
    for (const file of [...sources("src"), ...replays]) {
      const code = readFileSync(file, "utf8");
      expect(code, file).not.toMatch(LITERAL);
      expect(code, file).not.toMatch(
        /@stylexjs\/stylex|(?:^|\s)style(?:\s*=|:)/,
      );
    }
  });

  it("keeps colours out of every other stylesheet", () => {
    const LITERAL =
      /#[0-9a-f]{3,8}\b|\b(?:rgba?|hsla?|hwb|lab|lch|oklab|oklch|color|color-mix|light-dark)\(/i;
    const COLOUR_PROPERTY =
      /(?:^|[;{\s])((?:background|border(?!-(?:collapse|spacing)\b)|outline|text-decoration|column-rule)(?:-[a-z]+)*|color|fill|stroke|caret-color|accent-color|box-shadow|text-shadow)\s*:\s*([^;}]+)/gi;
    const ALLOWED = new Set([
      "inherit",
      "initial",
      "unset",
      "currentcolor",
      "transparent",
      "none",
      "solid",
      "dashed",
      "dotted",
      "double",
      "collapse",
      "separate",
      "auto",
      "thin",
      "underline",
      "inset",
      "repeating-linear-gradient(",
      ")",
      "overline",
      "line-through",
    ]);
    // astryx-highlight-styles.css is Astryx's own text, colours from its
    // theme; astryx-layer.test.tsx keeps it equal to the installed version.
    const sheets = stylesheets("src").filter(
      (path) =>
        !PALETTE.includes(path) &&
        path !== join("src", "astryx-highlight-styles.css"),
    );
    expect(sheets).toContain(join("src", "site.css"));
    for (const sheet of [...sheets, ...replays, "build-time figures"]) {
      const source =
        sheet === "build-time figures"
          ? figureStyles
          : readFileSync(sheet, "utf8");
      const css = (
        sheet.endsWith(".svelte")
          ? (source.match(/<style>([\s\S]*?)<\/style>/)?.[1] ?? "")
          : source
      ).replace(/\/\*[\s\S]*?\*\//g, "");
      expect([...customProperties(css).keys()], sheet).toEqual([]);
      expect(css, sheet).not.toMatch(LITERAL);
      // A colour keyword can hide in any property, such as
      // filter: drop-shadow(0 0 2px red), not only in colour properties.
      for (const [, value] of css.matchAll(/[a-z-]+\s*:\s*([^;{}]+)/gi)) {
        const keywords = (
          value!.toLowerCase().match(/[a-z][a-z-]*/g) ?? []
        ).filter(
          (word) =>
            NAMED_COLOURS.has(word) &&
            word !== "transparent" &&
            word !== "currentcolor",
        );
        expect(keywords, `${sheet}: ${value!.trim()}`).toEqual([]);
      }
      for (const [, property, value] of css.matchAll(COLOUR_PROPERTY)) {
        // var(--token, fallback): the token must exist in the palette, and the
        // fallback is checked like any other value, because the browser can
        // use it.
        let rest = value!;
        for (const [whole, token, fallback] of value!.matchAll(
          /var\(\s*(--[a-z0-9-]+)\s*(?:,([^()]*))?\)/gi,
        )) {
          expect(declared.has(token!), `${sheet}: ${property}: ${token}`).toBe(
            true,
          );
          rest = rest.replace(whole, ` ${fallback ?? ""} `);
        }
        const words = rest
          .split(/[\s,]+/)
          .filter((word) => word && !/^-?\d/.test(word));
        for (const word of words) {
          expect(
            ALLOWED.has(word.toLowerCase()),
            `${sheet}: ${property}: ${word}`,
          ).toBe(true);
        }
      }
    }
  });

  it("computes WCAG ratios", () => {
    expect(contrast("#000000", "#ffffff")).toBeCloseTo(21, 5);
    expect(contrast("#777777", "#ffffff")).toBeCloseTo(4.48, 2);
  });

  for (const mode of ["light", "dark"] as const) {
    it.each(PAIRS)(`${mode}: %s on %s is at least %d:1`, (fg, bg, min) => {
      const foreground = palette.get(fg)?.[mode];
      const background = palette.get(bg)?.[mode];
      expect(foreground, fg).toBeDefined();
      expect(background, bg).toBeDefined();
      expect(contrast(foreground!, background!)).toBeGreaterThanOrEqual(min);
    });
  }
});
