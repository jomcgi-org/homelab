// Fails when the colours of the theme differ from the token source, when
// sheetTheme.ts types a colour of its own, or when the compiled theme has a
// colour that is no house colour, a text size under 14 px or a component that
// lost its house form.
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import {
  cssFaults,
  scriptFaults,
} from "../../../shared/design-system/kit/test/rules.mjs";

const source = "projects/shared/design-system/tokens/survey/astryx-theme.json";
const app = "projects/grimoire/web/friends";
const copy = `${app}/src/theme/colours.generated.json`;
const read = (path) =>
  readFileSync(new URL(`../../../../${path}`, import.meta.url));

// Each colour that stays with Astryx, with the reason.
const HUES = [
  ...["red", "orange", "yellow", "green", "teal", "cyan"],
  ...["blue", "purple", "pink"],
];
const SYNTAX = [
  ...["keyword", "string", "comment", "number", "function", "type"],
  ...["variable", "operator", "constant", "tag", "attribute", "property"],
  ...["punctuation", "background"],
];
const LEFT_TO_ASTRYX = new Map([
  ["--color-overlay", "the scrim behind a dialog is black in both modes"],
  ["--color-shadow", "the theme has no shadow"],
  ["--color-on-light", "the text of a light toast in the dark mode"],
  ...SYNTAX.map((name) => [
    `--color-syntax-${name}`,
    "the app shows no highlighted code",
  ]),
  ...HUES.flatMap((hue) =>
    ["background", "border", "icon", "text"].map((part) => [
      `--color-${part}-${hue}`,
      "the app uses no hue family",
    ]),
  ),
]);

const house = new Set(Object.values(JSON.parse(read(copy))).flat());
// A layer of a name, or the tint of a state. The self test of the design system
// checks the contrast of text on that tint, at the same 11%.
const mixOf = (share) =>
  new RegExp(
    `color-mix\\(in srgb, var\\(--(?:[\\w-]+\\) ${share}%, transparent|color-(?:success|warning|error|\\$\\{state\\})\\) 11%, var\\(--color-background-body\\))\\)`,
    "g",
  );
const otherMix = (text) =>
  text.includes("color-mix(") ? ["a mix of another form"] : [];

/** What a value has that is no house colour, no name and no mix of a name. */
function colourFaults(value) {
  const rest = value.replace(mixOf("[\\d.]+"), "");
  return [
    ...cssFaults(`value: ${rest};`).filter(
      (fault) => !house.has(fault.replace("colour literal: ", "")),
    ),
    ...otherMix(rest),
  ];
}

