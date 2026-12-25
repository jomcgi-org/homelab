import { once } from "node:events";
import { readFile } from "node:fs/promises";
import { createServer } from "node:http";
import { extname, resolve, sep } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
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
  "popup",
  "page-height",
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

/**
 * What a page can send. Its text is not from the caller, so a page that never
 * stops must not fill the memory of this process.
 */
export const BOUNDS = {
  /** Characters of one text. */
  text: 500,
  /** Different console messages, violations and refused addresses, each. */
  kept: 50,
  /** Faults of one report. */
  faults: 200,
  /** CSS px. A picture of a page 1360 px wide has 163 MB at this height. */
  height: 30_000,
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

/**
 * A text of the page with at most `BOUNDS.text` characters. It is a string of
 * its own, because a slice keeps the whole text in memory.
 */
function cut(text) {
  const all = String(text);
  if (all.length <= BOUNDS.text) return all;
  return Buffer.from(`${all.slice(0, BOUNDS.text - 1)}…`).toString();
}

/** Counts the texts of a page, and keeps the first `BOUNDS.kept` of them. */
function tally() {
  const counts = new Map();
  let more = 0;
  return {
    add(text) {
      const key = cut(text);
      if (counts.has(key) || counts.size < BOUNDS.kept)
        counts.set(key, (counts.get(key) ?? 0) + 1);
      else more += 1;
    },
    /** True for a text that came before. A text not kept can be any text. */
    has: (text) => more > 0 || counts.has(cut(text)),
    /** Each text with its count, then the number of the texts not kept. */
    entries: () => [...counts, ...(more ? [[`${more} more`, 1]] : [])],
  };
}

/** The bytes of a library file, or null when the folder cannot give it. */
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
  if (!file.startsWith(root + sep) || path.includes("\0")) return null;
  // A file system has no longer name.
  if (path.split("/").some((name) => Buffer.byteLength(name) > 255))
    return null;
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
  } catch {
    // The page chose the name, so no error of it may leave this function.
    return null;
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
function watchPage(kept) {
  globalThis.pageCheckViolations = [];
  globalThis.pageCheckMoreViolations = 0;
  document.addEventListener("securitypolicyviolation", (event) => {
    if (globalThis.pageCheckViolations.length >= kept)
      return void (globalThis.pageCheckMoreViolations += 1);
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

/**
 * Runs in a blank page: the picture of a page, cut into windows from the top.
 * The picture can stop before the end of a page of `total` px.
 */
async function cutWindows({ source, width, height, total, most }) {
  const image = new Image();
  image.src = source;
  await image.decode();
  const of = Math.ceil(total / height);
  const length = Math.min(Math.ceil(image.height / height), most);
  return Array.from({ length }, (_, index) => {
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
  for (const { check, kind, count = 1, ...texts } of faults) {
    const element = cut(texts.element);
    const value = cut(texts.value);
    const limit = cut(texts.limit);
    const key = JSON.stringify([check, cut(kind ?? element), value, limit]);
    if (groups.has(key)) groups.get(key).count += count;
    else groups.set(key, { check, element, value, limit, count });
  }
  return [...groups.values()];
}
const byText = (a, b) => {
  const [x, y] = [a, b].map((f) => `${f.value} ${f.element}`);
  return x < y ? -1 : x > y ? 1 : 0;
};

/** The faults that a page can still add while the library measures it. */
async function lateFaults(page, tools, seen, steady) {
  const violations = await tools.evaluate((t) => t.violations());
  const late = [
    ...seen.logs.entries().map(([value, count]) => ({
      check: "console",
      element: "html",
      value,
      limit: "no error",
      count,
    })),
    ...(violations.length
      ? violations
      : seen.policyLogs
          .entries()
          .map(([value, count]) => ({ element: "html", value, count }))
    ).map(({ element, value, count }) => ({
      check: "csp",
      element,
      value: steady(value),
      limit: "no violation",
      count,
    })),
  ];
  for (const [target] of seen.refused.entries())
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
  if (seen.popups)
    late.push({
      check: "popup",
      element: "html",
      value: "a new window",
      limit: "no window",
      count: seen.popups,
    });
  return late;
}

async function measure(page, lab, url, state, options, seen, steady) {
  await page.goto(url, { waitUntil: "load", timeout: options.timeout });
  await options.ready?.(page);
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

  // The browser gives this height, so the page cannot write it.
  const session = await page.context().newCDPSession(page);
  const contentSize = async () => {
    const { cssContentSize } = await session.send("Page.getLayoutMetrics");
    return {
      width: Math.ceil(cssContentSize.width),
      height: Math.ceil(cssContentSize.height),
    };
  };
  const { width, height } = await contentSize();
  const tall = height > BOUNDS.height;
  if (tall)
    found.push({
      check: "page-height",
      element: "html",
      value: `${height} px`,
      limit: `${BOUNDS.height} px`,
    });

  // The picture has no more rows than its readers need.
  let rows = options.screens * state.height;
  if (options.screenshots) rows = BOUNDS.height;
  else if (state.phone && !tall) rows = height;
  let png;
  let late;
  if (rows) {
    const size = { width: state.width, height: Math.min(rows, height) };
    const picture = (fullPage) =>
      page.screenshot({
        fullPage,
        clip: { x: 0, y: 0, ...size },
        // "initial" adds no style element, which a strict policy would refuse.
        caret: "initial",
      });
    // Chromium draws a picture that is higher than the window without the
    // touch screen: `hover: none` and `pointer: coarse` do not match in it. So
    // the window gets the height of the picture, if the page keeps its own.
    const touchPicture = async () => {
      await page.setViewportSize(size);
      await page.evaluate(settlePage);
      const kept = (await contentSize()).height === height;
      const touch = kept ? await picture(false) : null;
      await page.setViewportSize(state);
      return touch;
    };
    const high = state.phone && size.height > state.height;
    if (options.own)
      png = (high ? await touchPicture() : null) ?? (await picture(true));
    else {
      png = await picture(true);
      // A page can answer a higher window with a request or an error, which no
      // reader of a phone gets. So its faults are complete before that, with
      // the answers to the first picture. The window never gets higher than
      // `BOUNDS.height`.
      if (high && !tall && width <= state.width) {
        await page.evaluate(settlePage);
        late = await lateFaults(page, tools, seen, steady);
        png = (await touchPicture()) ?? png;
      }
    }
  }
  const source = png && `data:image/png;base64,${png.toString("base64")}`;
  const pageHeight = await tools.evaluate((t) => t.pageHeight());
  // A page that fills the window has room to spare and no gap to scroll past.
  // The 16 px are the default margins of the body.
  if (state.phone && !tall && pageHeight > state.height + 16) {
    const blank = await lab.evaluate(tallestBlank, { source, end: pageHeight });
    if (blank.height > LIMITS.blank)
      found.push({
        check: "dead-space",
        element: await tools.evaluate((t, band) => t.atBand(band), blank),
        value: `${blank.height} px blank from ${blank.top} px`,
        limit: `${LIMITS.blank} px`,
      });
  }

  const windows = options.screens
    ? await lab.evaluate(cutWindows, {
        source,
        width: state.width,
        height: state.height,
        total: height,
        most: options.screens,
      })
    : [];

  late ??= await lateFaults(page, tools, seen, steady);
  const all = [...found, ...late.sort(byText)];
  return {
    faults: merge(
      CHECKS.flatMap((name) => all.filter((f) => f.check === name)),
    ),
    png,
    screens: windows.map((one) => ({
      ...one,
      png: Buffer.from(one.png, "base64"),
    })),
  };
}

/** The frame of a request, or null when its window is not open yet. */
function frameOf(request) {
  try {
    return request.frame();
  } catch {
    return null;
  }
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
    // A prefetch of speculation rules and a preconnect do not pass through
    // request routing. They go to this proxy, and nothing listens there.
    proxy: { server: "http://127.0.0.1:1", bypass: new URL(url).host },
  });
  // The port changes with each run, and a report must not.
  const steady = (text) => text.replaceAll(new URL(url).origin, "page:");
  const seen = {
    logs: tally(),
    policyLogs: tally(),
    refused: tally(),
    popups: 0,
  };
  // Each of these ends the measurement. `check` names the reason.
  const { promise: stopped, reject } = Promise.withResolvers();
  stopped.catch(() => {});
  const stop = (check, message, name = "Error") =>
    reject(Object.assign(new Error(message), { name, check }));
  let timer;
  try {
    const page = await context.newPage();
    let opened = false;
    const leave = () => stop("navigation", "the page left its address");

    async function answer(route) {
      const request = route.request();
      const frame = frameOf(request);
      // A request of a new window. The window is the fault.
      if (frame?.page() !== page) return route.abort("blockedbyclient");
      if (request.isNavigationRequest() && frame === page.mainFrame()) {
        if (!opened && request.url() === url) {
          opened = true;
          return route.continue();
        }
        leave();
        return route.abort("aborted");
      }
      if (options.own && new URL(request.url()).origin === new URL(url).origin)
        return route.continue();
      if (request.method() === "GET") {
        const file = await options.answer(request.url());
        if (file) return route.fulfill(file);
      }
      seen.refused.add(request.url());
      return route.abort("blockedbyclient");
    }
    // Playwright calls the handler from an event, so an error of it would end
    // the process. A request with no answer stays without one.
    await context.route("**/*", (route) => answer(route).catch(() => {}));
    await context.routeWebSocket("**/*", (socket) => {
      seen.refused.add(socket.url());
      socket.close().catch(() => {});
    });
    context.on("page", (other) => {
      seen.popups += 1;
      other.close().catch(() => {});
    });
    page.on("crash", () => stop("crash", "the tab of the page ended"));
    // An address without a request, such as about:blank.
    page.on("framenavigated", (frame) => {
      if (frame === page.mainFrame() && frame.url().split("#")[0] !== url)
        leave();
    });
    page.on("pageerror", (error) => seen.logs.add(steady(cut(error))));
    page.on("console", (message) => {
      if (message.type() !== "error") return;
      const text = steady(cut(message.text()));
      // The browser's own messages have no arguments. The checks `network` and
      // `csp` report these two, so `console` keeps the words of the page.
      if (!message.args().length) {
        if (seen.refused.has(message.location().url)) return;
        if (/Content[ -]Security[ -]Policy/i.test(message.text()))
          return seen.policyLogs.add(text);
        // The server of the caller refused it, and the text has no address.
        const from = steady(message.location().url);
        if (options.own && from.startsWith("page:"))
          return seen.logs.add(`${text}: ${from}`);
      }
      seen.logs.add(text);
    });
    await context.addInitScript(watchPage, BOUNDS.kept);
    // The timers of the page run on. Only its date stands still.
    if (options.now !== undefined)
      await context.clock.setFixedTime(options.now);
    timer = setTimeout(
      () =>
        stop(
          "time-limit",
          `the page passed the time limit of ${options.timeout} ms at ${state.width} px, ${state.theme}`,
          "TimeoutError",
        ),
      options.timeout,
    );
    const measured = measure(page, lab, url, state, options, seen, steady);
    return await Promise.race([
      measured.catch(async (error) => {
        // A page that leaves breaks the measurement first, and the event with
        // the reason comes after it.
        await Promise.race([stopped, sleep(200)]);
        throw error;
      }),
      stopped,
    ]);
  } finally {
    clearTimeout(timer);
    // It fails when the caller ended the browser. That must not hide the
    // error of the state.
    await context.close().catch(() => {});
  }
}

/** Measures the page at `url` in the four states. */
async function checkStates(browser, url, options) {
  const { screenshots, maxFaults } = options;
  let labContext;
  try {
    labContext = await browser.newContext();
    const lab = await labContext.newPage();
    const result = { faults: [], screenshots: [], screens: [] };
    let more = 0;
    let last;
    /** The result, with one fault for the faults that it does not have. */
    const complete = () => {
      if (more)
        result.faults.push({
          check: "too-many-faults",
          state: last,
          element: "html",
          value: `${more} more`,
          limit: `${maxFaults} faults`,
          count: 1,
        });
      return result;
    };
    for (const state of STATES) {
      const { width, theme } = state;
      const {
        faults,
        png,
        screens: windows,
      } = await checkState(browser, lab, url, state, options).catch((error) => {
        throw Object.assign(error, {
          state: { width, theme },
          result: complete(),
        });
      });
      last = { width, theme };
      const room = maxFaults - result.faults.length;
      for (const { check, ...rest } of faults.slice(0, room))
        result.faults.push({ check, state: last, ...rest });
      more += Math.max(0, faults.length - room);
      if (screenshots) result.screenshots.push({ width, theme, png });
      for (const one of windows) result.screens.push({ width, theme, ...one });
    }
    return complete();
  } finally {
    // It fails when the caller ended the browser. That must not hide the error
    // of the state.
    await labContext?.close().catch(() => {});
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
 *   states before it. Its `check` names the reason, when the page is it.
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
  const running = browser ?? (await launchBrowser());
  const server = await servePage(html, policy);
  try {
    return await checkStates(running, server.url, {
      ...{ fonts, tick, screenshots, screens, timeout, now },
      maxFaults: BOUNDS.faults,
      answer: (address) => readLibrary(address, libDir),
    });
  } finally {
    await server.close();
    if (!browser) await running.close();
  }
}

/**
 * Measures a page that a server of the caller gives, in the four states. The
 * server answers each request to its own origin, and its headers have the
 * policy.
 *
 * @param {string} url The address of the page on the server.
 * @param {object} [options] `fonts`, `tick`, `screenshots`, `screens`,
 *   `timeout`, `now` and `browser` are the options of `checkPage`.
 * @param {(url: string) => object | null | Promise<object | null>} [options.answer]
 *   The answer to a GET request for another origin, as `status`, `headers` and
 *   `body`. Without an answer the request is refused and reported.
 * @param {(page: import("playwright-core").Page) => Promise<unknown>} [options.ready]
 *   Runs after the load event. The page is measured when it resolves.
 * @param {number} [options.maxFaults] The faults that the result can have.
 * @returns {ReturnType<typeof checkPage>}
 */
export async function checkUrl(
  url,
  {
    answer = () => null,
    ready,
    maxFaults = BOUNDS.faults,
    fonts = [],
    tick = ".tick",
    screenshots = false,
    screens = 0,
    timeout = 30_000,
    now,
    browser,
  } = {},
) {
  const running = browser ?? (await launchBrowser());
  try {
    return await checkStates(running, url, {
      ...{ fonts, tick, screenshots, screens, timeout, now },
      ...{ own: true, answer, ready, maxFaults },
    });
  } finally {
    if (!browser) await running.close();
  }
}

/** One line of text for one fault. */
export function faultLine({ check, state, element, value, limit, count }) {
  const more = count > 1 ? `, ${count} times` : "";
  return `${state.width} ${state.theme} ${check}: ${element}: ${value} (limit: ${limit})${more}`;
}
