import { defineConfig } from "vite";

export default defineConfig({
  base: "/",
  oxc: { jsx: { runtime: "automatic" } },
  build: {
    outDir: "dist",
    target: "es2022",
    // Ship light-dark() and :dir() as Astryx wrote them. By default Vite lowers
    // CSS for the browsers that `target` implies, which rewrites both.
    cssTarget: false,
    assetsInlineLimit: 0,
    modulePreload: { polyfill: false },
    rolldownOptions: { checks: { moduleLevelDirective: false } },
  },
});
