// HTTP in front of the page check library. README.md has the contract.
import { existsSync, readFileSync } from "node:fs";
import { createServer } from "node:http";
import { join } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { launchBrowser } from "../../../shared/design-system/check/browser.mjs";
import {
  checkPage,
  faultLine,
  LIB_URL,
} from "../../../shared/design-system/check/check.mjs";
import { below, killBelow } from "./processes.mjs";

const MIB = 1024 * 1024;

/** Times are in milliseconds, and memory is in bytes. */
export const LIMITS = {
  /** Bytes of the HTML of one page. */
  body: 2 * MIB,
  /** The time to send the HTML. */
  upload: 10_000,
  /** From the end of the upload to the start of the measurement. */
  wait: 10_000,
  /** One of the four states. A page of the kit takes less than 1 second. */
  state: 10_000,
  /** The four states of one page. */
  call: 20_000,
  /** The time in which a browser must start. */
  start: 60_000,
  /** The time in which a browser must end. After it, the gate kills it. */
  close: 5_000,
  /** The memory of the browser, without the part that its processes share. */
  memory: 768 * MIB,
  /** More for the shared part, on a system that does not tell its size. */
  shared: 768 * MIB,
  /** The memory that one page can add to this process. */
  own: 256 * MIB,
  /** The time between two looks at the memory. */
  every: 250,
  /** Calls that can wait while one runs. */
  waiting: 4,
  /** Pages for one browser, so that its memory cannot grow without an end. */
  pages: 50,
  /** Pictures for each state: the largest number, and the default. */
  screens: 12,
  defaultScreens: 6,
};

/** The stylesheets whose font families must load on a page that links them. */
const SHEETS = ["kit.css", "house-3.css"];

/** Reads the policy, the library folder and the font families of an image. */
export function readFiles(folder) {
  const libDir = join(folder, "lib");
  const sheets = SHEETS.filter((name) => existsSync(join(libDir, name))).map(
    (name) => {
      const faces = readFileSync(join(libDir, name), "utf8").matchAll(
        /@font-face\s*\{[^}]*?font-family:\s*"([^"]+)"/g,
      );
      const fonts = [...new Set(Array.from(faces, (match) => match[1]))];
      if (!fonts.length) throw new Error(`${name} has no font family`);
      const url = RegExp.escape(LIB_URL + name);
      return { link: new RegExp(`href\\s*=\\s*["']?${url}`, "i"), fonts };
    },
  );
  const policy = readFileSync(join(folder, "policy.txt"), "utf8");
  return { policy, libDir, sheets };
}

/** Seconds. A caller that got a 503 can try again after this time. */
const RETRY = { "retry-after": "5" };

/** The class of an error. A page can choose the name and the message. */
const kindOf = (error) => error?.constructor?.name ?? typeof error;

/**
 * Handles the errors that nothing else catches. The log gets the class only,
 * because the message can hold words of a page.
 */
export function guard(renew) {
  const line = (event, error) =>
    console.error(JSON.stringify({ event, error: kindOf(error) }));
  process.on("unhandledRejection", (error) => {
    line("unhandledRejection", error);
    renew();
  });
  process.on("uncaughtException", (error) => {
    line("uncaughtException", error);
    process.exit(1);
  });
}

/** An answer that is no report. */
class Refusal extends Error {
  constructor(status, message, headers = {}) {
    super(message);
    Object.assign(this, { status, headers });
  }
}

// Nobody reads this answer. The status is for the log.
const gone = () => new Refusal(499, "the client is gone");

/**
 * The body, or null when it is too large. The rest of a large body is read
 * and dropped, because a client that still writes does not read the answer.
 */
function readBody(request, limit) {
  return new Promise((resolve, reject) => {
    let size = 0;
    const parts = [];
    request.on("data", (part) => {
      size += part.length;
      if (size <= limit) return void parts.push(part);
      parts.length = 0;
      resolve(null);
    });
    request.on("end", () => resolve(Buffer.concat(parts)));
    request.on("error", () => reject(gone()));
  });
}

function reply(response, status, body, headers = {}) {
  const text = `${JSON.stringify(body)}\n`;
  response.writeHead(status, {
    "content-type": "application/json",
    "content-length": Buffer.byteLength(text),
    ...headers,
  });
  response.end(text);
}

