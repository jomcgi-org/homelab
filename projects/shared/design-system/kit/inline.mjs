// Makes one self-contained HTML file for a frame in a chat reply: the kit, the
// host bridge and a fragment with one figure. README.md, "A figure in a chat
// frame", has the facts of the host.
// Usage: node inline.mjs <fragment.html> <output.html>
import { readFileSync, writeFileSync } from "node:fs";
import { resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { build } from "./build.mjs";

const read = (path) => readFileSync(new URL(path, import.meta.url), "utf8");

/** The generated file that takes the colours and the font of the host. */
export const BRIDGE = "../tokens/survey/t3-bridge.css";

/** The host takes a document of this many characters or fewer. */
export const LIMIT = 512_000;

/** Tags of a document, of a page and of a part that loads a file. */
const REFUSED =
  `html head body title meta base link style script main header section footer
  iframe object embed img image picture video audio`.split(/\s+/);

const PARTS = {
  "claim (figcaption.claim)": /<figcaption\s[^>]*class="claim"/i,
  "chart (table[data-chart])": /<table\s[^>]*data-chart=/i,
  "source line (p.source)": /<p\s[^>]*class="source"/i,
};

/** What keeps a fragment out of a chat frame, one line for each fault. */
export function fragmentFaults(fragment) {
  const text = fragment.replace(/<!--[\s\S]*?-->/g, "").trim();
  const tags = [...text.matchAll(/<([a-z][\w-]*)/gi)].map((match) =>
    match[1].toLowerCase(),
  );
  const faults = REFUSED.filter((tag) => tags.includes(tag)).map(
    (tag) => `a ${tag} tag`,
  );
  if (/<[^>]*\sstyle\s*=/i.test(text)) faults.push("a style attribute");
  if (
    !/^<figure\s[^>]*class="figure"[\s\S]*<\/figure>$/i.test(text) ||
    tags.filter((tag) => tag === "figure").length !== 1
  )
    faults.push("something other than one figure.figure");
  for (const [part, pattern] of Object.entries(PARTS))
    if (!pattern.test(text)) faults.push(`no ${part}`);
  return faults;
}

/** The kit without its font faces, because the host owns the font. */
function kit() {
  const { "kit.css": css, "kit.js": js } = build();
  const parts = css.split(read("src/pieces/fonts.css"));
  if (parts.length !== 2) throw new Error("kit.css does not hold fonts.css");
  return { css: parts.join(""), js };
}

/** Returns the document of a fragment. Throws when the host cannot show it. */
export function inline(fragment) {
  const faults = fragmentFaults(fragment);
  if (faults.length)
    throw new Error(`the fragment has ${faults.join(", and ")}`);
  const { css, js } = kit();
  const claim = /<figcaption[^>]*>([\s\S]*?)<\/figcaption>/i.exec(fragment)[1];
  const title = claim
    .replace(/<[^>]*>/g, "")
    .replace(/\s+/g, " ")
    .trim();
  const html = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>${title}</title>
<style>
${css}
${read("inline/frame.css")}
${read(BRIDGE)}</style>
</head>
<body>
${fragment.trim()}
<script>
${js}</script>
</body>
</html>
`;
  if (html.length > LIMIT)
    throw new Error(
      `the file has ${html.length} characters, and the host takes ${LIMIT}`,
    );
  return html;
}

if (resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  const [from, to] = process.argv.slice(2);
  if (!to) {
    console.error("Usage: node inline.mjs <fragment.html> <output.html>");
    process.exit(2);
  }
  try {
    const html = inline(readFileSync(from, "utf8"));
    writeFileSync(to, html);
    console.log(`${to}: ${html.length} of ${LIMIT} characters`);
  } catch (error) {
    console.error(`${from}: ${error.message}`);
    process.exit(1);
  }
}
