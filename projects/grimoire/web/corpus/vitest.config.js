import { defineConfig } from "vitest/config";
import { svelte } from "@sveltejs/vite-plugin-svelte";
import { alias } from "./vite.config.js";

export default defineConfig({
  plugins: [svelte({ configFile: false, compilerOptions: { hmr: false } })],
  resolve: { conditions: ["browser"], alias },
  test: {
    // The unit tests run in node, as they did at the hub. src/app/dom.test.js
    // asks for happy-dom in its first line.
    environment: "node",
    environmentOptions: {
      happyDOM: {
        url: "https://grimoire.invalid/",
        settings: {
          handleDisabledFileLoadingAsSuccess: true,
          disableCSSFileLoading: true,
          disableJavaScriptFileLoading: true,
        },
      },
    },
    include: ["src/**/*.test.js"],
    css: false,
  },
});
