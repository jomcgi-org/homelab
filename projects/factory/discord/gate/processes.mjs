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
    const fields = stat.slice(stat.lastIndexOf(")") + 2).split(" ");
    const [state, parent, group] = fields;
    // A process that ended keeps its line until its parent reads its code.
    if (state === "Z" || state === "X") return null;
    return {
      pid: Number(name),
      parent: Number(parent),
      group: Number(group),
      // With its start time, a number is one process and no later one.
      start: fields[19],
    };
  } catch {
    return null; // It ended after the list was read.
  }
}

/**
 * The live processes of the child `leader`: its group, each process of
 * `known`, and each process below one of them. It adds each to `known`, a map
 * from the number to the start time, so a later call finds a process that left
 * the group and lost its parent. It throws when it cannot read `proc`.
 */
export function members(leader, proc = "/proc", known = new Map()) {
  const all = readdirSync(proc)
    .filter((name) => /^\d+$/.test(name))
    .map((name) => read(proc, name))
    .filter(Boolean);
  const same = ({ pid, start }) => known.get(pid) === start;
  const found = new Set(
    all.filter(
      (one) =>
        one.group === leader ||
        same(one) ||
        (one.pid === leader && !known.has(leader)),
    ),
  );
  // The loop also reads the items that it adds.
  for (const { pid } of found)
    for (const one of all) if (one.parent === pid) found.add(one);
  for (const { pid, start } of found) known.set(pid, start);
  return [...found].map(({ pid }) => pid);
}

/**
 * The memory of these processes in bytes: the sum of what is resident, and the
 * part of it that a process can share. gVisor gives 0 for that part, and its
 * resident part is the size of the mapped ranges and not the memory in use.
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
  return { resident, shared };
}

/**
 * The memory that the whole system uses, in bytes. Under gVisor the system is
 * the sandbox of this pod. On Linux it is the node. It throws when `proc` does
 * not tell the number.
 */
export function systemMemory(proc = "/proc") {
  // One read has both fields, because gVisor can raise the total.
  const text = readFileSync(`${proc}/meminfo`, "latin1");
  const [total, free] = ["MemTotal", "MemFree"].map((name) =>
    Number(new RegExp(`^${name}: *(\\d+) kB$`, "m").exec(text)?.[1]),
  );
  const used = (total - free) * 1024;
  if (!Number.isFinite(used)) throw new Error("meminfo has no such number");
  return used;
}

/** Kills a process, or a group. It gives false when there is none. */
function kill(pid) {
  try {
    return process.kill(pid, "SIGKILL");
  } catch {
    return false;
  }
}

/**
 * Ends the processes that `members` finds, and looks until none is left. It
 * gives false when one is left at the deadline. When it cannot read `proc`, it
 * ends the group only.
 */
export async function endAll(leader, known, deadline, proc) {
  for (;;) {
    let left = null;
    try {
      left = members(leader, proc, known);
    } catch {
      // The signal says if the group has a process.
    }
    if (left && !left.length) return true;
    const group = kill(-leader);
    if (!left && !group) return true;
    left?.forEach(kill);
    if (performance.now() >= deadline) return false;
    await sleep(20);
  }
}
