// Find Mermaid fences in Markdown and parse them with Mermaid's own parser.
import { Window } from "happy-dom";

// Mermaid sanitises labels while it parses, which needs a DOM at import time.
const window = new Window();
globalThis.window = window;
globalThis.document = window.document;
const { default: mermaid } = await import("mermaid");

/** Return {line, source} for each mermaid fence; `line` is the fence's line. */
export function mermaidBlocks(markdown) {
  const blocks = [];
  let open = null;
  markdown.split(/\r?\n/).forEach((text, index) => {
    if (open) {
      const body = text.replace(open.prefix, "");
      const close = body.trim();
      if (close.startsWith(open.fence) && /^(`+|~+)$/.test(close)) {
        if (open.mermaid) {
          blocks.push({ line: open.line, source: open.body.join("\n") });
        }
        open = null;
      } else {
        open.body.push(body);
      }
      return;
    }
    const match = text.match(/^([\s>]*)(`{3,}|~{3,})\s*([^\s`]*)/);
    if (!match) return;
    const [, indent, fence, language] = match;
    open = {
      fence,
      line: index + 1,
      mermaid: language === "mermaid",
      // Strip the fence's own indent or quote marker from each body line.
      prefix: new RegExp(
        indent.includes(">") ? "^\\s*(>\\s?)+" : `^ {0,${indent.length}}`,
      ),
      body: [],
    };
  });
  // An unclosed fence still renders to the end of the document.
  if (open?.mermaid) {
    blocks.push({ line: open.line, source: open.body.join("\n") });
  }
  return blocks;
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
