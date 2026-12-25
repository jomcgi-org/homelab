import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { createSocket } from "node:dgram";
import { once } from "node:events";
import { copyFileSync, mkdirSync, mkdtempSync, readFileSync } from "node:fs";
import { rmSync, writeFileSync } from "node:fs";
import { createServer as createHttpServer } from "node:http";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { after, before, test } from "node:test";
import { fileURLToPath } from "node:url";
import { launchBrowser } from "./browser.mjs";
import {
  BOUNDS,
  CHECKS,
  checkPage,
  checkUrl,
  faultLine,
  STATES,
} from "./check.mjs";
import { FONT, LIB, page, PASSING, PLANTED } from "./fixture.mjs";
import { artifactPolicy } from "./policy.mjs";

const EDGE_VALUES = readFileSync(
  new URL(
    "../../../home-cluster/platform/edge/chart/values.yaml",
    import.meta.url,
  ),
  "utf8",
);
const policy = artifactPolicy(EDGE_VALUES);

// Chromium treats an existing output as unpacked, so this process gets a
// folder of its own and never sees another test's half-written browser.
const root = mkdtempSync(
  join(process.env.TEST_TMPDIR ?? tmpdir(), "page-check-"),
);
process.env.TMPDIR = root;
const libDir = join(root, "lib");
mkdirSync(libDir);
copyFileSync(resolve(process.env.INTER_FONT), join(libDir, "inter.woff2"));
writeFileSync(join(libDir, "fixture.js"), "document.title += ' loaded';");

let browser;
before(async () => {
  browser = await launchBrowser();
});
after(async () => {
  await browser?.close();
  rmSync(root, { recursive: true, force: true });
});
const check = (html, options) =>
  checkPage(html, { policy, libDir, fonts: [FONT], browser, ...options });

test("the edge file gives the policy of an artifact page", () => {
  assert.match(policy, /^sandbox allow-scripts/);
  assert.match(policy, /default-src 'none'/);
  assert.throws(() => artifactPolicy("artifacts:\n  other: 1\n"), /found 0/);
  // The value of another block is not the artifact policy.
  assert.throws(
    () => artifactPolicy('artifacts:\nb:\n  contentSecurityPolicy: "x"\n'),
    /found 0/,
  );
});

test("a clean page passes in the four states and gives four images", async () => {
  const { faults, screenshots } = await check(page(), { screenshots: true });
  assert.deepEqual(faults.map(faultLine), []);
  assert.deepEqual(
    screenshots.map(({ width, theme }) => `${width} ${theme}`),
    ["390 light", "390 dark", "1360 light", "1360 dark"],
  );
  for (const { width, png } of screenshots) {
    assert.equal(png.toString("latin1", 1, 4), "PNG");
    assert.equal(png.readUInt32BE(16), width);
  }
  const [light, dark] = screenshots;
  assert.notDeepEqual(light.png, dark.png);
});

test("the option screens cuts a page into windows from the top", async () => {
  const html = page({
    css: ".row { height: 40px; margin: 0; }",
    body: '<p class="row">A row of words</p>'.repeat(50),
  });
  const { screens, screenshots } = await check(html, {
    screens: 3,
    screenshots: true,
  });
  const size = (png) => [png.readUInt32BE(16), png.readUInt32BE(20)];
  const expected = STATES.flatMap(({ width, height, theme }, state) => {
    const [, whole] = size(screenshots[state].png);
    const of = Math.ceil(whole / height);
    return Array.from({ length: Math.min(3, of) }, (_, index) => ({
      ...{ width, theme, index, of },
      size: [width, Math.min(height, whole - index * height)],
    }));
  });
  assert.deepEqual(
    screens.map(({ png, ...rest }) => ({ ...rest, size: size(png) })),
    expected,
  );
  // The phone page is longer than three windows. The other one ends in its
  // third window.
  assert.ok(screens[0].of > 3);
  assert.equal(screens.at(-1).of, 3);
  assert.ok(expected.at(-1).size[1] < 900);

  // The pictures are the page: each one equals its part of the whole picture.
  const tab = await browser.newPage();
  const same = await tab.evaluate(
    async ([whole, parts]) => {
      const pixels = async (source, top, height) => {
        const image = new Image();
        image.src = `data:image/png;base64,${source}`;
        await image.decode();
        const canvas = new OffscreenCanvas(image.width, height ?? image.height);
        const context = canvas.getContext("2d");
        context.drawImage(image, 0, -top);
        return context.getImageData(0, 0, canvas.width, canvas.height);
      };
      const results = [];
      for (const [index, part] of parts.entries()) {
        const cut = await pixels(part, 0);
        const from = await pixels(whole, index * 844, cut.height);
        results.push(cut.data.every((value, i) => value === from.data[i]));
      }
      return results;
    },
    [
      screenshots[0].png.toString("base64"),
      screens.slice(0, 3).map(({ png }) => png.toString("base64")),
    ],
  );
  await tab.close();
  assert.deepEqual(same, [true, true, true]);
  assert.deepEqual((await check(html)).screens, []);
});

