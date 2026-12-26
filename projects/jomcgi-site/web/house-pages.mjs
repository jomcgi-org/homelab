// Measures pages of a built site with the shared page check (HOME-2653).
// The Worker's headers, redirects and assets come from siteServer.
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { checkUrl } from "../../shared/design-system/check/check.mjs";
import { BEACON, siteServer } from "./preview-shots.mjs";

/** The name of a page in a file name. */
const slug = (path) =>
  path.replace(/[^A-Za-z0-9]+/g, "-").replace(/^-|-$/g, "") || "home";

/** The analytics beacon gets an empty script, as in the preview. */
const beacon = (url) =>
  url === BEACON
    ? {
        status: 200,
        headers: { "content-type": "text/javascript" },
        body: "",
      }
    : null;

/**
 * @param {object} options
 * @param {string} options.dist The built site.
 * @param {string} options.fixtures The files of /data/factory/.
 * @param {string} [options.out] A folder for one PNG of each page and state.
 * @param {import("playwright-core").Browser} options.browser
 * @param {object[]} options.pages For each page: `path`, which can end with
 *   the `#` address of a part that the page opens; `now`, the time that
 *   the page reads; `press`, a control that opens something over the page,
 *   and `name`, the name of the page with that open; `shows`, a selector that
 *   is there only when the page has its data; `answer`, for a request to another origin; and `timeout`, for
 *   each state in milliseconds.
 * @returns {Promise<{ page: string, faults: object[] }[]>}
 */
export async function measurePages({ dist, fixtures, out, browser, pages }) {
  const server = siteServer(dist, fixtures);
  await new Promise((done) => server.listen(0, "127.0.0.1", done));
  const origin = `http://127.0.0.1:${server.address().port}`;
  if (out) mkdirSync(out, { recursive: true });
  const measured = [];
  try {
    for (const page of pages) {
      const { path, name = path, now, press, shows, answer, timeout } = page;
      const [address, part] = path.split("#");
      const { faults, screenshots } = await checkUrl(origin + address, {
        browser,
        now,
        timeout,
        screenshots: Boolean(out),
        // The list must have each fault. A page of today can have 300.
        maxFaults: 5_000,
        answer: (url) => beacon(url) ?? answer?.(url),
        async ready(page) {
          // The check opens an address without a part.
          if (part) await page.evaluate((id) => (location.hash = id), part);
          if (press) {
            // A sheet has an address of its own, and the check stops when the
            // address changes. So the page keeps the one that it has.
            await page.evaluate(() => {
              for (const name of ["pushState", "replaceState"]) {
                const move = history[name].bind(history);
                history[name] = (state) => move(state, "", location.href);
              }
            });
            await page.locator(press).first().click();
          }
          if (shows) await page.locator(shows).first().waitFor();
          await page.waitForLoadState("networkidle");
          if (press)
            await page.waitForFunction(
              () =>
                !document
                  .getAnimations()
                  .some((move) => move.playState === "running"),
            );
        },
      }).catch((error) => {
        throw new Error(
          `${name} was not measured at ${JSON.stringify(error.state)}`,
          { cause: error },
        );
      });
      measured.push({ page: name, faults });
      for (const { width, theme, png } of screenshots)
        writeFileSync(join(out, `${slug(name)}-${width}-${theme}.png`), png);
    }
  } finally {
    server.closeAllConnections();
    await new Promise((done) => server.close(done));
  }
  return measured;
}
