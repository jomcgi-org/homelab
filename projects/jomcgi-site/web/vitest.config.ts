import { resolve } from "node:path";
import { searchForWorkspaceRoot } from "vite";
import { homeDefines } from "./site-inputs.mjs";
import { defineConfig } from "vitest/config";
import { svelte } from "@sveltejs/vite-plugin-svelte";
import { blogContent } from "./blog-content.mjs";

export default defineConfig({
  plugins: [blogContent(), svelte({ configFile: false })],
  resolve: { conditions: ["browser"] },
  define: homeDefines,
  oxc: { jsx: { runtime: "automatic" } },
  // Bazel provides the sibling fixtures without pnpm-workspace.yaml. Allow
  // their raw glob imports even when Vite treats this package as its root.
  server: {
    fs: {
      allow: [
        searchForWorkspaceRoot(process.cwd()),
        resolve(process.cwd(), "../../factory-storyboard/fixtures"),
      ],
    },
  },
  test: {
    environment: "happy-dom",
    include: ["src/**/*.test.tsx"],
    setupFiles: ["src/setup.ts"],
    css: false,
    // A hosted executor with much load took 6.5 seconds for a test with no fault.
    testTimeout: 15_000,
    // Node cannot load the TypeScript and the CSS of this package.
    server: { deps: { inline: ["@homelab/design-system-react"] } },
  },
});
