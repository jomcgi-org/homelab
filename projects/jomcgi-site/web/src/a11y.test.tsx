import { existsSync, readdirSync, readFileSync, statSync } from "node:fs";
import { dirname, join } from "node:path";
import { render } from "@testing-library/react";
import axe from "axe-core";
import { describe, expect, it, onTestFinished, vi } from "vitest";
import { Theme } from "@astryxdesign/core/theme";
import { neutralTheme } from "@astryxdesign/theme-neutral/built";
import { mount } from "./mount";
import { PAGES } from "./pages";

// Entry scripts call mount(); recording the call shows which page each mounts.
vi.mock("./mount", () => ({ mount: vi.fn() }));

/** Resolve root-relative generated scripts and relative nested-page scripts. */
function scriptPath(entry: string, src: string): string {
  return src.startsWith("/") ? src.slice(1) : join(dirname(entry), src);
}

/** Every HTML entry in the app, at any depth, outside build and package dirs. */
function htmlEntries(dir = ".", prefix = ""): string[] {
  return readdirSync(join(dir, prefix), { withFileTypes: true }).flatMap(
    (entry) => {
      const path = prefix ? `${prefix}/${entry.name}` : entry.name;
      if (["dist", "node_modules"].includes(entry.name)) return [];
      if (statSync(join(dir, path)).isDirectory())
        return htmlEntries(dir, path);
      return entry.name.endsWith(".html") ? [path] : [];
    },
  );
}

describe("page registry", () => {
  it("registers every HTML entry, and nothing else", () => {
    // public/ is copied into the site as is, so a page there would skip both
    // the registry and axe. It may hold no HTML.
    expect(htmlEntries().sort()).toEqual(Object.keys(PAGES).sort());
  });

  it.each(Object.keys(PAGES))(
    "%s mounts its registered page",
    async (entry) => {
      const html = readFileSync(entry, "utf8");
      const scripts = [...html.matchAll(/<script\b[^>]*\ssrc="([^"]+)"/g)].map(
        (match) => match[1]!,
      );
      expect(scripts, `${entry} must have one entry script`).toHaveLength(1);
      vi.mocked(mount).mockClear();
      // The entries of the Factory share a script, which reads the kind of the
      // page from the root element. The query makes the script run for each one.
      const root = new DOMParser().parseFromString(html, "text/html")
        .documentElement.dataset;
      Object.assign(document.documentElement.dataset, root);
      onTestFinished(() => {
        for (const name of Object.keys(root))
          delete document.documentElement.dataset[name];
      });
      await import(
        /* @vite-ignore */ `../${scriptPath(entry, scripts[0]!)}?entry=${entry.replace(/\W/g, "-")}`
      );
      expect(vi.mocked(mount)).toHaveBeenCalledTimes(1);
      const element = vi.mocked(mount).mock.calls[0]![0] as { type: unknown };
      expect(element.type).toBe(PAGES[entry]);
    },
  );
});

/** The relative modules a source file imports, as paths under src/. */
function imports(file: string): string[] {
  const source = readFileSync(file, "utf8");
  return [...source.matchAll(/from\s+"(\.[^"]+)"/g)].flatMap((match) => {
    const name = join(dirname(file), match[1]!);
    return [".tsx", ".ts"]
      .map((ext) => `${name}${ext}`)
      .filter((path) => existsSync(path));
  });
}

/** Every module an entry script reaches through relative imports. */
function closure(entry: string): Set<string> {
  const seen = new Set<string>();
  const queue = [entry];
  while (queue.length) {
    const file = queue.pop()!;
    if (seen.has(file)) continue;
    seen.add(file);
    queue.push(...imports(file));
  }
  return seen;
}

describe("per-page code", () => {
  // The module that declares each registered page component.
  const sources = readdirSync("src")
    .filter((f) => /\.tsx?$/.test(f))
    .map((f) => join("src", f));
  const moduleOf = new Map(
    Object.values(PAGES).map((Page) => [
      Page,
      sources.find((f) =>
        readFileSync(f, "utf8").includes(`export function ${Page.name}(`),
      ),
    ]),
  );
  const pageModules = new Set(moduleOf.values());

  it.each(Object.keys(PAGES))(
    "%s reaches its own page and no other, nor the registry",
    (entry) => {
      const html = readFileSync(entry, "utf8");
      const src = html.match(/<script\b[^>]*\ssrc="([^"]+)"/)![1]!;
      const script = scriptPath(entry, src);
      const reached = closure(script);
      expect(reached.has("src/pages.tsx")).toBe(false);
      // Vite resolves post bodies outside the relative import graph.
      if (entry.startsWith("blog/")) {
        const bodies = [...reached].flatMap((file) =>
          [
            ...readFileSync(file, "utf8").matchAll(
              /from "virtual:blog\/([\w-]+)"/g,
            ),
          ]
            .map(([, slug]) => slug)
            .filter((slug) => slug !== "index" && slug !== "figure-styles"),
        );
        expect(bodies).toEqual([entry.slice("blog/".length, -".html".length)]);
      }
      expect([...reached].filter((f) => pageModules.has(f))).toEqual([
        moduleOf.get(PAGES[entry]!),
      ]);
    },
  );
});

// Structural accessibility rules on every registered page. happy-dom has no
// layout, so colour contrast is left to contrast.test.tsx and the browser
// checks in browser.test.mjs and home-browser.mjs.
describe.each(Object.entries(PAGES))("%s", (_entry, Page) => {
  it("has no axe violations", async () => {
    const { container } = render(
      <Theme theme={neutralTheme}>
        <Page />
      </Theme>,
    );
    const results = await axe.run(container, {
      rules: { "color-contrast": { enabled: false } },
    });
    expect(
      results.violations.map((violation) => ({
        id: violation.id,
        nodes: violation.nodes.map((node) => node.target.join(" ")),
      })),
    ).toEqual([]);
  }, 60_000);
});
