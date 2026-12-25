import { once } from "node:events";
import { readFile } from "node:fs/promises";
import { createServer } from "node:http";
import { extname, resolve, sep } from "node:path";
import { launchBrowser } from "./browser.mjs";
import { pageTools } from "./page-tools.mjs";

/** The check names, in the order in which a report lists them. */
export const CHECKS = [
  "overflow",
  "type-floor",
  "touch",
  "input-size",
  "contrast",
  "dead-space",
  "clipped",
  "broken-word",
  "fonts",
  "console",
  "csp",
  "network",
];

/** Sizes in CSS px. README.md says what each check measures. */
export const LIMITS = {
  text: 14,
  tick: 12,
  touch: 44,
  input: 16,
  contrast: 4.5,
  contrastLarge: 3,
  large: 24,
  largeBold: 18.66,
  blank: 211,
  // In characters. A longer word may break.
  word: 20,
};

const VIEWPORTS = [
  { width: 390, height: 844, phone: true },
  { width: 1360, height: 900, phone: false },
];
export const STATES = VIEWPORTS.flatMap((viewport) =>
  ["light", "dark"].map((theme) => ({ ...viewport, theme })),
);

/** The public address of the artifact libraries. */
export const LIB_URL = "https://artifact.jomcgi.dev/_lib/";
const TYPES = {
  ".css": "text/css",
  ".html": "text/html; charset=utf-8",
  ".js": "text/javascript",
  ".json": "application/json",
  ".mjs": "text/javascript",
  ".png": "image/png",
  ".svg": "image/svg+xml",
  ".txt": "text/plain; charset=utf-8",
  ".wasm": "application/wasm",
  ".webp": "image/webp",
  ".woff2": "font/woff2",
};

/** The bytes of a library file, or null when the folder does not have it. */
async function readLibrary(url, libDir) {
  if (!libDir || !url.startsWith(LIB_URL)) return null;
  let path;
  try {
    path = decodeURIComponent(new URL(url).pathname.slice("/_lib/".length));
  } catch {
    return null;
  }
  const root = resolve(libDir);
  const file = resolve(root, path);
  if (!file.startsWith(root + sep)) return null;
  try {
    return {
      status: 200,
      headers: {
        "content-type": TYPES[extname(file)] ?? "application/octet-stream",
        // The edge sends this too. A sandboxed page has an opaque origin, so
        // a font or a script with an integrity hash needs it.
        "access-control-allow-origin": "*",
      },
      body: await readFile(file),
    };
  } catch (error) {
    if (["ENOENT", "EISDIR", "ENOTDIR"].includes(error.code)) return null;
    throw error;
  }
}

async function servePage(html, policy) {
  const server = createServer((_, response) => {
    response.writeHead(200, {
      "content-type": "text/html; charset=utf-8",
      "content-security-policy": policy,
      "cache-control": "no-store",
    });
    response.end(html);
  });
  server.listen(0, "127.0.0.1");
  await once(server, "listening");
  return {
    url: `http://127.0.0.1:${server.address().port}/`,
    async close() {
      server.closeAllConnections();
      await new Promise((done) => server.close(done));
    },
  };
}

/** Runs in the page before its own scripts, and in each frame. */
function watchPage() {
  globalThis.pageCheckViolations = [];
  document.addEventListener("securitypolicyviolation", (event) => {
    globalThis.pageCheckViolations.push({
      value: `${event.effectiveDirective} refused ${event.blockedURI}`,
      url: event.blockedURI,
      target: event.target,
    });
  });

  // A peer connection does not pass through request routing. Each use of this
  // one gives another inert value and a promise that never settles, so the
  // page adds no script error to the fault.
  globalThis.pageCheckPeers = 0;
  const inert = new Proxy(function () {}, {
    get: (target, key) => {
      if (key === Symbol.toPrimitive) return () => "";
      if (key === Symbol.iterator) return () => [].values();
      return Reflect.has(target, key) && key !== "name"
        ? Reflect.get(target, key)
        : inert;
    },
    apply: () => inert,
    construct: () => inert,
  });
  const Peer = new Proxy(function () {}, {
    get: (target, key) => Reflect.get(target, key) ?? inert,
    construct: () => {
      globalThis.pageCheckPeers += 1;
      return inert;
    },
  });
  for (const name of ["RTCPeerConnection", "webkitRTCPeerConnection"])
    if (name in globalThis) globalThis[name] = Peer;
}

/**
 * Runs in the page: waits for the fonts, then puts each animation at its end,
 * so the time of the measurement does not change the result. An animation
 * without an end cannot finish, so it stops at the page's own style. An end
 * can start the next animation, so this looks again, up to ten times.
 */
async function settlePage() {
  const frame = () => new Promise(requestAnimationFrame);
  await document.fonts.ready;
  await frame();
  await frame();
  for (let round = 0; round < 10; round++) {
    const running = document
      .getAnimations()
      .filter((animation) => animation.playState !== "finished");
    if (!running.length) return;
    for (const animation of running) {
      try {
        animation.finish();
      } catch {
        animation.cancel();
      }
    }
    await frame();
  }
}

