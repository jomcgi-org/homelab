import assert from "node:assert/strict";
import { once } from "node:events";
import { cpSync, mkdtempSync, readFileSync, rmSync } from "node:fs";
import { createServer } from "node:http";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { after, before, test } from "node:test";
import { launchBrowser } from "../../../shared/design-system/check/browser.mjs";
import { STATES } from "../../../shared/design-system/check/check.mjs";
import { artifactPolicy } from "../../../shared/design-system/check/policy.mjs";
import { createGate, LIMITS, readFiles } from "./gate.mjs";

const read = (path) => readFileSync(new URL(path, import.meta.url), "utf8");
const KIT_PAGE = read(
  "../../../shared/design-system/kit/pages/report-text.html",
);

// The browser unpacks into TMPDIR. A folder of its own keeps two tests apart.
const root = mkdtempSync(join(process.env.TEST_TMPDIR ?? tmpdir(), "gate-"));
process.env.TMPDIR = root;
const files = readFiles(import.meta.dirname);

const page = (body, head = "") =>
  `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Test</title>${head}</head><body><p>Words</p>${body}</body></html>`;
const ENDLESS = page("<script>for (;;) {}</script>");

/** Starts a gate, and counts its browsers and its open browser contexts. */
async function start(options = {}) {
  const seen = { browsers: [], contexts: 0, most: 0, log: [] };
  const gate = createGate({
    ...files,
    log: (line) => seen.log.push(line),
    fatal: (message) => assert.fail(message),
    async launch() {
      const browser = await launchBrowser();
      const open = browser.newContext.bind(browser);
      browser.newContext = async (...args) => {
        seen.contexts += 1;
        seen.most = Math.max(seen.most, seen.contexts);
        const context = await open(...args);
        context.on("close", () => (seen.contexts -= 1));
        return context;
      };
      seen.browsers.push(browser);
      return browser;
    },
    ...options,
  });
  gate.server.listen(0, "127.0.0.1");
  await once(gate.server, "listening");
  const origin = `http://127.0.0.1:${gate.server.address().port}`;
  return {
    ...seen,
    seen,
    close: gate.close,
    async post(body, { query = "", type = "text/html; charset=utf-8" } = {}) {
      const response = await fetch(`${origin}/check${query}`, {
        method: "POST",
        headers: { "content-type": type },
        body,
      });
      const { status, headers } = response;
      return { status, headers, body: await response.json() };
    },
    get: (path) => fetch(origin + path),
    async healthy() {
      for (let i = 0; i < 300; i++) {
        if ((await fetch(`${origin}/healthz`)).status === 200) return;
        await new Promise((done) => setTimeout(done, 100));
      }
      assert.fail("no browser in 30 seconds");
    },
  };
}

let gate;
before(async () => {
  gate = await start();
  assert.equal((await gate.get("/healthz")).status, 503);
  await gate.healthy();
});
after(async () => {
  await gate?.close();
  rmSync(root, { recursive: true, force: true });
});

const names = ({ faults }) => [...new Set(faults.map(({ check }) => check))];

test("the policy is the value of the edge file", () => {
  const values = read("../../../home-cluster/platform/edge/chart/values.yaml");
  assert.equal(files.policy, artifactPolicy(values));
});

test("a page of the kit has no fault and gives its windows", async (t) => {
  const begin = performance.now();
  const { status, body } = await gate.post(KIT_PAGE);
  t.diagnostic(`one call: ${Math.round(performance.now() - begin)} ms`);
  assert.equal(status, 200);
  assert.deepEqual(body.lines, []);
  assert.deepEqual(body.faults, []);
  for (const { width, height, theme } of STATES) {
    const screens = body.screens.filter(
      (screen) => screen.width === width && screen.theme === theme,
    );
    const [{ of }] = screens;
    assert.equal(screens.length, Math.min(of, LIMITS.defaultScreens));
    for (const [index, screen] of screens.entries()) {
      assert.equal(screen.index, index);
      assert.equal(screen.of, of);
      const png = Buffer.from(screen.png, "base64");
      assert.equal(png.toString("latin1", 1, 4), "PNG");
      assert.equal(png.readUInt32BE(16), width);
      const tall = png.readUInt32BE(20);
      if (index === of - 1) assert.ok(tall > 0 && tall <= height);
      else assert.equal(tall, height);
    }
  }
});

