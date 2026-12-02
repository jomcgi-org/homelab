// Offline browser for the built-site acceptance test (browser.test.mjs).
import chromium, { inflate } from "@sparticuz/chromium";
import { chromium as playwright } from "playwright";
import { once } from "node:events";
import { readFile, writeFile } from "node:fs/promises";
import { createServer } from "node:http";
import { extname, join, resolve } from "node:path";
import { tmpdir } from "node:os";
import { fileURLToPath } from "node:url";

export async function withSiteBrowser({ assets = {} }, check) {
  const headers = await readFile("public/_headers", "utf8");
  const policy = headers.match(/Content-Security-Policy: (.+)/)[1];
  // A route with its own policy (the map pages) is served with that policy,
  // as the host does. Maps load on arrival, so the site policy would block
  // them here but not in production.
  const routePolicies = new Map(
    [
      ...headers.matchAll(
        /^((?:\/[a-z-]+)+)\n(?:  .*\n)*?  Content-Security-Policy: (.+)$/gm,
      ),
    ].map(([, route, value]) => [route, value]),
  );
  // An exact route wins over its first segment (/trips/x).
  const policyFor = (path) =>
    routePolicies.get(path.replace(/\.html$/, "")) ??
    routePolicies.get("/" + path.split("/")[1].replace(/\.html$/, "")) ??
    policy;
  const server = createServer(async (req, res) => {
    try {
      const path = new URL(req.url, "http://localhost").pathname;
      const root = resolve("dist");
      let relative = path;
      if (relative === "/") relative = "/index.html";
      else if (!extname(relative)) relative += ".html";
      const file = assets[path] ?? resolve(root, "." + relative);
      if (!assets[path] && !file.startsWith(root + "/"))
        throw new Error("invalid asset path");
      res.setHeader(
        "Content-Type",
        { ".html": "text/html", ".js": "text/javascript", ".css": "text/css" }[
          extname(file)
        ] ?? "application/octet-stream",
      );
      res.setHeader("Content-Security-Policy", policyFor(path));
      res.end(await readFile(file));
    } catch {
      res.writeHead(404).end();
    }
  });
  let browser;
  try {
    server.listen(0, "127.0.0.1");
    await once(server, "listening");
    const origin = `http://127.0.0.1:${server.address().port}`;
    const executablePath =
      process.env.CHROMIUM_PATH ?? (await chromium.executablePath());
    const env = { ...process.env };
    if (!process.env.CHROMIUM_PATH) {
      // Supply the browser's pinned native libraries and fonts even on a
      // minimal Linux build worker. No system browser or download is needed.
      await inflate(
        fileURLToPath(
          new URL(
            "../bin/al2023.tar.br",
            import.meta.resolve("@sparticuz/chromium"),
          ),
        ),
      );
      env.LD_LIBRARY_PATH = [join(tmpdir(), "al2023/lib"), env.LD_LIBRARY_PATH]
        .filter(Boolean)
        .join(":");
    }
    // The packaged fonts.conf hard-codes /tmp/fonts. Bazel sets TMPDIR,
    // so point fontconfig at the actual extraction directory instead.
    const fonts = await inflate(
      fileURLToPath(
        new URL(
          "../bin/fonts.tar.br",
          import.meta.resolve("@sparticuz/chromium"),
        ),
      ),
    );
    const xml = (value) =>
      value.replace(/[&<>"']/g, (c) => `&#${c.charCodeAt(0)};`);
    env.FONTCONFIG_FILE = join(tmpdir(), "docs-fonts.conf");
    await writeFile(
      env.FONTCONFIG_FILE,
      `<?xml version="1.0"?><!DOCTYPE fontconfig SYSTEM "fonts.dtd">
<fontconfig><dir>${xml(fonts)}</dir><cachedir>${xml(join(tmpdir(), "fonts-cache"))}</cachedir></fontconfig>`,
    );
    // Do not use chromium.args: its serverless defaults disable web security.
    // Playwright's defaults keep CSP and normal origin checks enabled.
    browser = await playwright.launch({
      executablePath,
      env,
      args: ["--disable-dev-shm-usage"],
      headless: true,
    });
    // Service workers would serve requests that the route below cannot see.
    const context = await browser.newContext({ serviceWorkers: "block" });
    const page = await context.newPage();
    const unexpected = [];
    // Only a map page may reach the tile host. On any other page a tile
    // request stays unexpected. Playwright does not route data: or blob:
    // URLs; each page's CSP, which the test asserts, governs blob: workers.
    const mapPage = () =>
      /^\/(stars|hikes|trips)(\.html|\/|$)/.test(new URL(page.url()).pathname);
    await context.route("**/*", (route) => {
      const url = route.request().url();
      if (url === "https://static.cloudflareinsights.com/beacon.min.js") {
        return route.fulfill({ contentType: "text/javascript", body: "" });
      } else if (
        mapPage() &&
        url.startsWith("https://tiles.openfreemap.org/")
      ) {
        // The run is offline. On a map page the tile host answers "not
        // found", and the page must stay usable without a base map.
        return route.fulfill({ status: 404, body: "" });
      } else if (!url.startsWith(origin + "/")) {
        unexpected.push(url);
        return route.abort();
      }
      return route.continue();
    });
    await check(page, origin);
    if (unexpected.length)
      throw new Error(`Non-local browser requests: ${unexpected.join(", ")}`);
  } finally {
    await browser?.close();
    await new Promise((resolve) => server.close(resolve));
  }
}
