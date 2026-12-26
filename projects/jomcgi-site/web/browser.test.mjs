// Acceptance against the published HTML and JS, with the real hosting CSP.
// Run after build: node browser.test.mjs. Bazel: :browser_test.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { htmlPages } from "./budget.mjs";
import { withSiteBrowser } from "./browser.mjs";

const require = createRequire(import.meta.url);
await withSiteBrowser(
  { assets: { "/_axe.js": require.resolve("axe-core/axe.min.js") } },
  async (page, origin) => {
    const errors = [];
    page.on("pageerror", (error) => errors.push(error.message));
    await page.context().addInitScript(() => {
      window.cspViolations = [];
      addEventListener("securitypolicyviolation", (event) =>
        window.cspViolations.push(event.violatedDirective),
      );
    });
    for (const scheme of ["light", "dark"]) {
      await page.emulateMedia({ colorScheme: scheme });
      for (const width of [390, 1440]) {
        await page.setViewportSize({ width, height: 1000 });
        for (const entry of htmlPages("dist")) {
          await page.goto(`${origin}/${entry}`, { waitUntil: "networkidle" });
          const label = `${entry} ${scheme} ${width}`;
          assert.deepEqual(errors, [], label);
          const result = await page.evaluate(() => ({
            violations: window.cspViolations,
            overflow: document.documentElement.scrollWidth > innerWidth + 1,
          }));
          assert.deepEqual(result.violations, [], label);
          assert(!result.overflow, `${label}: horizontal page overflow`);
          await page.addScriptTag({ url: `${origin}/_axe.js` });
          const violations = await page.evaluate(async () =>
            (await window.axe.run()).violations.map(({ id, nodes }) => ({
              id,
              nodes: nodes.map(({ target }) => target),
            })),
          );
          assert.deepEqual(violations, [], label);
          if (entry === "homelab.html") {
            // Each in-page link lands on a section that exists. The stale
            // notice depends on the clock, so homelab.test.tsx covers it with
            // a fake one.
            const page_ = await page.evaluate(() => ({
              missing: [...document.querySelectorAll(".homelab-index a")]
                .map((link) => link.getAttribute("href").slice(1))
                .filter((id) => !document.getElementById(id)),
            }));
            assert.deepEqual(page_.missing, [], `${label}: index anchors`);
          }
          if (entry === "scotland.html") {
            // A page with a title, running text and code. The browser of this
            // test stops each request to another host, so a font that loads
            // here comes from this site.
            const fonts = await page.evaluate(async () => {
              await document.fonts.ready;
              const loaded = [...document.fonts]
                .filter(({ status }) => status === "loaded")
                .map(({ family }) => family.replaceAll('"', ""));
              return ["h1", ".scotland-spec dd", "code"].map((selector) => {
                const { fontFamily, fontStyle, fontWeight } = getComputedStyle(
                  document.querySelector(selector),
                );
                const family = fontFamily.split(",")[0].replaceAll('"', "");
                return {
                  family,
                  loaded:
                    loaded.includes(family) &&
                    document.fonts.check(
                      `${fontStyle} ${fontWeight} 16px "${family}"`,
                    ),
                };
              });
            });
            assert.deepEqual(
              fonts,
              [
                { family: "Source Serif 4", loaded: true },
                { family: "Source Sans 3", loaded: true },
                { family: "JetBrains Mono", loaded: true },
              ],
              `${label}: fonts of the title, the body and code`,
            );
          }
          console.log(`PASS ${label}: axe, contrast, CSP, hydration`);
        }
      }
    }
    assert.deepEqual(errors, []);
  },
);
