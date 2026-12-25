// The parent's side of one child. What a child writes is data of a page.
import { spawn as start } from "node:child_process";
import { setTimeout as sleep } from "node:timers/promises";
import { readReport, stateLine, STATES, stopped } from "./answer.mjs";
import { endAll, members, memoryOf, systemMemory } from "./processes.mjs";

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
 * Starts a child for one page. `done` gives its report, its exit code, its
 * count of bytes on stderr and what the watch saw of its memory, after each of
 * its processes ended. `left` is true when one did not end in time. `done`
 * rejects only when no child starts. `end` ends the child. With `judge: false`
 * the watch measures the memory and never ends the child.
 */
export function startChild(
  request,
  { command, limits, call, proc, unwatched, judge = true, spawn = start },
) {
  const [file, ...args] = command;
  let idle = null; // the memory of the system without the child
  try {
    idle = systemMemory(proc);
  } catch {
    // A look says so, if the child needs this number.
  }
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
  // What the looks found: the measure, and the largest values.
  const memory = { measure: "none", used: 0, limit: 0, resident: 0, count: 0 };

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

  /**
   * Chooses the measure at the first look that finds resident memory. The child
   * keeps it, because `system` on Linux is the memory of the node, and a check
   * must never end for that. There a process that just started can have no
   * shared part yet, so the parent, which always has one on Linux, counts too.
   */
  function choose(pids) {
    const { shared } = memoryOf([...pids, process.pid], proc);
    memory.measure = shared ? "processes" : "system";
    memory.limit = limits.memory + (shared ? 0 : limits.shared);
  }

  /** Looks at the memory of the child and of each process below it. */
  function look() {
    let used;
    try {
      const pids = members(child.pid, proc, known);
      const { resident, shared } = memoryOf(pids, proc);
      memory.resident = Math.max(memory.resident, resident);
      memory.count = Math.max(memory.count, pids.length);
      if (memory.measure === "none") {
        if (!resident) return;
        choose(pids);
      }
      if (memory.measure === "processes") used = resident - shared;
      else if (idle === null) return unwatched();
      else used = systemMemory(proc) - idle;
    } catch {
      return unwatched();
    }
    memory.used = Math.max(memory.used, used);
    if (judge && used > memory.limit)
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
    return { code, stderr, memory, left: !gone, report: report() };
  }
  return {
    done: run(),
    end: () => end("crash", "the service stops", "an answer"),
  };
}