for (const planted of PLANTED) {
  test(`${planted.check}: ${planted.name}`, async () => {
    const { faults } = await check(page(planted), {
      fonts: [FONT, ...(planted.fonts ?? [])],
    });
    const lines = faults.map(faultLine);
    const states = STATES.filter((state) => !planted.phone || state.phone);
    assert.deepEqual(
      faults.map(({ check, state }) => [check, state.width, state.theme]),
      states.map(({ width, theme }) => [planted.check, width, theme]),
      lines.join("\n"),
    );
    for (const { element, value } of faults) {
      if (typeof planted.element === "string")
        assert.equal(element, planted.element);
      else assert.match(element, planted.element);
      assert.match(value, planted.value);
    }
  });
}

test("each check has a planted fault", () => {
  assert.deepEqual(
    [...new Set(PLANTED.map((planted) => planted.check))].sort(),
    [...CHECKS].sort(),
  );
});

for (const good of PASSING) {
  test(`no fault: ${good.name}`, async () => {
    const { faults } = await check(page(good));
    assert.deepEqual(faults.map(faultLine), []);
    if (good.lines) assert.ok((await linesOf(page(good))) > 1);
  });
}

/** How many lines the element `.narrow` has, so no case passes on one line. */
async function linesOf(html) {
  const context = await browser.newContext({ viewport: STATES[0] });
  try {
    await context.route("**/*", (route) => route.abort());
    const tab = await context.newPage();
    await tab.setContent(html);
    return await tab.evaluate(() => {
      const range = document.createRange();
      range.selectNodeContents(document.querySelector(".narrow"));
      const boxes = [...range.getClientRects()].filter((box) => box.width);
      return new Set(boxes.map((box) => box.bottom)).size;
    });
  } finally {
    await context.close();
  }
}

test("the broken words of one element are one fault with a count", async () => {
  const { faults } = await check(
    page({
      css: ".narrow { width: 60px; overflow-wrap: anywhere; }",
      body: '<p class="narrow">comprehension of 1,234,567,890 reads</p>',
    }),
  );
  assert.deepEqual(
    faults.map(({ check, value, count }) => [check, value, count]),
    STATES.map(() => ["broken-word", "comprehension", 2]),
  );
});

test("the browser sends no WebRTC packet", async () => {
  // A context of its own, without the inert peer connection of `checkPage`.
  const listener = createSocket("udp4");
  let packets = 0;
  listener.on("message", () => (packets += 1));
  listener.bind(0, "127.0.0.1");
  await once(listener, "listening");
  const context = await browser.newContext();
  try {
    const tab = await context.newPage();
    await tab.evaluate(async (port) => {
      const peer = new RTCPeerConnection({
        iceServers: [{ urls: `stun:127.0.0.1:${port}` }],
      });
      peer.createDataChannel("x");
      await peer.setLocalDescription(await peer.createOffer());
      await new Promise((done) => setTimeout(done, 1_000));
      peer.close();
    }, listener.address().port);
    assert.equal(packets, 0);
  } finally {
    await context.close();
    listener.close();
  }
});

