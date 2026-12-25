import { defineConfig } from "vitest/config";

export default defineConfig({
  oxc: { jsx: { runtime: "automatic" } },
  test: {
    environment: "happy-dom",
    include: ["src/**/*.test.{js,ts,tsx}"],
    setupFiles: ["src/test/setup.ts"],
    css: false,
    // A busy CI executor runs a test many times slower than a laptop does.
    // A test that passes ends as fast as before.
    testTimeout: 30_000,
    hookTimeout: 30_000,
  },
});
