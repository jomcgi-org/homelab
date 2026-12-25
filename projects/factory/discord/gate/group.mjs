// Runs first in a child: keeps all of its processes in one group, and ends
// them when the parent is gone.
import childProcess from "node:child_process";
import { syncBuiltinESMExports } from "node:module";
import { Worker } from "node:worker_threads";

// The browser tool starts its browser in a group of its own. Then one signal
// does not reach both, and a browser without its child has no known parent.
const { spawn } = childProcess;
childProcess.spawn = (file, args, options) =>
  spawn(file, args, { ...options, detached: false });
syncBuiltinESMExports();

// A thread, because a page can hold the event loop of this process.
new Worker(
  `const { workerData } = require("node:worker_threads");
  setInterval(() => {
    if (process.ppid !== workerData) process.kill(-process.pid, "SIGKILL");
  }, 500);`,
  { eval: true, workerData: Number(process.argv[2]) },
).unref();