test("a request that the policy allows is still refused and reported", async () => {
  const { faults } = await check(
    page({
      body: '<img class="remote" alt="Remote" src="https://outside.invalid/a.png">',
    }),
    { policy: "default-src * 'unsafe-inline'" },
  );
  assert.deepEqual(
    faults.map(({ check, element, value }) => [check, element, value]),
    STATES.map(() => [
      "network",
      'img.remote "Remote"',
      "https://outside.invalid/a.png",
    ]),
  );
});

test("a library URL cannot leave its folder", async () => {
  writeFileSync(join(root, "secret.js"), "document.title = 'left'");
  const url = `${LIB}..%2Fsecret.js`;
  const { faults } = await check(
    page({ body: `<script src="${url}"></script>` }),
  );
  assert.deepEqual(
    faults.map(({ check, value }) => [check, value]),
    STATES.map(() => ["network", url]),
  );
});

test("a page without a viewport meta element is too wide on the phone", async () => {
  const { faults } = await check(page({ meta: "" }));
  const found = faults.filter(({ check }) => check === "overflow");
  assert.deepEqual(
    found.map(({ state, element, value }) => [state.width, element, value]),
    [
      [390, "html", "980 px wide"],
      [390, "html", "980 px wide"],
    ],
  );
});

test("a blank band far down a long page is found at its place", async () => {
  const { faults } = await check(
    page({
      css: ".row { height: 40px; margin: 0; } .gap { height: 300px; }",
      body: `${'<p class="row">A row of words</p>'.repeat(500)}<div class="gap"></div>${'<p class="row">A row of words</p>'.repeat(100)}`,
    }),
  );
  assert.deepEqual(
    faults.map(({ check, element }) => [check, element]),
    [
      ["dead-space", "div.gap"],
      ["dead-space", "div.gap"],
    ],
    faults.map(faultLine).join("\n"),
  );
  assert.ok(parseInt(faults[0].value.split("from ")[1], 10) > 20_000);
});

test("two runs on one page give the same report", async () => {
  const html = page({
    css: ".small { font-size: 11px; } .faint { color: light-dark(#999, #666); }",
    body: `${'<p class="small faint">Again</p>'.repeat(3)}
      ${[3, 1, 2].map((n) => `<img alt="" src="${LIB}${n}.png">`).join("")}
      <script>
        console.error("from " + location.href);
        for (const n of [9, 7, 8]) fetch("https://outside.invalid/" + n).catch(() => {});
      </script>`,
  });
  const loose = "default-src * 'unsafe-inline'";
  const first = await check(html, { policy: loose });
  const second = await check(html, { policy: loose });
  assert.deepEqual(second, first);
  assert.deepEqual(
    [...new Set(first.faults.map((fault) => fault.check))],
    ["type-floor", "contrast", "console", "network"],
  );
  assert.equal(first.faults[0].count, 3);
});

test("a page that never ends stops at the time limit", async () => {
  await assert.rejects(
    check(page({ body: "<script>for (;;) {}</script>" }), { timeout: 3_000 }),
    /time limit|Timeout/,
  );
});

test("a page reads the time of the option now, and its timers run", async () => {
  const now = "2027-03-01T09:08:00Z";
  const html = page({
    body: `<script>
      const read = () => console.error(new Date().toISOString());
      read();
      setTimeout(read, 0);
    </script>`,
  });
  const times = async (options) =>
    (await check(html, options)).faults.map(({ value, count }) => [
      value,
      count,
    ]);
  const set = [new Date(now).toISOString(), 2];
  assert.deepEqual(
    await times({ now }),
    STATES.map(() => set),
  );
  // Without the option the page reads the clock of the machine.
  const before = Date.now();
  for (const [value] of await times())
    assert.ok(Math.abs(Date.parse(value) - before) < 60_000, value);
});

test("the error of a state names it and has the states before it", async () => {
  // The page ends in light and never in dark.
  const body = `<script>
    while (matchMedia("(prefers-color-scheme: dark)").matches) {}
  </script>`;
  await assert.rejects(
    // The light state must end in this time, also on a slow machine.
    check(page({ body }), { timeout: 15_000, screens: 1 }),
    ({ name, check, state, result }) => {
      assert.equal(name, "TimeoutError");
      assert.equal(check, "time-limit");
      assert.deepEqual(state, { width: 390, theme: "dark" });
      assert.deepEqual(result.faults, []);
      assert.deepEqual(
        result.screens.map(({ width, theme }) => [width, theme]),
        [[390, "light"]],
      );
      return true;
    },
  );
});

