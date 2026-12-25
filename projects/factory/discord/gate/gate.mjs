// HTTP in front of the page check library. README.md has the contract. Each
// page is measured in a child, and this process loads no file of the library.
import { readdirSync, rmSync } from "node:fs";
import { createServer } from "node:http";
import { join } from "node:path";
import { faultLine, stopOf } from "./answer.mjs";
import { startChild } from "./child.mjs";

const MIB = 1024 * 1024;
const inMib = (bytes) => Math.ceil(bytes / MIB);

/** Times are in milliseconds, and memory is in bytes. */
export const LIMITS = {
  /** Bytes of the HTML of one page. */
  body: 2 * MIB,
  /** The time to send the HTML. */
  upload: 10_000,
  /** The time between two looks for an upload that is too slow. */
  uploads: 1_000,
  /** From the end of the upload to the start of the child. */
  wait: 10_000,
  /** One of the four states. A page of the kit takes less than 1 second. */
  state: 10_000,
  /** One child, with the start of its browser. */
  call: 20_000,
  /** The first child of the start check, which also unpacks the browser. */
  start: 60_000,
  /** From the end of a check to the end of each process of its child. */
  close: 3_000,
  /**
   * The child and each process below it, without the part that they can share.
   * A page of the kit has 250 to 370 MiB, and one of 29,000 px has 470 MiB.
   */
  memory: 768 * MIB,
  /**
   * More, on a system that does not tell what the processes share. The measure
   * there is the growth of the whole system, which has the shared part.
   */
  shared: 768 * MIB,
  /** The time between two looks at the memory. */
  every: 250,
  /** The answer of a child: its pictures, its faults and a margin. */
  answer: 24 * MIB,
  /** Characters of one picture in base64. One of the kit has 0.3 MiB. */
  png: 4 * MIB,
  /** The same for all pictures of one answer. A page of the kit has 3 MiB. */
  pictures: 16 * MIB,
  /** Calls that can wait while one runs. */
  waiting: 4,
  /** Pictures for each state: the largest number, and the default. */
  screens: 12,
  defaultScreens: 6,
};

/**
 * The page of the start check. It needs the browser, the policy, the library
 * folder and each font of the kit.
 */
export const FIRST_PAGE = `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Start</title><link rel="stylesheet" href="https://artifact.jomcgi.dev/_lib/kit.css"></head><body><p>Ready</p></body></html>`;

/** An answer that is no report. */
class Refusal extends Error {
  constructor(status, message, headers = {}) {
    super(message);
    Object.assign(this, { status, headers });
  }
}

/** Seconds. A caller that got a 503 can try again after this time. */
const RETRY = { "retry-after": "5" };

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
 * Makes the server and begins its start check. The caller calls
 * `server.listen`. `folder` holds the files of the image. `temporary` is the
 * folder of the browser, which has no other user. The options after it are for
 * the tests.
 */
