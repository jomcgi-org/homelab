// HOME-224: check the emitted shell, its routing file and publication boundary.
// Usage after pnpm build: node factory-built.test.mjs dist
import assert from "node:assert/strict";
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { test } from "node:test";
import { Window } from "happy-dom";

const dist = process.argv[2];
assert.ok(dist, "usage: node factory-built.test.mjs <dist directory>");

/** Gives `run` the document of a built entry, whose scripts do not run. */
function read(entry, run) {
  const window = new Window({
    settings: {
      disableJavaScriptEvaluation: true,
      disableJavaScriptFileLoading: true,
      disableCSSFileLoading: true,
    },
  });
  try {
    const html = readFileSync(join(dist, entry), "utf8");
    assert.ok(!html.includes("<!--ssr-->"), entry);
    window.document.write(html);
    run(window.document);
  } finally {
    window.happyDOM.abort();
  }
}

test("the Factory shell is pre-rendered with unavailable states and local assets", () => {
  read("factory/index.html", (doc) => {
    assert.equal(doc.documentElement.getAttribute("data-factory"), null);
    assert.equal(doc.querySelector("h1")?.textContent, "Factory");
    // The shell says what the factory is and stays quiet while data loads.
    assert.match(
      doc.querySelector("main .lede")?.textContent ?? "",
      /^A software factory: coding agents take an issue/,
    );
    // The factory's own bar is in the shell, so its four views are links
    // before any script runs.
    assert.deepEqual(
      [...doc.querySelectorAll("main .factory-bar a")].map((link) => [
        // An Astryx tab holds its label twice: once shown and once, hidden,
        // at the bold width, so a selected tab does not shift its neighbours.
        link.getAttribute("href") &&
          link.textContent.slice(0, link.textContent.length / 2),
        link.getAttribute("href"),
      ]),
      [
        ["Overview", "/factory"],
        ["Work", "/factory/work"],
        ["Experiments", "/factory/experiments"],
        ["Metrics", "/factory/metrics"],
      ],
    );
    assert.equal(doc.querySelectorAll("main .pending div").length, 3);
    assert.ok(
      !doc.querySelector("main")?.textContent.includes("not available"),
    );
    assert.equal(doc.querySelectorAll("[style], style").length, 0);
    assert.equal(
      doc.querySelector("link[rel='canonical']")?.getAttribute("href"),
      "https://jomcgi.dev/factory",
    );
    for (const node of doc.querySelectorAll(
      "script[src], link[rel='stylesheet'], link[rel='modulepreload']",
    )) {
      const asset = node.getAttribute("src") ?? node.getAttribute("href");
      if (asset === "https://static.cloudflareinsights.com/beacon.min.js")
        continue;
      assert.match(asset, /^\/assets\//);
      assert.ok(existsSync(join(dist, asset.slice(1))), asset);
    }
  });
});

const ORIGIN = "https://jomcgi.dev";
for (const [entry, kind, heading, name, tab, canonical, url] of [
  ["work", "work", "Work in progress", "Work", "work", "/work", "/work"],
  [
    "metrics",
    "metrics",
    "Metrics",
    "Metrics",
    "metrics",
    "/metrics",
    "/metrics",
  ],
  [
    "experiments",
    "experiments",
    "Experiments",
    "Experiments",
    "experiments",
    "/experiments",
    "/experiments",
  ],
  // The address of a record is not in its shell. Its canonical link is that of
  // the section, and it has no og:url.
  ["goals/project", "goals", "Project", "Project", "overview", "", null],
  ["issues/issue", "issues", "Issue", "Issue", "work", "", null],
  ["sessions/session", "sessions", "Session", "Session", "work", "", null],
  [
    "experiments/run",
    "runs",
    "Experiment run",
    "Experiment run",
    "experiments",
    "/experiments",
    null,
  ],
])
  test(`the shell of ${kind} has the waiting form of its own page`, () => {
    read(`factory/${entry}.html`, (doc) => {
      const text = (selector) =>
        [...doc.querySelectorAll(selector)].map((each) => each.textContent);
      const content = (selector) =>
        doc.querySelector(selector)?.getAttribute("content") ?? null;
      // The script reads the kind here, so the first render is this HTML.
      assert.equal(doc.documentElement.getAttribute("data-factory"), kind);
      assert.deepEqual(text("h1"), [heading]);
      assert.equal(doc.querySelectorAll("main .pending div").length, 3);
      assert.equal(doc.querySelectorAll("[style], style").length, 0);
      assert.equal(
        doc
          .querySelector("main .factory-bar [aria-current]")
          ?.getAttribute("data-tab-value"),
        tab,
      );
      const title = `${name} · Factory · jomcgi.dev`;
      assert.deepEqual(text("title"), [title]);
      assert.equal(content("meta[property='og:title']"), title);
      assert.equal(content("meta[name='twitter:title']"), title);
      assert.equal(
        doc.querySelector("link[rel='canonical']")?.getAttribute("href"),
        `${ORIGIN}/factory${canonical}`,
      );
      assert.equal(
        content("meta[property='og:url']"),
        url && `${ORIGIN}/factory${url}`,
      );
    });
  });

test("the built rewrites give each address the shell of its kind", () => {
  assert.deepEqual(
    readFileSync(join(dist, "_redirects"), "utf8").match(/^\/factory.*$/gm),
    [
      "/factory/models /factory/models/ 200",
      "/factory/models/ /factory/models/ 200",
      "/factory /factory/ 200",
      "/factory/work /factory/work 200",
      "/factory/work/ /factory/work 200",
      "/factory/metrics /factory/metrics 200",
      "/factory/metrics/ /factory/metrics 200",
      "/factory/experiments /factory/experiments 200",
      "/factory/experiments/ /factory/experiments 200",
      "/factory/goals /factory/ 200",
      "/factory/goals/ /factory/ 200",
      "/factory/issues /factory/ 200",
      "/factory/issues/ /factory/ 200",
      "/factory/sessions /factory/ 200",
      "/factory/sessions/ /factory/ 200",
      "/factory/goals/:id /factory/goals/project 200",
      "/factory/goals/:id/ /factory/goals/project 200",
      "/factory/issues/:id /factory/issues/issue 200",
      "/factory/issues/:id/ /factory/issues/issue 200",
      "/factory/sessions/:id /factory/sessions/session 200",
      "/factory/sessions/:id/ /factory/sessions/session 200",
      "/factory/experiments/:id /factory/experiments/run 200",
      "/factory/experiments/:id/ /factory/experiments/run 200",
    ],
  );
  assert.match(
    readFileSync(join(dist, "_headers"), "utf8"),
    /style-src 'self'/,
  );
});

test("the production output carries no invented snapshots", () => {
  assert.ok(!existsSync(join(dist, "data/factory")));
  const walk = (dir) =>
    readdirSync(dir, { withFileTypes: true }).flatMap((entry) =>
      entry.isDirectory()
        ? walk(join(dir, entry.name))
        : [join(dir, entry.name)],
    );
  for (const file of walk(dist).filter((file) =>
    /\.(?:html|js|json)$/.test(file),
  )) {
    assert.doesNotMatch(
      readFileSync(file, "utf8"),
      /Fixture edition|fictional reading list|demo-build|DEMO-104/,
    );
  }
});