test("a planted fault comes back with its line", async () => {
  const { status, body } = await gate.post(
    page('<p class="small" style="font-size: 13px">Small words</p>'),
    { query: "?screens=0" },
  );
  assert.equal(status, 200);
  assert.deepEqual(body.screens, []);
  assert.deepEqual(
    body.faults,
    STATES.map(({ width, theme }) => ({
      check: "type-floor",
      state: { width, theme },
      element: 'p.small "Small words"',
      value: "13 px",
      limit: "14 px",
      count: 1,
    })),
  );
  assert.equal(
    body.lines[0],
    '390 light type-floor: p.small "Small words": 13 px (limit: 14 px)',
  );
});

test("an endless page stops at the limit, and the next call works", async () => {
  const before = gate.browsers.length;
  const begin = performance.now();
  const { status, body } = await gate.post(ENDLESS);
  assert.ok(performance.now() - begin < LIMITS.call);
  assert.equal(status, 200);
  assert.deepEqual(body, {
    faults: [
      {
        check: "time-limit",
        state: { width: 390, theme: "light" },
        element: "html",
        value: "not finished",
        limit: "10 s for one state",
        count: 1,
      },
    ],
    lines: [
      "390 light time-limit: html: not finished (limit: 10 s for one state)",
    ],
    screens: [],
  });
  const next = await gate.post(KIT_PAGE, { query: "?screens=1" });
  assert.equal(next.status, 200);
  assert.deepEqual(next.body.lines, []);
  assert.equal(next.body.screens.length, 4);
  assert.equal(gate.browsers.length, before + 1);
});

test("a page gets no answer from another host", async () => {
  let asked = 0;
  const outside = createServer((_, response) => {
    asked += 1;
    response.end("secret");
  });
  outside.listen(0, "127.0.0.1");
  await once(outside, "listening");
  const url = `http://127.0.0.1:${outside.address().port}/a.png`;
  try {
    // The policy stops the image, and the filter stops the window.
    const { body } = await gate.post(
      page(
        `<img alt="Outside" src="${url}"><script>window.open("${url}?window")</script>`,
      ),
    );
    assert.deepEqual(names(body), ["csp", "network"]);
    assert.ok(body.lines.some((line) => line.includes(`network: html`)));
    assert.equal(asked, 0);
  } finally {
    outside.close();
  }
});

test("six calls at once run one after the other, or get a 503", async () => {
  gate.seen.most = 0;
  const answers = await Promise.all(
    Array.from({ length: 6 }, (_, i) =>
      gate.post(page(`<p style="font-size: ${i + 5}px">Small words</p>`)),
    ),
  );
  const refused = answers.filter(({ status }) => status === 503);
  assert.equal(refused.length, 1);
  assert.equal(refused[0].headers.get("retry-after"), "30");
  for (const [i, { status, body }] of answers.entries()) {
    if (status === 503) continue;
    assert.equal(status, 200);
    assert.deepEqual(
      body.faults.map(({ value }) => value),
      STATES.map(() => `${i + 5} px`),
    );
  }
  // One page has two contexts: its own, and the one that reads its picture.
  assert.equal(gate.seen.most, 2);
});

test("a body over 2 MiB gets a 413, and one of 2 MiB does not", async () => {
  const html = page("");
  const sized = (bytes) => html + " ".repeat(bytes - html.length);
  assert.equal((await gate.post(sized(LIMITS.body + 1))).status, 413);
  const { status, body } = await gate.post(sized(LIMITS.body));
  assert.equal(status, 200);
  assert.deepEqual(body.faults, []);
});

