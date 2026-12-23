// Find Mermaid fences in Markdown and parse them with Mermaid's own parser.
import { Window } from "happy-dom";
import MarkdownIt from "markdown-it";

// Mermaid sanitises labels while it parses, which needs a DOM at import time.
const window = new Window();
globalThis.window = window;
globalThis.document = window.document;
const { default: mermaid } = await import("mermaid");

// CommonMark decides what is a fence, as GitHub does.
const parser = new MarkdownIt({ html: true });

/** Return {line, source} for each mermaid fence; `line` is the fence's line. */
export function mermaidBlocks(markdown) {
  return parser
    .parse(markdown, {})
    .filter(
      (token) =>
        token.type === "fence" &&
        token.info.trim().split(/\s+/)[0] === "mermaid",
    )
    .map((token) => ({
      line: token.map[0] + 1,
      source: token.content.trimEnd(),
    }));
}

/** Return the parse error for a diagram, or null when it parses. */
export async function parseError(source) {
  try {
    await mermaid.parse(source);
    return null;
  } catch (error) {
    return error.message;
  }
}
