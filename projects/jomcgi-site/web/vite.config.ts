import { homeDefines } from "./site-inputs.mjs";
import { resolve } from "node:path";
import { defineConfig } from "vite";
import { svelte } from "@sveltejs/vite-plugin-svelte";
import { blogContent, manifest } from "./blog-content.mjs";
import { factoryFixtures } from "./factory-fixtures.ts";
import { built } from "./src/sections.ts";

// Every page is its own HTML entry, so each route ships only its own chunks.
// Hashed files go under /assets/, which public/_headers caches forever.
//
// Under Bazel the sources are symlinks into the sandbox. Absolute entries from
// the working directory keep Rolldown's page names inside the build root.
const page = (file: string) => resolve(process.cwd(), file);
// A section that is not live has no input, so none of its code ships.
const pages = (inputs: Record<string, string>) =>
  Object.fromEntries(
    Object.entries(inputs)
      .filter(([, file]) => built(file))
      .map(([name, file]) => [name, page(file)]),
  );

export default defineConfig({
  define: homeDefines,
  base: "/",
  resolve: { conditions: ["browser", "module", "import", "default"] },
  plugins: [
    blogContent(),
    svelte({ configFile: false }),
    factoryFixtures(),
    {
      name: "stars-module-worker",
      apply: "build",
      enforce: "pre",
      async resolveId(source, importer) {
        if (
          !importer?.endsWith("/stars-map.tsx") ||
          source !== "maplibre-gl/dist/maplibre-gl-worker.mjs?worker&url"
        )
          return;
        const worker = await this.resolve(
          source.slice(0, source.indexOf("?")),
          importer,
        );
        if (!worker) this.error("Cannot resolve the Stars map worker");
        return "\0stars-worker-url:" + worker.id;
      },
      load(id) {
        const prefix = "\0stars-worker-url:";
        if (!id.startsWith(prefix)) return;
        // Emit the worker in the page graph so Rolldown shares its MapLibre dependencies.
        const ref = this.emitFile({
          type: "chunk",
          id: id.slice(prefix.length),
          name: "maplibre-gl-worker-csp2",
        });
        return `export default import.meta.ROLLUP_FILE_URL_${ref}`;
      },
    },
  ],
  oxc: { jsx: { runtime: "automatic" } },
  // The pre-render must compile this package: its files are TypeScript and CSS.
  ssr: { noExternal: ["@homelab/design-system-react"] },
  worker: {
    rolldownOptions: {
      output: {
        // The CSP travels with the immutable worker response. Rotate its URL
        // when the policy changes, even when the worker bytes are identical.
        entryFileNames: ({ name }) =>
          name === "maplibre-gl-worker"
            ? "assets/[name]-csp2-[hash].js"
            : "assets/[name]-[hash].js",
      },
    },
  },
  build: {
    outDir: "dist",
    manifest: true,
    target: "es2022",
    // Ship light-dark() and :dir() as Astryx wrote them. By default Vite lowers
    // CSS for the browsers that `target` implies, which rewrites both.
    cssTarget: false,
    assetsInlineLimit: 0,
    modulePreload: { polyfill: false },
    rolldownOptions: {
      input: pages({
        index: "index.html",
        factory: "factory/index.html",
        "factory-work": "factory/work.html",
        "factory-metrics": "factory/metrics.html",
        "factory-experiments": "factory/experiments.html",
        "factory-run": "factory/experiments/run.html",
        "factory-project": "factory/goals/project.html",
        "factory-issue": "factory/issues/issue.html",
        "factory-session": "factory/sessions/session.html",
        "factory-models": "factory/models/index.html",
        "404": "404.html",
        cv: "cv.html",
        scotland: "scotland.html",
        "scotland-privacy": "scotland/privacy.html",
        "scotland-terms": "scotland/terms.html",
        "scotland-support": "scotland/support.html",
        slop: "slop.html",
        blog: "blog.html",
        ...Object.fromEntries(
          manifest.map(({ slug }) => [`blog/${slug}`, `blog/${slug}.html`]),
        ),
        "llm-leaderboard": "llm-leaderboard.html",
        homelab: "homelab.html",
        trips: "trips.html",
        trip: "trip.html",
        "trip-day": "trip-day.html",
        "trip-timeline": "trip-timeline.html",
        hikes: "hikes.html",
        stars: "stars.html",
        grimoire: "grimoire.html",
        "grimoire-chat": "grimoire/chat.html",
      }),
      checks: { moduleLevelDirective: false },
    },
  },
});
