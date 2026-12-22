import { defineConfig } from "vite";

// The app is static files served under one path prefix on the friends lane.
// Assets live under the same prefix, so they stay on the route whose
// SecurityPolicy gates every byte. grimoire/web.py reads the prefix back out
// of the built index.html, so only this value sets where the app lives.
export const base = process.env.GRIMOIRE_BASE || "/";

export default defineConfig({
  base,
  // Oxc compiles TSX with the automatic runtime; no React plugin needed.
  oxc: { jsx: { runtime: "automatic" } },
  build: {
    outDir: "dist",
    target: "es2022",
    // Ship light-dark() and :dir() as Astryx wrote them. By default Vite lowers
    // CSS for the browsers that `target` implies, which rewrites both.
    cssTarget: false,
    // The Content-Security-Policy allows no inline script or style.
    assetsInlineLimit: 0,
    modulePreload: { polyfill: false },
    sourcemap: false,
    rolldownOptions: {
      // Libraries mark client components for React Server Components. This
      // app has no server, so the directive means nothing here.
      checks: { moduleLevelDirective: false },
    },
  },
  server: {
    proxy: { "/api": process.env.API_BASE || "http://localhost:8000" },
  },
});