/**
 * Makes the server and starts its browser. The caller calls `server.listen`.
 * The options after `sheets` are for the tests.
 */
export function createGate({
  policy,
  libDir,
  sheets,
  limits = {},
  launch = launchBrowser,
  proc = "/proc",
  log = console.log,
  fatal = (message) => {
    console.error(message);
    process.exit(1);
  },
}) {
  const max = { ...LIMITS, ...limits };
  let browser = null;
  let stale = false; // the next page needs a new browser
  let pages = 0;
  let places = 0; // calls that run or wait
  let closed = false;

  // One job at a time, in the order of the calls.
  let last = Promise.resolve();
  const inTurn = (job) => {
    const done = last.then(job);
    last = done.catch(() => {});
    return done;
  };

  /** True when the browser has more memory than its limit. */
  let watched = true;
  function full() {
    if (!watched) return false;
    try {
      const all = below(proc);
      const sum = (key) => all.reduce((total, one) => total + one[key], 0);
      const shared = sum("shared");
      // gVisor gives 0 for the shared part. Then each process counts it.
      const most = max.memory + (shared ? 0 : max.shared);
      return sum("resident") - shared > most;
    } catch {
      watched = false;
      log(JSON.stringify({ event: "no memory watch" }));
      return false;
    }
  }

  /** Ends a browser. One that does not close in time is killed. */
  async function end(old) {
    const ended = old.close().catch(() => {});
    const late = await Promise.race([
      ended,
      sleep(max.close, true, { ref: false }),
    ]);
    if (late) killBelow(proc);
  }

  /** A browser, or an error when it does not start in time. */
  async function begin() {
    let timer;
    const late = new Promise((_, reject) => {
      timer = setTimeout(
        () => reject(new Error(`no start in ${max.start / 1000} s`)),
        max.start,
      );
    });
    try {
      return await Promise.race([launch(), late]);
    } finally {
      clearTimeout(timer);
    }
  }

  /** Runs in turn: gives the browser, or a new one when that is necessary. */
  async function ready() {
    if (browser && !stale) return browser;
    const old = browser;
    browser = null;
    if (old) await end(old);
    if (closed) throw new Error("the gate is closed");
    try {
      browser = await begin();
    } catch (error) {
      const [reason] = String(error.message).split("\n");
      fatal(`the browser did not start: ${reason}`);
      throw error;
    }
    stale = false;
    pages = 0;
    const started = browser;
    started.on("disconnected", () => {
      if (browser === started) replace();
    });
    return browser;
  }
  function replace() {
    stale = true;
    if (!closed) inTurn(ready).catch(() => {});
  }

  /**
   * The value and the limit of the fault of a stopped page. `passed` is the
   * limit for which the gate stopped it, or undefined when it did not.
   */
  function reason(check, passed, error) {
    switch (check) {
      case "time-limit":
        return passed
          ? ["not finished", `${max.call / 1000} s for the page`]
          : ["not finished", `${max.state / 1000} s for one state`];
      case "memory-limit":
        return passed === max.own
          ? ["stopped", `${max.own / MIB} MiB for the texts of the page`]
          : ["stopped", `${max.memory / MIB} MiB`];
      case "navigation":
        return ["the page left its address or loaded again", "one load"];
      case "crash":
        return ["the page ended", "no crash"];
      default:
        return [String(error.name).slice(0, 100), "a measurement"];
    }
  }

  /** Runs in turn: the report of one page. */
  async function measure(current, html, screens) {
    let ended;
    let passed;
    /** Makes `checkPage` reject. A close can wait for the page, a kill not. */
    const stop = (why, limit) => {
      if (ended) return;
      ended = why;
      passed = limit;
      stale = true;
      if (!killBelow(proc)) current.close().catch(() => {});
    };
    const timer = setTimeout(() => stop("time-limit", max.call), max.call);
    const before = process.memoryUsage.rss();
    const watch = setInterval(() => {
      const grown = process.memoryUsage.rss() - before;
      if (grown > max.own) stop("memory-limit", max.own);
      else if (full()) stop("memory-limit", max.memory);
    }, max.every);
    try {
      const report = await checkPage(html, {
        policy,
        libDir,
        fonts: sheets
          .filter(({ link }) => link.test(html))
          .flatMap(({ fonts }) => fonts),
        screens,
        timeout: max.state,
        browser: current,
      });
      // A page of this size leaves much memory in the browser.
      if (report.faults.some(({ check }) => check === "page-height"))
        stale = true;
      return report;
    } catch (error) {
      stale = true;
      const { state, result } = error;
      // Without a state, no page is the reason.
      if (!state) throw error;
      const check =
        ended ??
        error.check ??
        (current.isConnected() ? "not-measured" : "crash");
      const [value, limit] = reason(check, passed, error);
      result.faults.push({
        check,
        state,
        element: "html",
        value,
        limit,
        count: 1,
      });
      return { ...result, stopped: check };
    } finally {
      clearTimeout(timer);
      clearInterval(watch);
      pages += 1;
      if (stale || pages >= max.pages) replace();
    }
  }

  /** The report of one page, or a 503 when its turn does not come in time. */
  function queued(request, html, screens) {
    return new Promise((resolve, reject) => {
      let waits = true;
      const timer = setTimeout(() => {
        waits = false;
        reject(new Refusal(503, "the call waited too long", RETRY));
      }, max.wait);
      inTurn(async () => {
        // A call that waits no more leaves the browser to the next one.
        const current = waits && (await ready());
        if (!waits) return null;
        clearTimeout(timer);
        if (request.socket.destroyed) throw gone();
        return measure(current, html, screens);
      }).then(resolve, reject);
    });
  }

  /** Answers `POST /check`, and adds to `line` what the log can say. */
  async function check(request, query, line) {
    if (request.method !== "POST")
      throw new Refusal(405, "use POST", { allow: "POST" });
    if (!/^text\/html\s*(;|$)/i.test(request.headers["content-type"] ?? ""))
      throw new Refusal(415, "the body must be text/html");
    const asked = query.get("screens") ?? String(max.defaultScreens);
    if (!/^\d{1,2}$/.test(asked) || Number(asked) > max.screens)
      throw new Refusal(400, `screens must be 0 to ${max.screens}`);
    if (places > max.waiting)
      throw new Refusal(503, "too many calls wait", RETRY);
    places += 1;
    try {
      const body = await readBody(request, max.body);
      if (!body) throw new Refusal(413, `the limit is ${max.body} bytes`);
      line.bytes = body.length;
      const { faults, screens, stopped } = await queued(
        request,
        body.toString("utf8"),
        Number(asked),
      );
      line.faults = faults.length;
      line.result = stopped ?? "checked";
      return {
        faults,
        lines: faults.map(faultLine),
        screens: screens.map(({ png, ...rest }) => ({
          ...rest,
          png: png.toString("base64"),
        })),
      };
    } finally {
      places -= 1;
    }
  }

  async function handle(request, response) {
    const url = URL.parse(request.url, "http://gate");
    if (url?.pathname === "/healthz") {
      const up = browser !== null && !stale;
      return reply(response, up ? 200 : 503, { ready: up });
    }
    const start = performance.now();
    const line = {};
    try {
      if (url?.pathname !== "/check") throw new Refusal(404, "no such path");
      reply(response, 200, await check(request, url.searchParams, line));
    } catch (error) {
      const { status = 500, headers } = error instanceof Refusal ? error : {};
      // The message of another error can hold words of the page.
      const message =
        status === 500
          ? `the page was not measured: ${kindOf(error)}`
          : error.message;
      line.result = status;
      if (status === 500) line.error = kindOf(error);
      reply(response, status, { error: message }, headers);
    }
    line.ms = Math.round(performance.now() - start);
    log(JSON.stringify(line));
  }

  const server = createServer(
    {
      requestTimeout: max.upload,
      headersTimeout: max.upload,
      connectionsCheckingInterval: 1_000,
    },
    handle,
  );
  full(); // says at the start when there is no watch
  inTurn(ready).catch(() => {});
  return {
    server,
    /** Gives the next page a new browser. */
    renew: replace,
    /** Ends the server and its browser. */
    async close() {
      closed = true;
      server.closeAllConnections();
      server.close();
      await last;
      if (browser) await end(browser);
    },
  };
}