test("a wrong request gets its status and one line of JSON", async () => {
  const get = await gate.get("/check");
  assert.equal(get.status, 405);
  assert.equal(get.headers.get("allow"), "POST");
  assert.deepEqual(await get.json(), { error: "use POST" });
  assert.equal((await gate.get("/other")).status, 404);
  assert.equal((await gate.post("{}", { type: "text/json" })).status, 415);
  for (const screens of ["13", "-1", "1.5", "all", ""])
    assert.equal(
      (await gate.post(page(""), { query: `?screens=${screens}` })).status,
      400,
    );
});

test("a page that links the kit needs each font family of the kit", async () => {
  const folder = join(root, "files");
  cpSync(import.meta.dirname + "/lib", join(folder, "lib"), {
    recursive: true,
    dereference: true,
  });
  cpSync(import.meta.dirname + "/policy.txt", join(folder, "policy.txt"), {
    dereference: true,
  });
  // The fonts of the frozen stylesheet count too.
  cpSync(join(folder, "lib/kit.css"), join(folder, "lib/house-3.css"));
  const mono = readFileSync(join(folder, "lib/kit.css"), "utf8").match(
    /url\("(jetbrains-mono[^"]+)"\)/,
  )[1];
  rmSync(join(folder, "lib", mono));
  const other = await start(readFiles(folder));
  try {
    const linked = (name) =>
      page(
        "",
        `<link rel="stylesheet" href="https://artifact.jomcgi.dev/_lib/${name}">`,
      );
    for (const name of ["kit.css", "house-3.css"]) {
      const { body } = await other.post(linked(name));
      const fonts = body.faults.filter(({ check }) => check === "fonts");
      assert.deepEqual(
        fonts.map(({ value }) => value),
        STATES.map(() => "JetBrains Mono did not load"),
      );
    }
    const { body } = await other.post(page("<p>https://…/_lib/kit.css</p>"));
    assert.deepEqual(body.lines, []);
  } finally {
    await other.close();
  }
});

test("a call that passes its own limit keeps the states before it", async () => {
  const other = await start({ limits: { call: 5_000 } });
  try {
    await other.healthy();
    const { status, body } = await other.post(
      page(`<script>
        const end = Date.now() + 2_000;
        while (Date.now() < end) {}
      </script>`),
      { query: "?screens=1" },
    );
    assert.equal(status, 200);
    assert.deepEqual(names(body), ["time-limit"]);
    assert.equal(body.faults.length, 1);
    assert.equal(body.faults[0].limit, "5 s for the page");
    const done = STATES.findIndex(
      ({ width, theme }) =>
        width === body.faults[0].state.width &&
        theme === body.faults[0].state.theme,
    );
    assert.ok(done > 0);
    assert.equal(body.screens.length, done);
    assert.equal((await other.post(page(""))).body.faults.length, 0);
  } finally {
    await other.close();
  }
});

test("a new browser comes after a crash and after the page limit", async () => {
  const other = await start({ limits: { pages: 2 } });
  try {
    await other.healthy();
    await other.browsers[0].close();
    for (const browsers of [2, 2, 3]) {
      assert.equal((await other.post(page(""))).status, 200);
      assert.equal(other.browsers.length, browsers);
    }
  } finally {
    await other.close();
  }
});

test("the log has one line for each call and no word of the page", async () => {
  gate.log.length = 0;
  const html = page('<p style="font-size: 9px">Private words</p>');
  await gate.post(html);
  await gate.post("x", { type: "text/plain" });
  assert.equal(gate.log.length, 2);
  const [checked, refused] = gate.log.map((line) => JSON.parse(line));
  assert.equal(typeof checked.ms, "number");
  delete checked.ms;
  delete refused.ms;
  assert.deepEqual(checked, {
    bytes: html.length,
    faults: 4,
    result: "checked",
  });
  assert.deepEqual(refused, { result: 415 });
});
