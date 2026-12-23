// Parse every Mermaid fence in tracked Markdown, so a diagram that GitHub
// cannot render fails pr-checks.
import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";

import { mermaidBlocks, parseError } from "./mermaid_lib.mjs";

async function main() {
  const root = process.env.BUILD_WORKSPACE_DIRECTORY ?? process.cwd();
  const files = execFileSync(
    "git",
    ["ls-files", "-z", "-co", "--exclude-standard", "--", "*.md"],
    { cwd: root, encoding: "utf8", maxBuffer: 16 * 1024 * 1024 },
  )
    .split("\0")
    .filter(Boolean);
  let total = 0;
  let failed = 0;
  for (const file of files) {
    let markdown;
    try {
      markdown = readFileSync(resolve(root, file), "utf8");
    } catch (error) {
      if (error.code === "ENOENT") continue; // Deleted but not yet staged.
      throw error;
    }
    for (const { line, source } of mermaidBlocks(markdown)) {
      total += 1;
      const error = await parseError(source);
      if (error) {
        failed += 1;
        console.error(`${file}:${line}: Mermaid cannot parse this diagram`);
        console.error(`${error}\n`);
      }
    }
  }
  console.log(`check_mermaid: ${total} diagrams, ${failed} failed`);
  // No diagrams at all means the scan is broken, not that the docs are clean.
  process.exitCode = failed > 0 || total === 0 ? 1 : 0;
}

await main();
