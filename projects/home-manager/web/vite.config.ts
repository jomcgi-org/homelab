import { defineConfig } from "vite";

export default defineConfig({
  base: "/",
  oxc: { jsx: { runtime: "automatic" } },
  build: {
    outDir: "dist",
    target: "es2022",
    // Ship light-dark() as the design tokens have it.
    cssTarget: false,
    assetsInlineLimit: 0,
    modulePreload: { polyfill: false },
  },
  // `npm run dev` with a server on :8080. The server trusts these headers from
  // Envoy Gateway, so a local one needs them too.
  server: {
    proxy: {
      "/api": {
        target: "http://127.0.0.1:8080",
        headers: {
          "X-Home-User": "dev",
          "X-Home-Name": "Joe",
          "X-Home-Email": "joe@example.com",
        },
      },
    },
  },
});