export function createGate({
  folder,
  temporary,
  limits = {},
  command = [process.execPath, join(import.meta.dirname, "worker.mjs")],
  proc = "/proc",
  spawn,
  log = console.log,
  fatal = (message) => {
    console.error(message);
    process.exit(1);
  },
}) {
  const max = { ...LIMITS, ...limits };
  let ready = false;
  let closed = false;
  let places = 0; // calls that run or wait
  let running = null;
  let kept = null; // what the first child leaves in the temporary folder

  // One job at a time, in the order of the calls.
  let last = Promise.resolve();
  const inTurn = (job) => {
    const done = last.then(job);
    last = done.catch(() => {});
    return done;
  };

  let told = false;
  function unwatched(numbers) {
    if (!told) log(JSON.stringify({ event: "no memory watch", ...numbers }));
    told = true;
  }

  /** Removes the files of a browser that was killed. */
  function sweep() {
    if (!temporary) return;
    const names = readdirSync(temporary);
    kept ??= new Set(names);
    for (const name of names)
      if (!kept.has(name))
        rmSync(join(temporary, name), { recursive: true, force: true });
  }

  /** Runs in turn: the result of one child. */
  async function measure(html, screens, call, judge) {
    if (closed) throw new Refusal(503, "the service stops", RETRY);
    const request = {
      folder,
      html,
      screens,
      png: max.png,
      pictures: max.pictures,
      timeout: max.state,
    };
    running = startChild(request, {
      command,
      limits: max,
      call,
      proc,
      spawn,
      unwatched,
      judge,
    });
    try {
      const result = await running.done;
      if (result.left) fatal("a process of a check did not end");
      sweep();
      return result;
    } finally {
      running = null;
    }
  }

  let judge = true; // the watch can end a child

  /**
   * One run of the start check. It gives null when the run passed, or the
   * reason why it did not.
   */
  async function startRun(run) {
    const start = performance.now();
    // The first child unpacks the browser, so its memory is not that of a check.
    const { report, code, stderr, memory } = await measure(
      FIRST_PAGE,
      1,
      run === 1 ? max.start : max.call,
      run > 1,
    );
    const { measure: name, used, limit, resident, count } = memory;
    const line = {
      run,
      ms: Math.round(performance.now() - start),
      measure: name,
      memory: inMib(used),
      resident: inMib(resident),
      processes: count,
    };
    log(JSON.stringify(line));
    const { faults, screens } = report;
    if (!faults.length && screens.length) return null;
    if (run > 1 && faults.length === 1 && stopOf(report) === "memory-limit") {
      // The page is the gate's own, so the measure is wrong here and not the
      // page. An exit would only repeat this at each start. The memory limit of
      // the pod stays.
      judge = false;
      unwatched({ memory: inMib(used), limit: inMib(limit) });
      return null;
    }
    const lines = faults.map(faultLine).join(", ");
    return `${lines} (exit code ${code}, ${stderr} bytes on stderr)`;
  }

  /** Proves that a browser starts here, and unpacks it for the next checks. */
  async function first() {
    for (const run of [1, 2]) {
      const why = await startRun(run).catch((error) => error.message);
      if (closed) return;
      if (why !== null)
        return fatal(`the first check failed in run ${run}: ${why}`);
    }
    ready = true;
  }

  /** The result of one page, or a 503 when its turn does not come in time. */
  function queued(request, html, screens) {
    return new Promise((resolve, reject) => {
      let waits = true;
      const timer = setTimeout(() => {
        waits = false;
        reject(new Refusal(503, "the call waited too long", RETRY));
      }, max.wait);
      inTurn(() => {
        clearTimeout(timer);
        if (!waits) return null;
        if (request.socket.destroyed) throw gone();
        return measure(html, screens, max.call, judge);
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
      const { report, stderr, memory } = await queued(
        request,
        body.toString("utf8"),
        Number(asked),
      );
      line.faults = report.faults.length;
      line.result = stopOf(report) ?? "checked";
      line.stderr = stderr;
      line.memory = inMib(memory.used);
      return { ...report, lines: report.faults.map(faultLine) };
    } finally {
      places -= 1;
    }
  }

  async function handle(request, response) {
    const url = URL.parse(request.url, "http://gate");
    if (url?.pathname === "/healthz")
      return reply(response, ready ? 200 : 503, { ready });
    const start = performance.now();
    const line = {};
    try {
      if (url?.pathname !== "/check") throw new Refusal(404, "no such path");
      reply(response, 200, await check(request, url.searchParams, line));
    } catch (error) {
      const { status = 500, headers } = error instanceof Refusal ? error : {};
      line.result = status;
      // No child started. The code of the system has no word of a page.
      if (status === 500) line.error = error.code ?? error.name;
      const message =
        status === 500 ? "the page was not measured" : error.message;
      reply(response, status, { error: message }, headers);
    }
    line.ms = Math.round(performance.now() - start);
    log(JSON.stringify(line));
  }

  const server = createServer(
    {
      requestTimeout: max.upload,
      headersTimeout: max.upload,
      connectionsCheckingInterval: max.uploads,
    },
    handle,
  );
  inTurn(first);
  return {
    server,
    /** Takes no new call, and ends the child that runs. */
    async close() {
      closed = true;
      server.closeAllConnections();
      server.close();
      running?.end();
      await last;
    },
  };
}
