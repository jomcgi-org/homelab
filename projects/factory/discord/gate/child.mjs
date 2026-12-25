// The parent's side of one child. What a child writes is data of a page.
import { spawn as start } from "node:child_process";
import { setTimeout as sleep } from "node:timers/promises";
import { readReport, stateLine, STATES, stopped } from "./answer.mjs";
import { endAll, members, memoryOf } from "./processes.mjs";

const MIB = 1024 * 1024;

/**
 * The bytes of a line that has no end yet. They are copied into blocks,
 * because a child can send one byte at a time, and a buffer for each byte
 * takes much more memory than the bytes.
 */
class Line {
  blocks = [];
  used = MIB; // bytes of the last block

  add(chunk, from, to) {
    while (from < to) {
      if (this.used === MIB) {
        this.blocks.push(Buffer.allocUnsafeSlow(MIB));
        this.used = 0;
      }
      const copied = chunk.copy(this.blocks.at(-1), this.used, from, to);
      this.used += copied;
      from += copied;
    }
  }

  take() {
    const size = this.blocks.length * MIB - MIB + this.used;
    const line = Buffer.concat(this.blocks, size);
    this.blocks = [];
    this.used = MIB;
    return line;
  }
}

/** The value of a promise, or undefined at the deadline. */
async function before(deadline, promise) {
  const timer = new AbortController();
  const { signal } = timer;
  const late = sleep(Math.max(0, deadline - performance.now()), undefined, {
    signal,
  });
  try {
    return await Promise.race([promise, late]);
  } finally {
    timer.abort();
  }
}

/**
 * Starts a child for one page. `done` gives its report, its exit code and its
 * count of bytes on stderr, after each of its processes ended. `left` is true
 * when one did not end in time. `done` rejects only when no child starts.
 * `end` ends the child.
 */
export function startChild(
  request,
  { command, limits, call, proc, unwatched, spawn = start },
) {
  const [file, ...args] = command;
  const child = spawn(file, [...args, String(process.pid)], {
    detached: true, // the leader of a group
    stdio: "pipe",
  });
  const exit = new Promise((resolve, reject) => {
    child.once("error", reject);
    child.once("exit", (code) => resolve({ code }));
  });
  exit.catch(() => {}); // `done` has the error
  const streams = [child.stdin, child.stdout, child.stderr];
  if (!streams.every(Boolean)) {
    // Without a free file, Node makes no streams. Its error comes next.
    const none = new Promise((_, reject) => {
      setImmediate(reject, new Error("a child without streams"));
    });
    return { done: Promise.race([exit, none]), end() {} };
  }

  const known = new Map(); // each process that a look found
  const over = Promise.withResolvers();
  const text = new Line();
  let state = STATES[0];
  let states = 0;
  let size = 0;
  let answer = null; // the line of the answer
  let fault = null; // the reason for which the parent ends the child
  let stderr = 0;

  /** The parent needs no more of the child. The first reason stays. */
  const finish = (line, reason) => {
    if (answer || fault) return;
    answer = line;
    fault = reason;
    child.stdout.destroy();
    over.resolve();
  };
  const end = (...reason) => finish(null, reason);

  child.stdout.on("data", (chunk) => {
    size += chunk.length;
    if (size > limits.answer)
      return end(
        "not-measured",
        "the answer is too long",
        `${limits.answer / MIB} MiB`,
      );
    for (let from = 0; !answer && !fault;) {
      const to = chunk.indexOf(10, from);
      if (to < 0) return text.add(chunk, from, chunk.length);
      text.add(chunk, from, to);
      from = to + 1;
      const line = text.take();
      const next = states < STATES.length && stateLine(line);
      if (!next) return finish(line, null);
      state = next;
      states += 1;
    }
  });
  child.stderr.on("data", (chunk) => (stderr += chunk.length));
  // A child that ended does not read its request.
  for (const stream of streams) stream.on("error", () => {});
  child.stdin.end(JSON.stringify(request));

  function report() {
    if (fault) {
      const [check, value, limit] = fault;
      return stopped(check, state, value, limit);
    }
    if (!answer) return stopped("crash", state, "the check ended", "an answer");
    return (
      readReport(answer, request) ??
      stopped("not-measured", state, "the answer has a wrong shape", "a report")
    );
  }

  /** Looks at the memory of the child and of each process below it. */
  function look() {
    let used;
    try {
      used = memoryOf(members(child.pid, proc, known), proc);
    } catch {
      return unwatched();
    }
    if (used.bytes > limits.memory + (used.whole ? limits.shared : 0))
      end("memory-limit", "stopped", `${limits.memory / MIB} MiB`);
  }

  async function run() {
    const closed = new Promise((resolve) => child.once("close", resolve));
    const timer = setTimeout(
      () => end("time-limit", "not finished", `${call / 1000} s for the page`),
      call,
    );
    const watch = setInterval(look, limits.every);
    try {
      await Promise.race([over.promise, exit]);
    } finally {
      clearTimeout(timer);
      clearInterval(watch);
    }
    const deadline = performance.now() + limits.close;
    const gone = await endAll(child.pid, known, deadline, proc);
    const ended = await before(deadline, exit);
    // A child that ended by itself can have its answer still in the stream.
    await before(deadline, closed);
    const code = ended?.code ?? null;
    return { code, stderr, left: !gone, report: report() };
  }
  return {
    done: run(),
    end: () => end("crash", "the service stops", "an answer"),
  };
}
