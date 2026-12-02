import { createServer } from "node:http";
import { publish } from "./server.mjs";
let busy = false;
createServer(async (req, res) => {
  const match = /^\/([1-9][0-9]{0,9})\/([0-9a-f]{40})$/.exec(req.url);
  if (!match || req.method !== "POST") return res.writeHead(404).end();
  if (busy) return res.writeHead(409).end();
  busy = true;
  try {
    await publish(req, match[1], match[2]);
    res.writeHead(204).end();
  } catch {
    res.writeHead(422).end("Upload or verification failed");
  } finally {
    busy = false;
  }
}).listen(8787, "127.0.0.1");
