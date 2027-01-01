// Measures the main pages of the built site with the house page check
// (HOME-2653). CI target :house_browser_test.
// Usage: node house-browser.mjs <dist> <folder of the factory fixtures>
// ../README.md "House page check" has the list of faults, the pages that are
// not here and the way to the pictures.
import assert from "node:assert/strict";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { test } from "node:test";
import { launchBrowser } from "../../shared/design-system/check/browser.mjs";
import { STATES } from "../../shared/design-system/check/check.mjs";
import { compare, listText, report } from "./house-faults.mjs";
import { measurePages } from "./house-pages.mjs";
import { addStars, baseMap, STARS_NOW } from "./house-stars.mjs";
import { writableCopy } from "./writable-copy.mjs";

// A fixed time: the home page has a clock, and /homelab shows a notice when
// its last review is 90 days old.
const NOW = "2026-12-25T12:00:00Z";
// The invented snapshot of the factory is from 2030-05-21T18:00Z.
const factory = (path, shows) => ({
  path,
  shows,
  now: "2030-05-21T18:05:00Z",
});
/** A chapter of the walkthrough, which its address opens. */
const chapter = (id) => ({
  path: `/blog/homelab-walkthrough#${id}`,
  shows: `h2[id$="${id}"]`,
  now: NOW,
});
const PAGES = [
  { path: "/", now: NOW },
  { path: "/blog", now: NOW },
  factory("/factory", ".overview-lists a"),
  factory("/factory/goals/reading-list", ".stats a"),
  factory("/factory/issues/DEMO-101", "ol.issue-timeline"),
  factory("/factory/sessions/demo-build", "ol.turns"),
  factory("/factory/work", ".work-row .state"),
  {
    ...factory("/factory/work", "dialog[open] ol.issue-timeline"),
    name: "/factory/work with DEMO-104 in the sheet",
    press: '.work-row > a[href$="/DEMO-104"]',
  },
  factory("/factory/metrics", ".metrics .dashboard-chart-values text"),
  factory("/factory/experiments", ".experiments-runs tbody a"),
  factory("/factory/experiments/HOME-900001-abc1", ".experiment-ledger-rows"),
  { path: "/homelab", now: NOW },
  { path: "/llm-leaderboard", now: NOW },
  {
    path: "/stars",
    now: STARS_NOW,
    shows: ".stars-site-list button",
    // One more exception to "offline". Without the host of the base map, the
    // page shows its failure message and not its map.
    answer: baseMap,
  },
  { path: "/cv", now: NOW },
  // The page of each dead link, at its own address. At another one the browser
  // logs the answer 404, which the check counts as a fault.
  { path: "/404", now: NOW },
  // Three posts by name, so a new post does not change what this measures.
  { path: "/blog/perf-loop", now: NOW },
  { path: "/blog/homelab-walkthrough", now: NOW },
  chapter("service-map"),
  chapter("sandbox-boundaries"),
  chapter("failure-modes"),
  chapter("designed-solutions"),
  { path: "/blog/125b-on-a-4090", now: NOW },
];

const [dist, fixtures] = process.argv.slice(2).map((path) => resolve(path));
const out = process.env.TEST_UNDECLARED_OUTPUTS_DIR ?? resolve("house-pages");
// Chromium treats an existing output as unpacked, so this process gets a
// folder of its own.
const root = mkdtempSync(join(process.env.TEST_TMPDIR ?? tmpdir(), "house-"));
process.env.TMPDIR = root;

test("the pages have the faults of house-faults.json", async (t) => {
  t.after(() => rmSync(root, { recursive: true, force: true }));
  const site = join(root, "site");
  await writableCopy(dist, site);
  await addStars(site);
  const browser = await launchBrowser();
  t.after(() => browser.close());
  const measured = await measurePages({
    ...{ dist: site, fixtures, out, browser, pages: PAGES },
  });
  assert.equal(measured.length, PAGES.length);
  const listed = JSON.parse(
    readFileSync(new URL("house-faults.json", import.meta.url), "utf8"),
  );
  const result = compare(listed, measured);
  writeFileSync(join(out, "house-faults.json"), listText(result.list));
  console.log(
    `${PAGES.length * STATES.length} pictures. ${result.list.length} faults, ${listed.length} in the list.`,
  );
  // The console, because the runner cuts and quotes a long assertion message.
  if (result.problems.length) console.log(report(result));
  assert.equal(result.problems.length, 0, "the list and the pages differ");
});
