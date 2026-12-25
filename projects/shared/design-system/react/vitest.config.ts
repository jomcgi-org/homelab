import { defineConfig } from "vitest/config";

export default defineConfig({
  test: {
    include: ["test/**/*.test.{ts,tsx}"],
    css: false,
    // A browser or a bundler that starts on a busy executor.
    testTimeout: 120_000,
    hookTimeout: 120_000,
  },
});