/** [the rules around it, name, value] of each declaration, in order. */
function declarations(css) {
  const around = [];
  const found = [];
  const parts = css
    .replace(/\/\*[\s\S]*?\*\//g, "")
    .matchAll(/([^{};]*)\{|\}|([\w-]+)\s*:\s*([^;{}]+);?/g);
  for (const [part, opened, name, value] of parts)
    if (part === "}") around.pop();
    else if (opened !== undefined) around.push(opened.trim());
    else found.push([around.join(" "), name, value.trim()]);
  return found;
}
const foreignColours = (css) =>
  declarations(css).flatMap(([, name, value]) =>
    colourFaults(value).map((fault) => [name, `${name}: ${fault}`]),
  );
// In the same rules the last value wins, and that is the one a reader gets.
function smallSizes(css) {
  const last = new Map(
    declarations(css)
      .filter(([, name]) => name.startsWith("--font-size-"))
      .map(([rules, name, value]) => [`${rules} ${name}`, [name, value]]),
  );
  return [...last.values()]
    .filter(
      ([, value]) => !/^[\d.]+rem$/.test(value) || parseFloat(value) < 0.875,
    )
    .map(([name, value]) => `${name}: ${value} is under 0.875rem`);
}
const sheetFaults = (css) => [
  ...foreignColours(css)
    .filter(([name]) => !LEFT_TO_ASTRYX.has(name))
    .map(([, fault]) => fault),
  ...smallSizes(css),
];

// [the rule, name, value] of each form that Astryx does not have by itself.
const FORMS = [
  [".astryx-skeleton", "opacity", "1"],
  [".astryx-skeleton", "animation-name", "none"],
  [
    '.astryx-button[data-variant="secondary"]',
    "box-shadow",
    "inset 0 0 0 1px var(--color-border-emphasized)",
  ],
  [
    '.astryx-button[data-variant="destructive"]',
    "box-shadow",
    "inset 0 0 0 1px var(--color-error)",
  ],
  ['.astryx-button[data-variant="ghost"]', "text-decoration", "underline"],
];
/** Each form that is not the last value of its rule. */
function lostForms(css) {
  const all = declarations(css);
  return FORMS.filter(([rule, name, value]) => {
    const last = all.findLast(
      ([around, found]) => around.endsWith(` ${rule}`) && found === name,
    );
    return last?.[2] !== value;
  }).map((form) => form.join(" "));
}
const typedIn = (script) => {
  const rest = script.replace(mixOf("\\$\\{\\w+\\}"), "");
  return [...scriptFaults(rest), ...otherMix(rest)];
};

const sheet = String(read(`${app}/src/theme/sheet.css`));
const theme = String(read(`${app}/src/theme/sheetTheme.ts`));

test("colours.generated.json is an exact copy of the generated pairs", () => {
  assert.ok(
    read(copy).equals(read(source)),
    `${copy} is stale. From the repository root, run: cp ${source} ${copy}, then: cd ${app} && pnpm theme`,
  );
});

test("sheetTheme.ts types no colour", () => {
  assert.deepEqual(typedIn(theme), []);
});

for (const planted of [
  '"#14181f"',
  '"white"',
  '"rgb(0 0 0)"',
  '"color-mix(in srgb, white 6%, transparent)"',
  '"color-mix(in srgb, var(--color-accent) 6%, var(--color-border))"',
  '"color-mix(in srgb, var(--color-error) 40%, var(--color-background-body))"',
])
  test(`the check of sheetTheme.ts finds ${planted}`, () => {
    assert.ok(typedIn(`${theme}\nconst planted = ${planted};`).length > 0);
  });

test("each colour of the compiled theme is a house colour or on the list", () => {
  assert.deepEqual(
    sheetFaults(sheet),
    [],
    "Give the name a role in ASTRYX_THEME of projects/shared/design-system/tools/emit.mjs, or put it on the list with a reason",
  );
});

for (const planted of [
  // A house name with a colour of Astryx, on one component and in one mode.
  "--color-accent: #0074e2",
  "--color-text-secondary: light-dark(#4d5663, #c6c6c6)",
  // A typed colour in a mix, also when it is a house colour.
  "--color-neutral: color-mix(in srgb, white 6%, transparent)",
  "--color-neutral: color-mix(in srgb, #14181f 6%, transparent)",
  // A tint with another share than the one with a contrast check.
  "--color-error-muted: color-mix(in srgb, var(--color-error) 40%, var(--color-background-body))",
  // A name that a later Astryx can add.
  "--color-new: light-dark(#0064e0, #3e9efb)",
  "--shadow-new: 0 2px 4px rgb(0 0 0 / 10%)",
  "--font-size-sm: 0.8125rem",
])
  test(`the check of the compiled theme finds ${planted}`, () => {
    const found = sheetFaults(`${sheet}\n.planted { ${planted}; }`);
    assert.ok(found.length > 0);
    assert.ok(found.every((fault) => fault.startsWith(planted.split(":")[0])));
  });

test("the check of the compiled theme finds small text on a phone", () => {
  // The second rule for a phone puts the small sizes of the first one right.
  const phone = "@media (width < 1024px) and (pointer: coarse)";
  const parts = sheet.split(phone);
  assert.equal(parts.length, 3);
  assert.equal(smallSizes(parts.slice(0, 2).join(phone)).length, 4);
});

test("the compiled theme has each house form", () => {
  assert.deepEqual(lostForms(sheet), []);
});

for (const [rule, text, planted] of [
  [".astryx-skeleton", "animation-name: none;", ""],
  [".astryx-skeleton", "opacity: 1;", "opacity: 0.25;"],
  [
    '.astryx-button[data-variant="secondary"]',
    "box-shadow: inset 0 0 0 1px var(--color-border-emphasized);",
    "",
  ],
  [
    '.astryx-button[data-variant="destructive"]',
    "box-shadow: inset 0 0 0 1px var(--color-error);",
    "box-shadow: none;",
  ],
  ['.astryx-button[data-variant="ghost"]', "text-decoration: underline;", ""],
])
  test(`the check of the forms finds ${rule} without ${text}`, () => {
    const start = sheet.indexOf(`${rule} {`);
    const faulty = sheet.slice(start).replace(text, planted);
    const found = lostForms(sheet.slice(0, start) + faulty);
    assert.equal(found.length, 1);
    assert.ok(found[0].startsWith(rule));
  });

test("each name on the list still has a colour of Astryx", () => {
  const foreign = new Set(foreignColours(sheet).map(([name]) => name));
  assert.deepEqual(
    [...LEFT_TO_ASTRYX.keys()].filter((name) => !foreign.has(name)),
    [],
  );
});