/** Runs in a blank page: the tallest run of rows that have one flat colour. */
async function tallestBlank({ source, end }) {
  const image = new Image();
  image.src = source;
  await image.decode();
  const { width } = image;
  const height = Math.min(image.height, Math.ceil(end));
  const canvas = Object.assign(document.createElement("canvas"), {
    width,
    height: 1,
  });
  const context = canvas.getContext("2d", { willReadFrequently: true });
  const runs = [];
  let colour = null;
  // One row at a time: a canvas has a height limit that a long page passes.
  for (let y = 0; y < height; y++) {
    context.drawImage(image, 0, y, width, 1, 0, 0, width, 1);
    const row = new Uint32Array(
      context.getImageData(0, 0, width, 1).data.buffer,
    );
    const flat = row.every((pixel) => pixel === row[0]);
    if (flat && row[0] === colour) runs.at(-1).height += 1;
    else if (flat) runs.push({ top: y, height: 1 });
    colour = flat ? row[0] : null;
  }
  return runs.reduce((a, b) => (b.height > a.height ? b : a), {
    top: 0,
    height: 0,
  });
}

/** Runs in a blank page: the picture of a page, cut into windows from the top. */
async function cutWindows({ source, width, height, most }) {
  const image = new Image();
  image.src = source;
  await image.decode();
  const of = Math.ceil(image.height / height);
  return Array.from({ length: Math.min(of, most) }, (_, index) => {
    const top = index * height;
    const canvas = Object.assign(document.createElement("canvas"), {
      width,
      height: Math.min(height, image.height - top),
    });
    canvas.getContext("2d").drawImage(image, 0, -top);
    return { index, of, png: canvas.toDataURL("image/png").split(",")[1] };
  });
}

/** One fault for each check, kind of element and measured value. */
function merge(faults) {
  const groups = new Map();
  for (const { kind, ...fault } of faults) {
    const key = JSON.stringify([
      fault.check,
      kind ?? fault.element,
      fault.value,
      fault.limit,
    ]);
    if (groups.has(key)) groups.get(key).count += 1;
    else groups.set(key, { ...fault, count: 1 });
  }
  return [...groups.values()];
}
const byText = (a, b) => {
  const [x, y] = [a, b].map((f) => `${f.value} ${f.element}`);
  return x < y ? -1 : x > y ? 1 : 0;
};

async function measure(context, lab, url, state, options, refused) {
  const { origin } = new URL(url);
  // The port changes with each run, and a report must not.
  const steady = (text) => text.replaceAll(origin, "page:");
  const logs = [];
  const policyLogs = [];
  const page = await context.newPage();
  page.on("pageerror", (error) => logs.push(steady(String(error))));
  page.on("console", (message) => {
    if (message.type() !== "error") return;
    const text = message.text();
    // The browser's own messages have no arguments. The checks `network` and
    // `csp` report these two, so `console` keeps the words of the page.
    if (!message.args().length) {
      if (refused.has(message.location().url)) return;
      if (/Content[ -]Security[ -]Policy/i.test(text))
        return void policyLogs.push(steady(text));
    }
    logs.push(steady(text));
  });
  await page.goto(url, { waitUntil: "load", timeout: options.timeout });
  await page.evaluate(settlePage);

  const tools = await page.evaluateHandle(pageTools, {
    width: state.width,
    phone: state.phone,
    tick: options.tick,
    limits: LIMITS,
  });
  const found = await tools.evaluate((t) => t.audit());
  found.push(
    ...(await tools.evaluate((t, list) => t.missingFonts(list), options.fonts)),
  );

  let png;
  if (state.phone || options.screenshots || options.screens) {
    // "initial" adds no style element, which a strict policy would refuse.
    png = await page.screenshot({ fullPage: true, caret: "initial" });
  }
  const pageHeight = await tools.evaluate((t) => t.pageHeight());
  // A page that fills the window has room to spare and no gap to scroll past.
  // The 16 px are the default margins of the body.
  if (state.phone && pageHeight > state.height + 16) {
    const blank = await lab.evaluate(tallestBlank, {
      source: `data:image/png;base64,${png.toString("base64")}`,
      end: pageHeight,
    });
    if (blank.height > LIMITS.blank)
      found.push({
        check: "dead-space",
        element: await tools.evaluate((t, band) => t.atBand(band), blank),
        value: `${blank.height} px blank from ${blank.top} px`,
        limit: `${LIMITS.blank} px`,
      });
  }

  const cut = options.screens
    ? await lab.evaluate(cutWindows, {
        source: `data:image/png;base64,${png.toString("base64")}`,
        width: state.width,
        height: state.height,
        most: options.screens,
      })
    : [];

  const violations = await tools.evaluate((t) => t.violations());
  const late = [
    ...logs.map((value) => ({
      check: "console",
      element: "html",
      value,
      limit: "no error",
    })),
    ...(violations.length
      ? violations
      : policyLogs.map((value) => ({ element: "html", value }))
    ).map(({ element, value }) => ({
      check: "csp",
      element,
      value: steady(value),
      limit: "no violation",
    })),
  ];
  for (const target of refused)
    late.push({
      check: "network",
      element: await tools.evaluate((t, value) => t.named(value), target),
      value: steady(target),
      limit: "no request",
    });
  let peers = 0;
  for (const frame of page.frames())
    peers += await frame
      .evaluate(() => globalThis.pageCheckPeers)
      // A frame can go away before this call. The browser flag still holds.
      .catch(() => 0);
  if (peers)
    late.push({
      check: "network",
      element: "html",
      value: "WebRTC peer connection",
      limit: "no connection",
    });
  const all = [...found, ...late.sort(byText)];
  return {
    faults: merge(
      CHECKS.flatMap((name) => all.filter((f) => f.check === name)),
    ),
    png,
    screens: cut.map((one) => ({
      ...one,
      png: Buffer.from(one.png, "base64"),
    })),
  };
}

