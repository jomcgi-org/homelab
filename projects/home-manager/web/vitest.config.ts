import { defineConfig } from "vitest/config";

export default defineConfig({
  oxc: { jsx: { runtime: "automatic" } },
  test: {
    environment: "happy-dom",
    include: ["src/tests/*.test.{ts,tsx}"],
    css: false,
    // A hosted executor with much load is slow.
    testTimeout: 20_000,
  },
});
