import { defineConfig } from "vite";
import { svelte } from "@sveltejs/vite-plugin-svelte";
import { fileURLToPath } from "node:url";

const here = (path) => fileURLToPath(new URL(path, import.meta.url));

// The views are the hub's SvelteKit routes, built as one client-side bundle.
// These aliases stand in for the SvelteKit modules they import.
export const alias = {
  $lib: here("./src/lib"),
  "$app/state": here("./src/app/page.svelte.js"),
  "$app/stores": here("./src/app/stores.js"),
  "$app/navigation": here("./src/app/navigation.js"),
  "@sveltejs/kit": here("./src/app/kit.js"),
  "@homelab/design-system": here("./design-system"),
};

export default defineConfig({
  // The corpus service serves the bundle at the root of its host.
  base: "/",
  plugins: [svelte({ configFile: false })],
  // Svelte's `browser` export is the client runtime.
  resolve: { conditions: ["browser", "module", "import", "default"], alias },
  build: {
    outDir: "dist",
    target: "es2022",
    assetsInlineLimit: 0,
    modulePreload: { polyfill: false },
    sourcemap: false,
  },
  optimizeDeps: { esbuildOptions: { target: "es2022" } },
  server: {
    proxy: { "/api": process.env.API_BASE || "http://localhost:8000" },
  },
});
