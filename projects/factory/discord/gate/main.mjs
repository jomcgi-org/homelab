import { mkdirSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { createGate } from "./gate.mjs";

// The browser unpacks into this folder and does not look at a file that is
// there already. An earlier start can leave a part of one.
const temporary = join(tmpdir(), "render-gate");
rmSync(temporary, { recursive: true, force: true });
mkdirSync(temporary, { recursive: true });
process.env.TMPDIR = temporary;

const gate = createGate({ folder: import.meta.dirname, temporary });
// The tests of the program give another port.
gate.server.listen(Number(process.env.PORT ?? 8080));
for (const signal of ["SIGINT", "SIGTERM"])
  process.once(signal, () => gate.close().then(() => process.exit(0)));
