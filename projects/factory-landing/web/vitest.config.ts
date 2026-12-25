import { defineConfig } from "vitest/config";

export default defineConfig({
  oxc: { jsx: { runtime: "automatic" } },
  test: {
    environment: "happy-dom",
    include: ["src/**/*.test.tsx"],
    setupFiles: ["src/setup.ts"],
    // contrast.test.tsx reads the text of the stylesheets.
    css: { include: /\.css\?raw$/ },
  },
});
