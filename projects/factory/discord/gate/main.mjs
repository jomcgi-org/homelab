import { createGate, readFiles } from "./gate.mjs";

const { server } = createGate(readFiles(import.meta.dirname));
server.listen(8080);
// Playwright ends its browser at SIGTERM and lets the process run on.
for (const signal of ["SIGINT", "SIGTERM"])
  process.once(signal, () => process.exit(0));
