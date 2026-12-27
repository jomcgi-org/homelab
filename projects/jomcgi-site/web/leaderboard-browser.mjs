// :leaderboard_browser_test runs in PR CI with an npm-packaged Chromium.
import assert from "node:assert/strict";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { createRequire } from "node:module";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { preview } from "vite";
import axe from "axe-core";
import { chromium } from "playwright";
import "./leaderboard-built.mjs";

const dist = resolve(process.argv[2]);
const csp = readFileSync(join(dist, "_headers"), "utf8").match(
  /Content-Security-Policy: (.*)/,
)[1];
const server = await preview({
  configFile: false,
  appType: "mpa",
  build: { outDir: dist },
  preview: {
    host: "127.0.0.1",
    port: 0,
    headers: { "Content-Security-Policy": csp },
  },
});
let browser;
const scratch = mkdtempSync(join(tmpdir(), "leaderboard-browser-"));
try {
  let executablePath = process.env.SITE_CHROMIUM_EXECUTABLE;
  if (!executablePath) {
    process.env.TMPDIR = scratch;
    const { default: chrome, inflate } = await import("@sparticuz/chromium");
    const require = createRequire(import.meta.url);
    const bin = join(dirname(require.resolve("@sparticuz/chromium")), "../bin");
    await inflate(join(bin, "al2023.tar.br"));
    executablePath = await chrome.executablePath();
    const xml = (path) => path.replaceAll("&", "&amp;").replaceAll("<", "&lt;");
    process.env.FONTCONFIG_FILE = join(scratch, "fonts.conf");
    writeFileSync(
      process.env.FONTCONFIG_FILE,
      `<fontconfig><dir>${xml(join(scratch, "fonts"))}</dir><cachedir>${xml(join(scratch, "cache"))}</cachedir></fontconfig>`,
    );
    process.env.LD_LIBRARY_PATH = [
      join(scratch, "al2023/lib"),
      process.env.LD_LIBRARY_PATH,
    ]
      .filter(Boolean)
      .join(":");
  }
  // Playwright defaults preserve web security and the production CSP.
  browser = await chromium.launch({
    executablePath,
  });
  console.log(`Chromium ${browser.version()}`);
  for (const width of [390, 1280])
    for (const colorScheme of ["light", "dark"]) {
      const context = await browser.newContext({
        viewport: { width, height: 844 },
        hasTouch: width === 390,
        colorScheme,
      });
      const page = await context.newPage();
      const beacon = "https://static.cloudflareinsights.com/beacon.min.js";
      await page.route(beacon, (route) =>
        route.fulfill({ contentType: "text/javascript", body: "" }),
      );
      const rows = page.locator(".lb-model > a");
      const errors = [];
      page.on("pageerror", (error) => errors.push(error.message));
      let release,
        requests = 0;
      const gate = new Promise((resolve) => {
        release = resolve;
      });
      await page.route("**/leaderboard-interactive-*.js", async (route) => {
        requests++;
        await gate;
        await route.continue();
      });
      await page.route("**/__axe.js", (route) =>
        route.fulfill({ contentType: "text/javascript", body: axe.source }),
      );
      await page.goto(
        `${server.resolvedUrls.local[0]}llm-leaderboard?keep=yes#results`,
        {
          waitUntil: "networkidle",
        },
      );
      assert.equal(requests, 0, "report JS must wait for intent");
      assert.equal(await rows.count(), 27);
      assert(
        await page
          .locator("time")
          .evaluate((el) => el.getBoundingClientRect().bottom <= innerHeight),
      );
      await page.evaluate(() => {
        window.reportNode = document.querySelector(".lb-page");
      });
      const download = page.waitForRequest("**/leaderboard-interactive-*.js");
      const row = rows.nth(1);
      if (width === 390) await row.tap();
      else await row.press("Enter");
      await download;
      assert.equal(
        await rows.count(),
        27,
        "SSR stays readable during download",
      );
      release();
      const sheet = page.getByRole("dialog");
      await sheet.waitFor();
      assert.equal(requests, 1);
      assert(await page.evaluate(() => window.reportNode.isConnected));
      await page.addScriptTag({ url: "/__axe.js" });
      const check = async (name) => {
        // Astryx positions the sort popup at runtime. The report has no inline styles.
        assert.equal(
          await page
            .locator(
              "[style]:not([style='']):not([style*='--x---_layer-keyboard'])",
            )
            .count(),
          0,
        );
        const violations = await page.evaluate(
          async () => (await window.axe.run()).violations,
        );
        assert.deepEqual(violations, [], `${width}/${colorScheme}/${name}`);
      };
      await check("sheet");
      for (const close of ["Back", "Escape", "button"]) {
        if (close !== "Back") await row.press("Space");
        await sheet.waitFor();
        const url = new URL(page.url());
        assert(url.searchParams.has("m"));
        assert.equal(url.searchParams.get("keep"), "yes");
        assert.equal(url.hash, "#results");
        if (close === "Back") await page.goBack();
        else if (close === "Escape") await page.keyboard.press("Escape");
        else
          await sheet.getByRole("button", { name: "Back to models" }).click();
        await sheet.waitFor({ state: "detached" });
        assert(await row.evaluate((el) => el === document.activeElement));
      }
      await rows.last().scrollIntoViewIfNeeded();
      assert(
        await page.locator(".lb-tools").evaluate((el) => {
          const box = el.getBoundingClientRect();
          return (
            box.top >= 0 &&
            box.bottom <= innerHeight &&
            box.height <= innerHeight / 4
          );
        }),
      );
      await check("list");
      await page.getByRole("combobox").click();
      await page.getByRole("option", { name: "Cost per task" }).click();
      const prices = (await rows.allTextContents()).map((text) =>
        Number(text.match(/\$([\d.]+)/)[1]),
      );
      assert.deepEqual(
        prices,
        [...prices].sort((a, b) => a - b),
      );
      await page.getByRole("searchbox").fill("qwen");
      assert((await rows.count()) > 0 && (await rows.count()) < 27);
      await check("search");
      assert.deepEqual(errors, [], "no browser or hydration errors");
      console.log(`ok   ${width}/${colorScheme}: deferred hydration and axe`);
      await context.close();
    }
} finally {
  await browser?.close();
  await server.close();
  rmSync(scratch, { recursive: true, force: true });
}