test("the error of a state stays when the caller ends the browser", async () => {
  const own = await launchBrowser();
  const open = own.newContext.bind(own);
  own.newContext = async (options) => {
    const context = await open(options);
    // The page says that its measurement runs.
    context.on("console", () => own.close());
    return context;
  };
  const body = '<script>console.log("started"); for (;;) {}</script>';
  await assert.rejects(
    check(page({ body }), { browser: own }),
    ({ state, result }) => {
      assert.deepEqual(state, { width: 390, theme: "light" });
      assert.deepEqual(result, { faults: [], screenshots: [], screens: [] });
      return true;
    },
  );
});

test("a page that navigates gives an error that names it", async () => {
  for (const body of [
    '<meta http-equiv="refresh" content="0;url=about:blank">',
    '<meta http-equiv="refresh" content="0;url=https://outside.invalid/">',
    "<script>location.reload()</script>",
  ])
    await assert.rejects(check(page({ body })), ({ check, state }) => {
      assert.equal(check, "navigation", body);
      assert.deepEqual(state, { width: 390, theme: "light" });
      return true;
    });
  // An address in the page is no navigation.
  const body = '<script>location.hash = "here"</script>';
  assert.deepEqual((await check(page({ body }))).faults, []);
});

test("a library name that no file can have is a refused request", async () => {
  for (const name of ["a".repeat(300), "%00", "%zz"]) {
    const { faults } = await check(
      page({ body: `<script src="${LIB}${name}"></script>` }),
    );
    assert.deepEqual(
      faults.map(({ check }) => check),
      STATES.map(() => "network"),
    );
  }
});

test("a flood of texts is cut and counted", async () => {
  const { kept, text } = BOUNDS;
  for (const [name, one] of [
    ["console", "console.error(i + long)"],
    ["csp", "new Image().src = `https://outside.invalid/${i}/${long}`"],
    [
      "network",
      `document.head.append(Object.assign(document.createElement("script"),
        { src: "${LIB}" + i + "/" + long }))`,
    ],
  ]) {
    const body = `<script>
      const long = "x".repeat(10_000);
      for (let i = 0; i < 120; i++) ${one};
    </script>`;
    const { faults } = await check(page({ body }));
    const light = faults.slice(0, kept + 1);
    for (const { check, state, value, element } of light) {
      assert.deepEqual([check, state], [name, { width: 390, theme: "light" }]);
      assert.ok(value.length <= text && element.length <= text);
    }
    assert.ok(light.some(({ value }) => value === `${120 - kept} more`));
    assert.equal(faults[kept + 1].state.theme, "dark");
  }
});

test("a report has 200 faults, and one more with the count", async () => {
  // 90 faults in each of the four states.
  const body = Array.from(
    { length: 90 },
    (_, i) => `<p class="c${i}" style="font-size: 13px">Small</p>`,
  ).join("");
  const { faults } = await check(page({ body }));
  assert.equal(faults.length, BOUNDS.faults + 1);
  assert.equal(
    faultLine(faults.at(-1)),
    "1360 dark too-many-faults: html: 160 more (limit: 200 faults)",
  );
});

test("a wide page gives a picture of the window only", async () => {
  const css = ".wide { width: 20000px; height: 20px; }";
  const { screenshots } = await check(
    page({ css, body: '<div class="wide"></div>' }),
    { screenshots: true },
  );
  assert.deepEqual(
    screenshots.map(({ png }) => png.readUInt32BE(16)),
    STATES.map(({ width }) => width),
  );
});

test("a page 100,000 px high gives its first windows", async () => {
  const { screens } = await check(
    page({ body: '<div style="height: 100000px"></div>' }),
    { screens: 2 },
  );
  assert.equal(screens.length, 2 * STATES.length);
  for (const { width, of, png } of screens) {
    assert.equal(png.readUInt32BE(16), width);
    assert.ok(of > 100);
  }
});

