/**
 * Survey, the house design (docs/visuals.md), as an Astryx theme. Its colours
 * are colours.generated.json, an exact copy of a file that
 * projects/shared/design-system generates. Type no colour here.
 *
 * This is the authoring source. `pnpm theme` compiles it to `sheet.css` and
 * `sheet.js`, which the app imports. Rebuild and commit both after an edit.
 */
import { defineTheme } from "@astryxdesign/core/theme";
import { neutralTheme } from "@astryxdesign/theme-neutral";
import colours from "./colours.generated.json";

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
    // Astryx puts near-black text on a warning tag in both modes. On the light
    // `warn` of Survey that is 2.8:1, so it takes the text of a filled button.
    "--color-on-warning": "var(--color-on-accent)",
    "--radius-inner": "2px",
    "--radius-element": "2px",
    "--focus-outline-width": "2px",
    "--shadow-low": "none",
    "--shadow-med": "none",
    "--shadow-high": "none",
  },
  components: {
    // A tag has the corners of a control. Astryx draws it as a pill.
    badge: { base: { borderRadius: "var(--radius-inner)" } },
    // A link has the colour of the text, so a line marks it.
    link: { base: { textDecoration: "underline" } },
  },
});
