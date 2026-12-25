// Two chat hosts: what T3 Code 0.1.15-fork.1 puts at the start of the head of
// a frame, in its light and in its dark default theme. README.md, "Facts of
// the chat host", says where each part comes from.

/** Each variable that the host sets on the root. */
export const NAMES = [
  ..."background foreground border input ring radius font-sans font-mono".split(
    " ",
  ),
  ..."muted card popover secondary primary accent accent-surface destructive warning success info code"
    .split(" ")
    .flatMap((name) => [name, `${name}-foreground`]),
  ..."destructive-surface warning-surface code-background".split(" "),
  ...Array.from({ length: 6 }, (_, i) => `chart-${i + 1}`),
];

/** The colours that the bridge reads, and the two fonts. */
const THEMES = {
  light: {
    background: "#fcfcfc",
    foreground: "#27272a",
    "muted-foreground": "#71717b",
    card: "#ffffff",
    border: "#e4e4e7",
    ring: "#1b4ed8",
    "destructive-foreground": "#c10007",
    "warning-foreground": "#bb4d00",
    "success-foreground": "#047857",
  },
  dark: {
    background: "#0a0a0a",
    foreground: "#f5f5f5",
    "muted-foreground": "#818181",
    card: "#111111",
    border: "#191919",
    ring: "#346bf1",
    "destructive-foreground": "#ff6467",
    "warning-foreground": "#ffb900",
    "success-foreground": "#34d399",
  },
};
const FONTS = {
  "font-sans":
    '-apple-system, BlinkMacSystemFont, "Segoe UI", system-ui, sans-serif',
  "font-mono":
    '"SF Mono", "SFMono-Regular", Menlo, Consolas, "Liberation Mono", monospace',
};

/** The rules after the variables. The 8 px are the gutter. */
const BASE = `html{box-sizing:border-box;padding:8px;background:var(--background);color:var(--foreground);font-family:var(--font-sans);font-size:14px;line-height:1.5}
body{margin:0}code,kbd,pre,samp{font-family:var(--font-mono)}
:where(:focus-visible){outline:2px solid var(--ring)}:focus-visible{outline-width:2px!important;outline-offset:-2px!important}`;

export const HOSTS = Object.fromEntries(
  Object.entries(THEMES).map(([scheme, colours]) => {
    const variables = { ...colours, ...FONTS };
    const lines = Object.entries(variables).map(
      ([name, value]) => `--${name}:${value};`,
    );
    return [
      scheme,
      {
        variables,
        css: `:root{color-scheme:${scheme};${lines.join("")}}\n${BASE}`,
      },
    ];
  }),
);

/** The document as the host serves it: its sheet comes before the page's. */
export const inHost = (html, scheme) =>
  html.replace(
    "<head>",
    `<head><style id="t3-theme">${HOSTS[scheme].css}</style>`,
  );

/** The header that the host sends with a frame. */
export const POLICY =
  "sandbox allow-scripts allow-forms allow-popups allow-downloads";
