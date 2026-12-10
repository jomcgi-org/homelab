import { run } from "./server.mjs";

const chunks = [];
for await (const chunk of process.stdin) chunks.push(chunk);
process.stdout.write(await run(JSON.parse(Buffer.concat(chunks))));
