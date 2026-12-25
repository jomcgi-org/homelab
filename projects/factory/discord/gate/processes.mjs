// The processes of one check, read from /proc.
import { readdirSync, readFileSync } from "node:fs";
import { setTimeout as sleep } from "node:timers/promises";

// Node cannot ask for the page size. The image is for x86_64, which has this.
const PAGE = 4096;

/** The fields of `/proc/<pid>/stat` that this file needs, or null. */
function read(proc, name) {
  try {
    // The name of the program is in brackets, and can have spaces.
    const stat = readFileSync(`${proc}/${name}/stat`, "latin1");
    const [state, parent, group] = stat
      .slice(stat.lastIndexOf(")") + 2)
      .split(" ");
    // A process that ended keeps its line until its parent reads its code.
    if (state === "Z" || state === "X") return null;
    return { pid: Number(name), parent: Number(parent), group: Number(group) };
  } catch {
    return null; // It ended after the list was read.
  }
}

/**
 * The live processes of the group `leader`, and each process below one of
 * them. It throws when it cannot read `proc`.
 */
export function members(leader, proc = "/proc") {
  const all = readdirSync(proc)
    .filter((name) => /^\d+$/.test(name))
    .map((name) => read(proc, name))
    .filter(Boolean);
  const found = new Set(
    all.filter(({ pid, group }) => pid === leader || group === leader),
  );
  // The loop also reads the items that it adds.
  for (const { pid } of found)
    for (const one of all) if (one.parent === pid) found.add(one);
  return [...found].map(({ pid }) => pid);
}

/**
 * The memory of these processes in bytes, without the part that a process can
 * share. `whole` is true when the system does not tell that part. Then the sum
 * has it, once for each process.
 */
export function memoryOf(pids, proc = "/proc") {
  let resident = 0;
  let shared = 0;
  for (const pid of pids) {
    try {
      const statm = readFileSync(`${proc}/${pid}/statm`, "latin1").split(" ");
      resident += Number(statm[1]) * PAGE;
      shared += Number(statm[2]) * PAGE;
    } catch {
      // It ended.
    }
  }
  return { bytes: resident - shared, whole: resident > 0 && !shared };
}

function kill(pid) {
  try {
    process.kill(pid, "SIGKILL");
  } catch {
    // It ended before the signal.
  }
}

/**
 * Ends the group of a leader, and looks until no process of it is left. It
 * gives false when one is left after `limit` milliseconds.
 */
export async function endGroup(leader, limit, proc) {
  const end = performance.now() + limit;
  for (;;) {
    let left = [];
    try {
      left = members(leader, proc);
    } catch {
      // Without /proc the signal to the group must do.
    }
    kill(-leader);
    left.forEach(kill);
    if (!left.length) return true;
    if (performance.now() > end) return false;
    await sleep(20);
  }
}
