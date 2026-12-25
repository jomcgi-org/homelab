// The parent's side of one child. What a child writes is data of a page.
import { spawn as start } from "node:child_process";
import { setTimeout as sleep } from "node:timers/promises";
import { readReport, stateLine, STATES, stopped } from "./answer.mjs";
import { endGroup, members, memoryOf } from "./processes.mjs";

const MIB = 1024 * 1024;

/**
 * Starts a child for one page. `done` gives its report, its exit code and its
 * count of bytes on stderr, after each of its processes ended. `left` is true
 * when one did not end. `done` rejects only when no child starts. `end` ends
 * the child.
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
  let state = STATES[0];
  let states = 0;
  let stop = null;
  let size = 0;
  let parts = [];
  let last = null; // the line of the answer
  let extra = false;
  let stderr = 0;

  const kill = () => {
    try {
      process.kill(-child.pid, "SIGKILL");
    } catch {
      // It ended before the signal.
    }
  };
  /** Ends the child for a reason, which is then the answer. */
  const end = (...reason) => {
    if (stop) return;
    stop = reason;
    child.stdout.destroy();
    kill();
  };

  function line(bytes) {
    const next = states < STATES.length && !last && stateLine(bytes);
    if (next) {
      state = next;
      states += 1;
    } else if (last) extra = true;
    else last = bytes;
  }
  child.stdout.on("data", (chunk) => {
    size += chunk.length;
    if (size > limits.answer) {
      parts = [];
      return end(
        "not-measured",
        "the answer is too long",
        `${limits.answer / MIB} MiB`,
      );
    }
    for (let from = 0; ;) {
      const to = chunk.indexOf(10, from);
      if (to < 0) {
        if (from < chunk.length) parts.push(chunk.subarray(from));
        return;
      }
      line(Buffer.concat([...parts, chunk.subarray(from, to)]));
      parts = [];
      from = to + 1;
    }
  });
  child.stderr.on("data", (chunk) => (stderr += chunk.length));
  // A child that ended does not read its request.
  for (const stream of [child.stdin, child.stdout, child.stderr])
    stream.on("error", () => {});
  child.stdin.end(JSON.stringify(request));

  /** The report of a child that ended by itself. */
  function report(code) {
    if (code !== 0 || !last)
      return stopped("crash", state, "the check ended", "an answer");
    const whole = !extra && !parts.length;
    return (
      (whole && readReport(last, request)) ||
      stopped("not-measured", state, "the answer has a wrong shape", "a report")
    );
  }

  /** Looks at the memory of the child and of each process below it. */
  function look() {
    let used;
    try {
      used = memoryOf(members(child.pid, proc), proc);
    } catch {
      return unwatched();
    }
    if (used.bytes > limits.memory + (used.whole ? limits.shared : 0))
      end("memory-limit", "stopped", `${limits.memory / MIB} MiB`);
  }

  async function run() {
    const closed = new Promise((resolve) => child.once("close", resolve));
    const code = await new Promise((resolve, reject) => {
      child.once("error", reject);
      child.once("exit", resolve);
    }).finally(() => {
      clearTimeout(timer);
      clearInterval(watch);
    });
    const left = !(await endGroup(child.pid, limits.close, proc));
    // No process holds the streams now, so this reads only the rest of them.
    await Promise.race([closed, sleep(limits.close, null, { ref: false })]);
    if (!stop) return { code, stderr, left, report: report(code) };
    const [check, value, limit] = stop;
    return { code, stderr, left, report: stopped(check, state, value, limit) };
  }
  const timer = setTimeout(
    () => end("time-limit", "not finished", `${call / 1000} s for the page`),
    call,
  );
  const watch = setInterval(look, limits.every);
  return { done: run(), end: kill };
}
