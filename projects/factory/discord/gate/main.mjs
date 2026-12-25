import { mkdirSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { createGate, guard, readFiles } from "./gate.mjs";

// The browser unpacks into this folder and does not look at a file that is
// there already. An earlier start can leave a part of one.
const folder = join(tmpdir(), "render-gate");
rmSync(folder, { recursive: true, force: true });
mkdirSync(folder, { recursive: true });
process.env.TMPDIR = folder;

const { server, renew } = createGate(readFiles(import.meta.dirname));
guard(renew);
server.listen(8080);
// Playwright ends its browser at SIGTERM and lets the process run on.
for (const signal of ["SIGINT", "SIGTERM"])
  process.once(signal, () => process.exit(0));
