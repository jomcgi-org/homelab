// HTTP in front of the page check library. README.md has the contract.
import { existsSync, readFileSync } from "node:fs";
import { createServer } from "node:http";
import { join } from "node:path";
import { launchBrowser } from "../../../shared/design-system/check/browser.mjs";
import {
  checkPage,
  faultLine,
  LIB_URL,
} from "../../../shared/design-system/check/check.mjs";

/** Times are in milliseconds. */
export const LIMITS = {
  /** Bytes of the HTML of one page. */
  body: 2 * 1024 * 1024,
  /** The time to send the HTML. */
  upload: 10_000,
  /** One of the four states. A page of the kit takes less than 1 second. */
  state: 10_000,
  /** The four states of one page, without the time that the call waits. */
  call: 30_000,
  /** The time in which a browser must end. */
  close: 5_000,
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

/** An answer that is no report. */
class Refusal extends Error {
  constructor(status, message, headers = {}) {
    super(message);
    Object.assign(this, { status, headers });
  }
}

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
    request.on("error", reject);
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

  /** Ends a browser. The end of the process ends one that does not answer. */
  async function end(old) {
    const timer = setTimeout(() => fatal("the browser did not end"), max.close);
    await old.close().catch(() => {});
    clearTimeout(timer);
  }

  /** Runs in turn: gives the browser, or a new one when that is necessary. */
  async function ready() {
    if (browser && !stale) return browser;
    const old = browser;
    browser = null;
    if (old) await end(old);
    if (closed) throw new Error("the gate is closed");
    try {
      browser = await launch();
    } catch (error) {
      fatal(`the browser did not start: ${error.message}`);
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

  /** Runs in turn: the report of one page. */
  async function measure(html, screens) {
    const current = await ready();
    let late = false;
    const timer = setTimeout(() => {
      // This makes `checkPage` reject.
      late = true;
      stale = true;
      end(current);
    }, max.call);
    try {
      return await checkPage(html, {
        policy,
        libDir,
        fonts: sheets
          .filter(({ link }) => link.test(html))
          .flatMap(({ fonts }) => fonts),
        screens,
        timeout: max.state,
        browser: current,
      });
    } catch (error) {
      stale = true;
      const { state, result } = error;
      if (!state || !(late || error.name === "TimeoutError")) throw error;
      const [limit, what] = late
        ? [max.call, "the page"]
        : [max.state, "one state"];
      result.faults.push({
        check: "time-limit",
        state,
        element: "html",
        value: "not finished",
        limit: `${limit / 1000} s for ${what}`,
        count: 1,
      });
      return { ...result, stopped: true };
    } finally {
      clearTimeout(timer);
      pages += 1;
      if (stale || pages >= max.pages) replace();
    }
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
      throw new Refusal(503, "too many calls wait", {
        "retry-after": String(max.call / 1000),
      });
    places += 1;
    try {
      const body = await readBody(request, max.body);
      if (!body) throw new Refusal(413, `the limit is ${max.body} bytes`);
      line.bytes = body.length;
      const { faults, screens, stopped } = await inTurn(() => {
        if (request.socket.destroyed) throw new Error("the client is gone");
        return measure(body.toString("utf8"), Number(asked));
      });
      line.faults = faults.length;
      line.result = stopped ? "time-limit" : "checked";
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
      // The message of another error can hold words of the page. The caller
      // has the page, so it gets the message. The log does not.
      const message =
        status === 500
          ? `the page was not measured: ${String(error.message).split("\n")[0]}`
          : error.message;
      line.result = status;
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
  inTurn(ready).catch(() => {});
  return {
    server,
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
