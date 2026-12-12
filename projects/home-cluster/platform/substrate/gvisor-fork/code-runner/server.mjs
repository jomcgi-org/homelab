import { Worker } from "node:worker_threads";
import http from "node:http";

// Default to 55 s so the child returns a clean error before atenet-router's
// 60 s request timeout turns it into a 504.
async function runWithOperations(data, timeout = 55000) {
  return new Promise((resolve, reject) => {
    const worker = new Worker(new URL("./worker.mjs", import.meta.url), {
      workerData: data,
    });
    const timer = setTimeout(
      () => finish(new Error("wall time limit exceeded")),
      timeout,
    );
    function finish(error, output) {
      clearTimeout(timer);
      worker.removeAllListeners();
      worker.terminate();
      if (error) reject(error);
      else resolve(output);
    }
    worker.once("error", finish);
    worker.once("message", (msg) =>
      finish("error" in msg ? new Error(msg.error) : null, msg),
    );
    worker.once("exit", () => finish(new Error("script worker exited")));
  });
}

export async function run(data, timeout) {
  return (await runWithOperations(data, timeout)).output;
}

export function createServer() {
  let claimed = false;
  const server = http.createServer(async (req, res) => {
    if (req.method === "GET" && req.url === "/healthz") return res.end("ok");
    if (
      req.method !== "POST" ||
      !["/run", "/scan"].includes(req.url) ||
      claimed
    ) {
      res.writeHead(404).end();
      return;
    }
    claimed = true;
    res.setHeader("Connection", "close");
    server.close();
    try {
      const chunks = [];
      let size = 0;
      for await (const chunk of req) {
        size += chunk.length;
        if (size > 1024 * 1024) throw new Error("request too large");
        chunks.push(chunk);
      }
      const { output, operations } = await runWithOperations(
        JSON.parse(Buffer.concat(chunks)),
      );
      if (req.url === "/run")
        res.setHeader("X-Factory-Operations", operations.join(","));
      res.end(req.url === "/scan" ? JSON.stringify({ output }) : output);
    } catch (error) {
      if (req.url === "/scan")
        res.end(JSON.stringify({ error: error.message }));
      else res.writeHead(400).end(error.message);
    }
  });
  return server;
}

if (import.meta.main) createServer().listen(80);
