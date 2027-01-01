import { readFile } from "node:fs/promises";
import { resolve } from "node:path";
import type { Plugin } from "vite";
import { matchRedirect, redirectRules } from "../check/redirects.mjs";

const entry = (target: string) =>
  target.endsWith("/") ? `${target}index.html` : `${target}.html`;

/** Only the development server serves invented data. Builds contain none. */
export function factoryFixtures(): Plugin {
  const fixtures = resolve(process.cwd(), "../../factory-storyboard/fixtures");
  return {
    name: "factory-fixtures",
    apply: "serve",
    configureServer(server) {
      server.middlewares.use("/data/factory", async (request, response) => {
        const path = request.url?.split("?")[0] ?? "";
        response.setHeader("Content-Type", "application/json; charset=utf-8");
        response.setHeader("Cache-Control", "no-store");
        if (
          /^\/(manifest\.json|experiments\.json|objects\/[a-f0-9]{64}\.json)$/.test(
            path,
          )
        ) {
          try {
            response.end(await readFile(resolve(fixtures, path.slice(1))));
            return;
          } catch {
            /* A missing object is an ordinary unavailable state. */
          }
        }
        response.statusCode = 404;
        response.end(JSON.stringify({ error: "Not available" }));
      });
      const rules = redirectRules(server.config.publicDir);
      const entries = new Set(
        rules.filter(({ status }) => status === 200).map(({ to }) => entry(to)),
      );
      server.middlewares.use((request, response, next) => {
        const path = request.url?.split("?")[0] ?? "";
        if (path !== "/factory" && !path.startsWith("/factory/")) return next();
        const rule = matchRedirect(rules, path);
        if (rule?.status === 200) request.url = entry(rule.to);
        else if (path === "/factory/") request.url = entry(path);
        else if (!entries.has(path)) {
          // Stop Vite's SPA fallback from serving the site's root index.
          response.statusCode = 404;
          response.end();
          return;
        }
        next();
      });
    },
  };
}
