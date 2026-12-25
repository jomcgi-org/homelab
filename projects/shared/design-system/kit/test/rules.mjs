// The rules of the source files that need no browser. Each function returns
// one line for each fault.

// Every named colour of CSS, and the system colours. `transparent` and
// `currentColor` name no colour of their own, so they are not here.
const NAMES = `aliceblue antiquewhite aqua aquamarine azure beige bisque black
  blanchedalmond blue blueviolet brown burlywood cadetblue chartreuse chocolate
  coral cornflowerblue cornsilk crimson cyan darkblue darkcyan darkgoldenrod
  darkgray darkgreen darkgrey darkkhaki darkmagenta darkolivegreen darkorange
  darkorchid darkred darksalmon darkseagreen darkslateblue darkslategray
  darkslategrey darkturquoise darkviolet deeppink deepskyblue dimgray dimgrey
  dodgerblue firebrick floralwhite forestgreen fuchsia gainsboro ghostwhite gold
  goldenrod gray green greenyellow grey honeydew hotpink indianred indigo ivory
  khaki lavender lavenderblush lawngreen lemonchiffon lightblue lightcoral
  lightcyan lightgoldenrodyellow lightgray lightgreen lightgrey lightpink
  lightsalmon lightseagreen lightskyblue lightslategray lightslategrey
  lightsteelblue lightyellow lime limegreen linen magenta maroon
  mediumaquamarine mediumblue mediumorchid mediumpurple mediumseagreen
  mediumslateblue mediumspringgreen mediumturquoise mediumvioletred midnightblue
  mintcream mistyrose moccasin navajowhite navy oldlace olive olivedrab orange
  orangered orchid palegoldenrod palegreen paleturquoise palevioletred
  papayawhip peachpuff peru pink plum powderblue purple rebeccapurple red
  rosybrown royalblue saddlebrown salmon sandybrown seagreen seashell sienna
  silver skyblue slateblue slategray slategrey snow springgreen steelblue tan
  teal thistle tomato turquoise violet wheat white whitesmoke yellow yellowgreen
  accentcolor accentcolortext activetext buttonborder buttonface buttontext
  canvas canvastext field fieldtext graytext highlight highlighttext linktext
  mark marktext selecteditem selecteditemtext visitedtext`.split(/\s+/);
const NAME = new RegExp(`(?<![\\w.-])(?:${NAMES.join("|")})(?![\\w-])`, "gi");
// A hex colour, but not a character reference such as &#8722;.
const HEX = /(?<!&)#(?:[\da-f]{8}|[\da-f]{6}|[\da-f]{3,4})(?![\w-])/gi;
const FUNCTION =
  /(?<![\w-])(?:rgba?|hsla?|hwb|lab|lch|oklab|oklch|color|device-cmyk)\(/gi;

const literals = (text, kinds) =>
  kinds.flatMap((kind) => text.match(kind) ?? []);
const fault = (value) => `colour literal: ${value}`;

/** Colour literals in the attributes and the text of HTML or SVG. */
function markupLiterals(markup) {
  const paints = [
    ...markup.matchAll(
      /\s(?:fill|stroke|color|bgcolor|bordercolor|link|vlink|alink|text|stop-color|flood-color|lighting-color|content)\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'>]+))/gi,
    ),
  ].map((match) => match[1] ?? match[2] ?? match[3]);
  return [
    // A link to a part of a page, such as #add, is no colour.
    ...literals(markup.replace(/\shref\s*=\s*(["'])#.*?\1/gi, ""), [
      HEX,
      FUNCTION,
    ]),
    // A name that is the whole value: "black", and never "black and white".
    ...paints.filter((value) => NAMES.includes(value.trim().toLowerCase())),
  ];
}

export function cssFaults(css) {
  const text = css.replace(/\/\*[\s\S]*?\*\//g, " ");
  const found = [];
  // A drawing in a data: URL can hold a colour too. A mask needs none.
  const plain = text.replace(/"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'/g, (part) => {
    if (part.startsWith("data:", 1))
      found.push(...markupLiterals(decodeURIComponent(part.slice(1, -1))));
    return '""';
  });
  for (const [, value] of plain.matchAll(/[\w-]+\s*:\s*([^;{}]+)(?=[;}])/g))
    found.push(...literals(value, [HEX, FUNCTION, NAME]));
  return found.map(fault);
}

/** `\bstyle\b` covers .style, setAttribute("style") and a style element. */
export function scriptFaults(js) {
  const text = js.replace(/\/\*[\s\S]*?\*\/|(?<!:)\/\/.*/g, " ");
  const strings = text.match(/"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|`[^`]*`/g);
  return [
    ...literals(text, [HEX, FUNCTION]).map(fault),
    ...literals((strings ?? []).join(" "), [NAME]).map(fault),
    ...(text.match(/\bstyle\b|\bcssText\b|\badoptedStyleSheets\b/gi) ?? []).map(
      (word) => `the script sets a style: ${word}`,
    ),
  ];
}

export const KIT_CSS = "https://artifact.jomcgi.dev/_lib/kit.css";

/** The longest text of a cell that is no sentence, in characters. */
const SHORT = 60;

/** Each long cell without the class that gives a sentence its room. */
function cellFaults(html) {
  // The end tag of a cell can be left out.
  const cells = html.matchAll(
    /<td\b((?:"[^"]*"|'[^']*'|[^"'>])*)>([\s\S]*?)(?=<\/?t[dhr]\b|<\/t(?:able|body|foot)\b|$)/gi,
  );
  return [...cells].flatMap(([, attributes, content]) => {
    const text = content
      .replace(/<[^>]*>/g, "")
      .replace(/&[#\w]+;/g, "_")
      .replace(/\s+/g, " ")
      .trim();
    const names = /\sclass\s*=\s*(?:"([^"]*)"|'([^']*)'|(\S+))/i.exec(
      attributes,
    );
    const classes = (names?.[1] ?? names?.[2] ?? names?.[3] ?? "").split(/\s+/);
    return text.length > SHORT && !classes.includes("prose")
      ? [
          `a td of ${text.length} characters without the class prose: ${text.slice(0, 30)}`,
        ]
      : [];
  });
}

export function pageFaults(html) {
  const text = html.replace(/<!--[\s\S]*?-->/g, " ");
  const tags = text.match(/<[a-z](?:"[^"]*"|'[^']*'|[^"'>])*>/gi) ?? [];
  const faults = [...markupLiterals(text).map(fault), ...cellFaults(text)];
  for (const tag of tags) {
    const bare = tag.replace(/"[^"]*"|'[^']*'/g, '""');
    if (/^<style\b/i.test(tag)) faults.push("a style block");
    if (/\sstyle\s*=/i.test(bare)) faults.push(`a style attribute: ${tag}`);
  }
  const sheets = tags
    .filter((tag) => /^<link\b/i.test(tag) && /stylesheet/i.test(tag))
    .map((tag) => /\shref\s*=\s*["']([^"']*)/i.exec(tag)?.[1]);
  if (sheets.join() !== KIT_CSS)
    faults.push(`stylesheets other than kit.css alone: ${sheets.join(", ")}`);
  return faults;
}

/** The state language: README.md "States". */
export const STATES = {
  queued: "Queued",
  running: "Running",
  review: "In review",
  merging: "Merging",
  merged: "Merged",
  shipped: "Shipped",
  blocked: "Blocked",
  failed: "Failed",
  stopped: "Stopped",
};