const TOUCH = "@media (hover: none) and (pointer: coarse)";
const ROW = '<p class="row">A row of words</p>';
/** A page of rows of 40 px, with no room around them. */
const rowsPage = (css, base) =>
  page({
    css: `body { padding: 0; } .row { height: 40px; margin: 0; } ${css}`,
    base,
  });
const heightOf = ({ png }) => png.readUInt32BE(20);

/** The colour of one pixel of a picture, as red, green and blue. */
async function pixel({ png }, x, y) {
  const tab = await browser.newPage();
  try {
    return await tab.evaluate(
      async ([source, x, y]) => {
        const image = new Image();
        image.src = `data:image/png;base64,${source}`;
        await image.decode();
        const context = new OffscreenCanvas(1, 1).getContext("2d");
        context.drawImage(image, -x, -y);
        return [...context.getImageData(0, 0, 1, 1).data].slice(0, 3).join();
      },
      [png.toString("base64"), x, y],
    );
  } finally {
    await tab.close();
  }
}

test("the phone picture has the styles of a touch screen", async () => {
  const html = rowsPage(
    `.mark { height: 200px; background: #00f; } ${TOUCH} { .mark { background: #f00; } }`,
    `${ROW.repeat(40)}<div class="mark"></div>`,
  );
  const { faults, screenshots, screens } = await check(html, {
    screenshots: true,
    screens: 3,
  });
  assert.deepEqual(faults.map(faultLine), []);
  const colours = ["255,0,0", "255,0,0", "0,0,255", "0,0,255"];
  for (const [index, colour] of colours.entries()) {
    assert.equal(heightOf(screenshots[index]), 1800);
    assert.equal(await pixel(screenshots[index], 5, 1700), colour);
  }
  // The windows are parts of the same picture.
  const third = screens.filter(({ width, index }) => width < 760 && index > 1);
  assert.equal(third.length, 2);
  for (const one of third) assert.equal(await pixel(one, 5, 20), "255,0,0");
});

test("dead-space measures the page of a touch screen", async () => {
  const higher = rowsPage(
    `${TOUCH} { .row { height: 60px; } }`,
    ROW.repeat(40),
  );
  assert.deepEqual((await check(higher)).faults.map(faultLine), []);
  const gap = rowsPage(
    `.gap { height: 0; } ${TOUCH} { .gap { height: 300px; } }`,
    `${ROW.repeat(20)}<div class="gap"></div>${ROW.repeat(20)}`,
  );
  const { faults } = await check(gap);
  assert.deepEqual(
    faults.map(({ check, element }) => [check, element]),
    [
      ["dead-space", "div.gap"],
      ["dead-space", "div.gap"],
    ],
    faults.map(faultLine).join("\n"),
  );
  // Without the touch screen, the blank band is at the end of the page.
  const top = parseInt(faults[0].value.split("from ")[1], 10);
  assert.ok(top > 760 && top <= 800, faults[0].value);
});

test("the window grows once, and never over the height of the picture", async () => {
  const measured = async (html) => {
    const windows = [];
    const recorder = {
      async newContext(state) {
        const context = await browser.newContext(state);
        context.on("page", (tab) => {
          const set = tab.setViewportSize.bind(tab);
          tab.setViewportSize = (size) => {
            windows.push(size.height);
            return set(size);
          };
        });
        return context;
      },
    };
    const { screenshots } = await check(html, {
      browser: recorder,
      screenshots: true,
    });
    return { windows, screenshots };
  };
  const twice = (heights) => [...heights, ...heights];
  const fill = ".box { background: linear-gradient(#00f, #00f 50%, #0f0); } ";

  // Each new height of the window gives a page that is twice as high.
  const loop = await measured(
    rowsPage(
      fill,
      `${ROW}<div class="box"></div><script>
        const grow = () => {
          document.querySelector(".box").style.height = 2 * innerHeight + "px";
        };
        grow();
        addEventListener("resize", grow);
      </script>`,
    ),
  );
  assert.deepEqual(loop.windows, twice([1728, 844]));
  assert.deepEqual(loop.screenshots.map(heightOf), [1728, 1728, 1840, 1840]);

  // This page keeps the picture without the touch styles.
  const follows = await measured(
    rowsPage(
      `${fill} .box { height: calc(100vh + 460px); } ${TOUCH} { .box { background: #f00; } }`,
      `${ROW}<div class="box"></div>`,
    ),
  );
  assert.deepEqual(follows.windows, twice([1344, 844]));
  assert.deepEqual(follows.screenshots.map(heightOf), [1344, 1344, 1400, 1400]);
  assert.equal(await pixel(follows.screenshots[0], 5, 100), "0,0,255");

  const box = (style) =>
    rowsPage(fill, `<div class="box" style="${style}"></div>`);
  const most = await measured(box(`height: ${BOUNDS.height}px`));
  assert.deepEqual(most.windows, twice([BOUNDS.height, 844]));
  // The window of a higher page, and of a page that is too wide, stays.
  const higher = box(`height: ${BOUNDS.height + 1}px`);
  assert.deepEqual((await measured(higher)).windows, []);
  const wide = box("height: 2000px; width: 2000px");
  assert.deepEqual((await measured(wide)).windows, []);
});

