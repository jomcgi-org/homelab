// The processes of the browser, read from /proc.
import { readdirSync, readFileSync } from "node:fs";

// Node cannot ask for the page size. The image is for x86_64, which has this.
const PAGE = 4096;

/** Each process below this one: its number and its memory in bytes. */
export function below(proc = "/proc") {
  const all = [];
  for (const name of readdirSync(proc)) {
    if (!/^\d+$/.test(name)) continue;
    try {
      // The name of the program is in brackets, and can have spaces.
      const stat = readFileSync(`${proc}/${name}/stat`, "latin1");
      const parent = Number(
        stat.slice(stat.lastIndexOf(")") + 2).split(" ")[1],
      );
      const statm = readFileSync(`${proc}/${name}/statm`, "latin1").split(" ");
      const [, resident, shared] = statm.map((pages) => Number(pages) * PAGE);
      all.push({ pid: Number(name), parent, resident, shared });
    } catch {
      // The process ended after the list was read.
    }
  }
  const found = all.filter(({ parent }) => parent === process.pid);
  // The loop also reads the items that it adds.
  for (const { pid } of found)
    found.push(...all.filter(({ parent }) => parent === pid));
  return found;
}

/** Ends each process below this one. It gives false when it cannot see them. */
export function killBelow(proc) {
  let found;
  try {
    found = below(proc);
  } catch {
    return false;
  }
  for (const { pid } of found) {
    try {
      process.kill(pid, "SIGKILL");
    } catch {
      // It ended before the signal.
    }
  }
  return found.length > 0;
}
