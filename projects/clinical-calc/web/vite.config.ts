import { defineConfig } from "vite";

export default defineConfig({
  // The site is at the root of its host, and /docs/ uses the same assets.
  base: "/",
  // Each address is a file. An unknown one is no view.
  appType: "mpa",
  oxc: { jsx: { runtime: "automatic" } },
  build: {
    outDir: "dist",
    target: "es2022",
    // Ship light-dark() as the design tokens have it.
    cssTarget: false,
    assetsInlineLimit: 0,
    modulePreload: { polyfill: false },
    rolldownOptions: {
      input: {
        calculator: "index.html",
        docs: "docs/index.html",
        api: "docs/api/index.html",
        "not-found": "404.html",
      },
    },
  },
});