test("the higher window of the picture adds no fault", async () => {
  const { faults } = await check(
    rowsPage(
      `${TOUCH} { .row { min-height: 41px; } }`,
      `${ROW.repeat(150)}<img loading="lazy" alt="Far" width="50" height="50" src="https://outside.invalid/a.png"><script>
        const high = () => innerHeight > 900 && console.error("high");
        addEventListener("resize", high);
        new ResizeObserver(high).observe(document.documentElement);
        new IntersectionObserver(([one]) => {
          if (one.isIntersecting) console.error("seen");
        }).observe(document.querySelector("img"));
      </script>`,
    ),
    { policy: "default-src * 'unsafe-inline'" },
  );
  assert.deepEqual(faults.map(faultLine), []);
});

test("a prefetch of the page reaches no address", async () => {
  let connections = 0;
  const outside = createServer((socket) => {
    connections += 1;
    socket.destroy();
  });
  outside.listen(0, "127.0.0.1");
  await once(outside, "listening");
  const url = `http://127.0.0.1:${outside.address().port}`;
  const rule = (name) => [
    { source: "list", urls: [`${url}/${name}`], eagerness: "immediate" },
  ];
  const rules = { prefetch: rule("a"), prerender: rule("b") };
  try {
    await check(
      page({
        body: `<link rel="preconnect" href="${url}">
          <script type="speculationrules">${JSON.stringify(rules)}</script>`,
      }),
    );
    assert.equal(connections, 0);
  } finally {
    outside.close();
  }
});

test("checkPage needs a policy", async () => {
  await assert.rejects(checkPage(page(), {}), TypeError);
});

/** Serves texts by path, and 404 for each other path. */
async function serve(t, files) {
  const server = createHttpServer(({ url }, response) => {
    const text = files[url];
    response.writeHead(text === undefined ? 404 : 200, {
      "content-type": url.endsWith(".css") ? "text/css" : "text/html",
      "content-security-policy": "default-src * 'unsafe-inline'",
    });
    response.end(text);
  });
  server.listen(0, "127.0.0.1");
  await once(server, "listening");
  t.after(() => {
    server.closeAllConnections();
    server.close();
  });
  return `http://127.0.0.1:${server.address().port}`;
}
const PLAIN =
  '<!doctype html><html lang="en"><meta name="viewport" content="width=device-width"><title>Page</title>';

test("checkUrl measures a page with the files of its own server", async (t) => {
  const origin = await serve(t, {
    "/a/page": `${PLAIN}<link rel="stylesheet" href="/small.css"><link rel="stylesheet" href="/gone.css">
      <p>Words</p><img alt="One" src="https://one.invalid/a.png"><img alt="Two" src="https://two.invalid/a.png">`,
    "/small.css": "p { font-size: 11px; }",
  });
  const asked = [];
  const { faults, screenshots } = await checkUrl(`${origin}/a/page`, {
    browser,
    screenshots: true,
    answer(url) {
      asked.push(url);
      return url.startsWith("https://one.invalid/")
        ? {
            status: 200,
            headers: { "content-type": "image/svg+xml" },
            body: '<svg xmlns="http://www.w3.org/2000/svg" width="9" height="9"/>',
          }
        : null;
    },
  });
  assert.equal(screenshots.length, 4);
  assert.deepEqual(
    faults.map(({ check, element, value }) => [check, element, value]),
    STATES.flatMap(() => [
      ["type-floor", 'p "Words"', "11 px"],
      [
        "console",
        "html",
        "Failed to load resource: the server responded with a status of 404 (Not Found): page:/gone.css",
      ],
      ["network", 'img "Two"', "https://two.invalid/a.png"],
    ]),
  );
  // Its own server answers the page and its files, and the caller the rest.
  assert.deepEqual([...new Set(asked)].sort(), [
    "https://one.invalid/a.png",
    "https://two.invalid/a.png",
  ]);
});

