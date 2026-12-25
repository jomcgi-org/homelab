/**
 * Survey, the house design (docs/visuals.md), as an Astryx theme. Its colours
 * are colours.generated.json, an exact copy of a file that
 * projects/shared/design-system generates. Type no colour here: a layer is a
 * mix of a house colour, and a ring names one. theme-colours.test.mjs has the
 * list of the colours that stay with Astryx.
 *
 * This is the authoring source. `pnpm theme` compiles it to `sheet.css` and
 * `sheet.js`, which the app imports. Rebuild and commit both after an edit.
 */
import { defineTheme } from "@astryxdesign/core/theme";
import { neutralTheme } from "@astryxdesign/theme-neutral";
import colours from "./colours.generated.json";

// A layer of the ink: a hover, a press or the fill of a plain control.
const ink = (share: number) =>
  `color-mix(in srgb, var(--color-text-primary) ${share}%, transparent)`;
// The ground of a banner of a state, as the callout of the kit has it.
const tint = (state: string) =>
  `color-mix(in srgb, var(--color-${state}) 11%, var(--color-background-body))`;
const ring = (name: string, width = 2) =>
  `inset 0 0 0 ${width}px var(--color-${name})`;

// No text is under 14 px. The scale puts these five steps under it. A line
// keeps its 20 px, so a row does not grow.
const smallText = {
  "--font-size-4xs": "0.875rem",
  "--font-size-3xs": "0.875rem",
  "--font-size-2xs": "0.875rem",
  "--font-size-xs": "0.875rem",
  "--font-size-sm": "0.875rem",
  "--text-supporting-leading": "1.4286",
  "--text-heading-5-leading": "1.4286",
  "--text-heading-6-leading": "1.4286",
};

// The line at the start of a banner has the colour of its kind.
const startLine = (status: string) => ({
  borderInlineStart: `2px solid var(--color-border-${status})`,
});

// Astryx makes the second text of these components darker, for its own grey
// fill. On the band the usual second text is clear, so they take it back.
const usualSecondText = { "--color-text-secondary": "inherit" };

// A plain button has a frame, and a hover makes it thicker. The frame is a
// shadow inside the button, so no size changes. A busy button is disabled too,
// but it keeps its usual frame, so a press does not make the frame flash.
const DISABLED = ':is(:disabled, [aria-disabled="true"])';
const framed = (name: string) => ({
  boxShadow: ring(name, 1),
  ":hover": { boxShadow: ring(name) },
  [`${DISABLED}:not([aria-busy="true"])`]: { boxShadow: ring("border", 1) },
});
// A finger has no hover. Without this, the thick frame stays after a tap.
const framedForTouch = (name: string) => ({
  ":hover": { boxShadow: ring(name, 1) },
});

export const sheetTheme = defineTheme({
  name: "sheet",
  extends: neutralTheme,
  // The app loads no font file, so a device without a font shows its fallback.
  typography: {
    scale: { base: 16, ratio: 1.2 },
    body: { family: "Source Sans 3", fallbacks: "system-ui, sans-serif" },
    heading: {
      family: "Source Serif 4",
      fallbacks: "Georgia, serif",
      weight: "semibold",
    },
    code: { family: "JetBrains Mono", fallbacks: "ui-monospace, monospace" },
  },
  // A card, a dialog and a sheet are square. The scale has one factor for all
  // corners, so the 2 px of a control are tokens below.
  radius: { base: 4, multiplier: 0 },
  motion: { fast: 90, medium: 140, slow: 200, ratio: 0.75 },
  tokens: {
    ...(colours as Record<keyof typeof colours, [string, string]>),
    ...smallText,
    "--color-neutral": [ink(6), ink(10)],
    "--color-overlay-hover": ink(5),
    "--color-overlay-pressed": ink(10),
    "--color-success-muted": tint("success"),
    "--color-warning-muted": tint("warning"),
    "--color-error-muted": tint("error"),
    "--color-tint-hover": "var(--color-text-primary)",
    "--shadow-inset-hover": ring("border-emphasized"),
    "--shadow-inset-selected": ring("accent"),
    "--shadow-inset-success": ring("success"),
    "--shadow-inset-warning": ring("warning"),
    "--shadow-inset-error": ring("error"),
    "--radius-inner": "2px",
    "--radius-element": "2px",
    "--focus-outline-width": "2px",
    "--shadow-low": "none",
    "--shadow-med": "none",
    "--shadow-high": "none",
  },
  localTokens: {
    "--astryx-theme-neutral-color-status-fill-accent": "var(--color-accent)",
  },
  // The neutral theme has a scale of its own for a phone or a tablet, with text
  // of 7 px to 12 px. A theme cannot take out a rule of its base, so this rule
  // comes after it and wins.
  adaptations: {
    rules: [
      {
        when: { pointer: "coarse", width: { below: "lg" } },
        value: { tokens: smallText },
      },
      {
        when: { pointer: "coarse" },
        value: {
          components: {
            button: {
              "variant:secondary": framedForTouch("border-emphasized"),
              "variant:destructive": framedForTouch("error"),
            },
          },
        },
      },
    ],
  },
  components: {
    item: { selected: usualSecondText },
    "tree-list-item": { selected: usualSecondText },
    "file-input": { "mode:dropzone": usualSecondText },
    citation: { "variant:number": usualSecondText },
    banner: {
      "status:info": startLine("info"),
      "status:success": startLine("success"),
      "status:warning": startLine("warning"),
      "status:error": startLine("error"),
    },
    // A tag has the corners of a control. Astryx draws it as a pill.
    badge: { base: { borderRadius: "var(--radius-inner)" } },
    // A ghost button has no frame, so a line marks its words as in a link. A
    // spinner hides the words, and the line goes with them.
    button: {
      "variant:secondary": framed("border-emphasized"),
      "variant:destructive": framed("error"),
      "variant:ghost": {
        textDecoration: "underline",
        [`:is(${DISABLED}, [aria-busy="true"])`]: {
          textDecoration: "none",
        },
      },
    },
    // A link has the colour of the text, so a line marks it.
    link: { base: { textDecoration: "underline" } },
    // The loading form of the kit stands still. Astryx draws a skeleton at 25%
    // and lets it pulse with the motion scale, which is too fast for a pulse.
    skeleton: { base: { opacity: "1", animationName: "none" } },
  },
});