async function checkState(browser, lab, url, state, options) {
  const context = await browser.newContext({
    viewport: { width: state.width, height: state.height },
    isMobile: state.phone,
    hasTouch: state.phone,
    deviceScaleFactor: 1,
    colorScheme: state.theme,
    reducedMotion: "reduce",
    serviceWorkers: "block",
    acceptDownloads: false,
  });
  let timer;
  try {
    const refused = new Set();
    await context.route("**/*", async (route) => {
      const request = route.request();
      if (request.method() === "GET") {
        if (request.url() === url && request.isNavigationRequest())
          return route.continue();
        const file = await readLibrary(request.url(), options.libDir);
        if (file) return route.fulfill(file);
      }
      refused.add(request.url());
      return route.abort("blockedbyclient");
    });
    await context.routeWebSocket("**/*", (socket) => {
      refused.add(socket.url());
      socket.close();
    });
    await context.addInitScript(watchPage);
    // The timers of the page run on. Only its date stands still.
    if (options.now !== undefined)
      await context.clock.setFixedTime(options.now);
    const limit = new Promise((_, reject) => {
      timer = setTimeout(
        () =>
          reject(
            Object.assign(
              new Error(
                `the page passed the time limit of ${options.timeout} ms at ${state.width} px, ${state.theme}`,
              ),
              { name: "TimeoutError" },
            ),
          ),
        options.timeout,
      );
    });
    return await Promise.race([
      measure(context, lab, url, state, options, refused),
      limit,
    ]);
  } finally {
    clearTimeout(timer);
    await context.close();
  }
}

/**
 * Measures one HTML page in the four states.
 *
 * @param {string} html The whole document.
 * @param {object} options
 * @param {string} options.policy The Content-Security-Policy header value.
 * @param {string} [options.libDir] The folder that answers `LIB_URL`.
 * @param {string[]} [options.fonts] Families that must load.
 * @param {string} [options.tick] Selector of an axis tick label.
 * @param {boolean} [options.screenshots] Also return one PNG for each state.
 * @param {number} [options.screens] Also cut the page of each state into
 *   pictures of one window, from the top, at most this many.
 * @param {number} [options.timeout] Milliseconds for each state.
 * @param {string | number | Date} [options.now] The time that the page reads.
 *   Without it the page reads the clock of the machine.
 * @param {import("playwright-core").Browser} [options.browser] A browser from
 *   `launchBrowser`, for a caller that checks more than one page.
 * @returns {Promise<{faults: object[], screenshots: object[], screens: object[]}>}
 *   When a state fails, the error has that `state`, and `result` with the
 *   states before it.
 */
export async function checkPage(
  html,
  {
    policy,
    libDir,
    fonts = [],
    tick = ".tick",
    screenshots = false,
    screens = 0,
    timeout = 30_000,
    now,
    browser,
  },
) {
  if (typeof policy !== "string" || !policy)
    throw new TypeError("checkPage needs the policy header of the page");
  const options = { libDir, fonts, tick, screenshots, timeout, now };
  const running = browser ?? (await launchBrowser());
  const server = await servePage(html, policy);
  let labContext;
  try {
    labContext = await running.newContext();
    const lab = await labContext.newPage();
    const result = { faults: [], screenshots: [], screens: [] };
    for (const state of STATES) {
      const { width, theme } = state;
      const {
        faults,
        png,
        screens: cut,
      } = await checkState(running, lab, server.url, state, {
        ...options,
        screens,
      }).catch((error) => {
        throw Object.assign(error, { state: { width, theme }, result });
      });
      result.faults.push(
        ...faults.map(({ check, ...rest }) => ({
          check,
          state: { width, theme },
          ...rest,
        })),
      );
      if (screenshots) result.screenshots.push({ width, theme, png });
      result.screens.push(...cut.map((one) => ({ width, theme, ...one })));
    }
    return result;
  } finally {
    // It fails when the caller ended the browser. That must not hide the error
    // of the state, or leave the server open.
    await labContext?.close().catch(() => {});
    await server.close();
    if (!browser) await running.close();
  }
}

/** One line of text for one fault. */
export function faultLine({ check, state, element, value, limit, count }) {
  const more = count > 1 ? `, ${count} times` : "";
  return `${state.width} ${state.theme} ${check}: ${element}: ${value} (limit: ${limit})${more}`;
}
