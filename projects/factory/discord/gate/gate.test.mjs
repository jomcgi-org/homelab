import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { once } from "node:events";
import { cpSync, mkdtempSync, readFileSync, rmSync } from "node:fs";
import { createServer } from "node:http";
import { createServer as createListener } from "node:net";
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
const LIB = "https://artifact.jomcgi.dev/_lib/";
const MIB = 1024 * 1024;

/** Starts a gate, and counts its browsers and its open browser contexts. */
async function start(options = {}) {
  const seen = { browsers: [], contexts: 0, most: 0, total: 0, log: [] };
  const gate = createGate({
    ...files,
    log: (line) => seen.log.push(line),
    fatal: (message) => assert.fail(message),
    async launch() {
      const browser = await launchBrowser();
      const open = browser.newContext.bind(browser);
      browser.newContext = async (...args) => {
        seen.contexts += 1;
        seen.total += 1;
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

/** The next page has nothing of the page before it. */
async function cleanAfter(other = gate) {
  const { status, body } = await other.post(page(""), { query: "?screens=1" });
  assert.equal(status, 200);
  assert.deepEqual(body.lines, []);
  assert.equal(body.screens.length, STATES.length);
}

test("the policy is the value of the edge file", () => {
  const values = read("../../../home-cluster/platform/edge/chart/values.yaml");
  assert.equal(files.policy, artifactPolicy(values));
  // The gate depends on these, so a change of the edge must show here.
  assert.match(files.policy, /^sandbox allow-scripts\b/);
  const parts = files.policy.split(";").map((part) => part.trim());
  for (const name of [
    "default-src",
    "connect-src",
    "frame-src",
    "form-action",
    "base-uri",
  ])
    assert.ok(parts.includes(`${name} 'none'`), name);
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
    // The policy stops the image, the filter stops the library file, and no
    // window opens.
    const { body } = await gate.post(
      page(
        `<img alt="Outside" src="${url}"><script src="${LIB}none.js"></script><script>window.open("${url}?window")</script>`,
      ),
    );
    assert.deepEqual(names(body), ["csp", "network", "popup"]);
    assert.equal(asked, 0);
  } finally {
    outside.close();
  }
});

test("a prefetch of a page makes no connection", async () => {
  let connections = 0;
  const outside = createListener((socket) => {
    connections += 1;
    socket.destroy();
  });
  outside.listen(0, "127.0.0.1");
  await once(outside, "listening");
  const urls = [`http://127.0.0.1:${outside.address().port}/next`];
  const rules = {
    prefetch: [{ source: "list", urls, eagerness: "immediate" }],
  };
  try {
    const { status } = await gate.post(
      page(`<script type="speculationrules">${JSON.stringify(rules)}</script>`),
    );
    assert.equal(status, 200);
    await cleanAfter();
    assert.equal(connections, 0);
  } finally {
    outside.close();
  }
});

// Each of these pages is a failure of the page, so it has a name and a 200.
for (const [name, html, faults] of [
  [
    "a library name of 300 letters",
    page(`<script src="${LIB}${"a".repeat(300)}"></script>`),
    ["network"],
  ],
  [
    "a library name with a NUL",
    page(`<script src="${LIB}%00"></script>`),
    ["network"],
  ],
  [
    "a refresh",
    page('<meta http-equiv="refresh" content="0;url=about:blank">'),
    ["navigation"],
  ],
  ["a reload", page("<script>location.reload()</script>"), ["navigation"]],
  [
    "a page that removes its root",
    page("<script>document.documentElement.remove()</script>"),
    ["not-measured"],
  ],
  [
    "a page that removes a function of the browser",
    page("<script>requestAnimationFrame = null</script>"),
    ["not-measured"],
  ],
  [
    "a window that opens",
    page(
      '<script>const w = open("about:blank"); new w.RTCPeerConnection()</script>',
    ),
    ["console", "popup"],
  ],
])
  test(`${name} is a fault, and the next call works`, async () => {
    const { status, body } = await gate.post(html);
    assert.equal(status, 200);
    assert.deepEqual(names(body), faults);
    await cleanAfter();
  });

test("130,000 lines are a named fault, and the next call works", async () => {
  const { status, body } = await gate.post(page("<br>".repeat(130_000)));
  assert.equal(status, 200);
  // A slow machine or one with less memory stops the page before its end.
  const allowed = ["page-height", "memory-limit", "time-limit"];
  assert.ok(body.faults.length > 0);
  assert.deepEqual(
    names(body).filter((name) => !allowed.includes(name)),
    [],
  );
  await cleanAfter();
});

test("a page of 100,000 px gives its first windows", async () => {
  const { status, body } = await gate.post(
    page('<div style="height: 100000px"></div>'),
  );
  assert.equal(status, 200);
  assert.deepEqual(names(body), ["page-height"]);
  assert.equal(body.faults.length, STATES.length);
  assert.equal(body.faults[0].limit, "30000 px");
  assert.equal(body.screens.length, STATES.length * LIMITS.defaultScreens);
  for (const { width, png } of body.screens)
    assert.equal(Buffer.from(png, "base64").readUInt32BE(16), width);
  await cleanAfter();
});

test("a page that fills the memory loses its browser", async () => {
  const { status, body } = await gate.post(
    page(`<script>
      const a = [];
      for (;;) a.push(new Uint8Array(1e8).fill(1));
    </script>`),
  );
  assert.equal(status, 200);
  assert.deepEqual(body.lines, [
    "390 light memory-limit: html: stopped (limit: 768 MiB)",
  ]);
  await cleanAfter();
});

test("a flood of messages fills no memory and no log", async (t) => {
  // More than LIMITS.own, because the gate looks four times in a second.
  const MOST = 768 * MIB;
  gate.log.length = 0;
  const before = process.memoryUsage.rss();
  let most = before;
  const watch = setInterval(() => {
    most = Math.max(most, process.memoryUsage.rss());
  }, 50);
  const { status, body } = await gate.post(
    page(`<script>
      for (let i = 0; ; i++) console.error("Private" + i + "x".repeat(1e6));
    </script>`),
  );
  clearInterval(watch);
  t.diagnostic(`Node grew by ${Math.round((most - before) / MIB)} MiB`);
  assert.equal(status, 200);
  assert.ok(["memory-limit", "time-limit"].includes(names(body).at(-1)));
  assert.ok(JSON.stringify({ ...body, screens: [] }).length < MIB);
  assert.ok(most - before < MOST);
  assert.equal(gate.log.length, 1);
  assert.doesNotMatch(gate.log[0], /Private|xxx/);
  await cleanAfter();
});

test("a system without /proc has no watch, and says so once", async () => {
  const other = await start({ proc: join(root, "nothing") });
  try {
    assert.deepEqual(other.log, ['{"event":"no memory watch"}']);
    await cleanAfter(other);
    assert.equal(other.log.length, 2);
  } finally {
    await other.close();
  }
});

test("a browser that does not close is killed", async () => {
  const other = await start({ limits: { close: 200, pages: 1 } });
  try {
    await other.healthy();
    const [first] = other.browsers;
    first.close = () => new Promise(() => {});
    await cleanAfter(other);
    await cleanAfter(other);
    assert.equal(first.isConnected(), false);
  } finally {
    await other.close();
  }
});

test("a call that waits too long gets a 503 and leaves the queue", async () => {
  const other = await start({ limits: { wait: 500, state: 3_000 } });
  try {
    await other.healthy();
    const first = other.post(ENDLESS);
    while (!other.seen.total) await new Promise((done) => setTimeout(done, 10));
    const begin = performance.now();
    const { status, headers, body } = await other.post(page(""));
    assert.ok(performance.now() - begin < 2_500);
    assert.equal(status, 503);
    assert.equal(headers.get("retry-after"), "5");
    assert.deepEqual(body, { error: "the call waited too long" });
    assert.deepEqual(names((await first).body), ["time-limit"]);
    await other.healthy();
    const { total } = other.seen;
    await cleanAfter(other);
    // The first call has two contexts, and this one five. The second has none.
    assert.deepEqual([total, other.seen.total], [2, 7]);
  } finally {
    await other.close();
  }
});

test("an error that nothing catches is one line with its class", () => {
  const child = (code) =>
    spawnSync(
      process.execPath,
      [
        "--input-type=module",
        "--eval",
        `import { guard } from ${JSON.stringify(new URL("gate.mjs", import.meta.url).href)};
        guard(() => console.log("renewed"));
        ${code}`,
      ],
      { encoding: "utf8", env: { ...process.env, NODE_OPTIONS: "" } },
    );
  const left = child('Promise.reject(new TypeError("private"))');
  assert.equal(left.status, 0);
  assert.equal(left.stdout, "renewed\n");
  assert.equal(
    left.stderr,
    '{"event":"unhandledRejection","error":"TypeError"}\n',
  );
  const thrown = child(
    'setTimeout(() => { throw new RangeError("private"); })',
  );
  assert.equal(thrown.status, 1);
  assert.equal(
    thrown.stderr,
    '{"event":"uncaughtException","error":"RangeError"}\n',
  );
});

test("six calls at once run one after the other, or get a 503", async () => {
  // Five calls can wait longer than the limit on a slow machine.
  const other = await start({ limits: { wait: 120_000 } });
  await other.healthy();
  const answers = await Promise.all(
    Array.from({ length: 6 }, (_, i) =>
      other.post(page(`<p style="font-size: ${i + 5}px">Small words</p>`)),
    ),
  );
  await other.close();
  const refused = answers.filter(({ status }) => status === 503);
  assert.equal(refused.length, 1);
  assert.equal(refused[0].headers.get("retry-after"), "5");
  for (const [i, { status, body }] of answers.entries()) {
    if (status === 503) continue;
    assert.equal(status, 200);
    assert.deepEqual(
      body.faults.map(({ value }) => value),
      STATES.map(() => `${i + 5} px`),
    );
  }
  // One page has two contexts: its own, and the one that reads its picture.
  assert.equal(other.seen.most, 2);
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
  const other = await start({ limits: { state: 60_000, call: 15_000 } });
  try {
    await other.healthy();
    const { status, body } = await other.post(
      // One query only: each one stays in the memory while the loop runs.
      page(`<script>
        const dark = matchMedia("(prefers-color-scheme: dark)").matches;
        while (dark) {}
      </script>`),
      { query: "?screens=1" },
    );
    assert.equal(status, 200);
    assert.deepEqual(names(body), ["time-limit"]);
    assert.equal(body.faults.length, 1);
    assert.equal(body.faults[0].limit, "15 s for the page");
    assert.deepEqual(body.faults[0].state, { width: 390, theme: "dark" });
    assert.deepEqual(
      body.screens.map(({ width, theme }) => [width, theme]),
      [[390, "light"]],
    );
    await cleanAfter(other);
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