test("checkUrl measures the page after ready", async (t) => {
  const origin = await serve(t, {
    "/": `${PLAIN}<p>Words</p><script>
      setTimeout(() => (document.querySelector("p").id = "late"), 300);
    </script><style>#late { font-size: 11px; }</style>`,
  });
  const count = async (ready) =>
    (await checkUrl(`${origin}/`, { browser, ready })).faults.length;
  assert.equal(await count((page) => page.locator("#late").waitFor()), 4);
  await assert.rejects(
    checkUrl(`${origin}/`, {
      ...{ browser, timeout: 2_000 },
      ready: (page) => page.locator("#never").waitFor(),
    }),
    ({ check, state }) => check === "time-limit" && state.width === 390,
  );
});

test("checkUrl can give more than 200 faults", async (t) => {
  const small = Array.from(
    { length: 90 },
    (_, i) => `<p class="c${i}" style="font-size: 13px">Small</p>`,
  ).join("");
  const url = `${await serve(t, { "/": PLAIN + small })}/`;
  const all = await checkUrl(url, { browser, maxFaults: 1_000 });
  assert.equal(all.faults.length, 360);
  const { faults } = await checkUrl(url, { browser });
  assert.equal(faults.length, BOUNDS.faults + 1);
});

test("checkUrl gives the picture of a phone with a touch screen", async (t) => {
  // Without the touch screen each row is 40 px, and the end of the page is a
  // blank band.
  const url = `${await serve(t, {
    "/": `${PLAIN}<style>
      body { margin: 0; min-height: 100vh; }
      p { height: 40px; margin: 0; }
      @media (hover: none) and (pointer: coarse) { p { height: 60px; } }
    </style>${"<p>A row of words</p>".repeat(40)}`,
  })}/`;
  const { faults, screenshots } = await checkUrl(url, {
    ...{ browser, screenshots: true },
  });
  assert.deepEqual(faults.map(faultLine), []);
  assert.deepEqual(
    screenshots.map(({ png }) => png.readUInt32BE(20)),
    [2400, 2400, 1600, 1600],
  );
});

test("the command writes the report and four images, and its exit code tells", () => {
  const cli = (...args) =>
    spawnSync(
      process.execPath,
      [fileURLToPath(new URL("cli.mjs", import.meta.url)), ...args],
      { encoding: "utf8" },
    );
  const command = (name, html) => {
    const file = join(root, `${name}.html`);
    const out = join(root, name);
    writeFileSync(file, html);
    const { status, stdout, stderr } = cli(
      ...[file, out, "--lib", libDir, "--font", FONT],
    );
    assert.equal(stderr, "");
    const report = JSON.parse(readFileSync(join(out, "report.json"), "utf8"));
    for (const { width, theme } of STATES)
      assert.ok(readFileSync(join(out, `${width}-${theme}.png`)).length > 1000);
    return { status, stdout, faults: report.faults };
  };
  const good = command("clean", page());
  assert.equal(good.status, 0, good.stdout);
  assert.deepEqual(good.faults, []);

  const bad = command("bad", page(PLANTED[0]));
  assert.equal(bad.status, 1);
  assert.equal(bad.faults.length, 4);
  assert.deepEqual(bad.faults[0].state, { width: 390, theme: "light" });
  assert.match(bad.stdout, /^390 light overflow: div\.wide/m);

  assert.equal(cli("only-one-argument").status, 2);
  const missing = cli(join(root, "no-file.html"), root);
  assert.equal(missing.status, 2);
  assert.match(missing.stdout, /was not measured/);
});
