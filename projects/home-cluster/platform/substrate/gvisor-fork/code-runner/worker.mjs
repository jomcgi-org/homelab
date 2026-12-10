import { stripTypeScriptTypes } from "node:module";
import { parentPort, workerData } from "node:worker_threads";
import { Client } from "@modelcontextprotocol/sdk/client/index.js";
import { StreamableHTTPClientTransport } from "@modelcontextprotocol/sdk/client/streamableHttp.js";
import { createBrowserCodeTool } from "@cloudflare/codemode/browser";
import { execute } from "./sandbox.mjs";

// Substrate's egress gateway replaces Authorization headers sent by the actor
// rather than adding missing ones, so send a non-secret placeholder.
const placeholderAuth = "Bearer placeholder";

async function model(name, input) {
  const response = await fetch(
    "https://api.cloudflare.com/client/v4/accounts/7c56b458cd657d96b095c63d181c051f/ai/run/@cf/cloudflare/" +
      name,
    {
      method: "POST",
      headers: {
        "content-type": "application/json",
        authorization: placeholderAuth,
      },
      body: JSON.stringify(input),
    },
  );
  if (!response.ok) throw new Error(name + " HTTP " + response.status);
  return (await response.json()).result;
}
async function run({ script, endpoints = [] }) {
  if (typeof script !== "string" || !Array.isArray(endpoints))
    throw new Error("expected a script string and an endpoints array");
  const tools = [];
  const clients = [];
  try {
    for (const endpoint of endpoints) {
      const { url, tools_allowlist: allowed } =
        typeof endpoint === "string" ? { url: endpoint } : endpoint;
      const client = new Client({ name: "fork-code-runner", version: "1" });
      await client.connect(
        new StreamableHTTPClientTransport(new URL(url), {
          requestInit: { headers: { authorization: placeholderAuth } },
        }),
      );
      clients.push(client);
      let cursor;
      do {
        const page = await client.listTools({ cursor });
        for (const descriptor of page.tools) {
          if (allowed && !allowed.includes(descriptor.name)) continue;
          if (
            descriptor.name in Object.prototype ||
            tools.some((t) => t.name === descriptor.name)
          )
            throw new Error("ambiguous tool name");
          tools.push({
            ...descriptor,
            execute: (args) =>
              client.callTool({ name: descriptor.name, arguments: args }),
          });
        }
        cursor = page.nextCursor;
      } while (cursor);
    }
    const executor = {
      execute(code, providers) {
        return execute(
          code,
          [
            ...providers,
            {
              name: "helpers",
              fns: {
                extract: (text, fields) => model("clairic", { text, fields }),
                decide: (state, questions) =>
                  model("clef-flash", { state, questions }),
              },
            },
          ],
          (error) => parentPort.postMessage({ error }),
        );
      },
    };
    const tool = createBrowserCodeTool({ tools, executor });
    const code = stripTypeScriptTypes(
      "async () => {\nconst {extract, decide} = helpers;\n" + script + "\n}",
      { mode: "transform" },
    )
      .trim()
      .replace(/;$/, "");
    return (await tool.execute({ code })).result;
  } finally {
    await Promise.allSettled(clients.map((c) => c.close()));
  }
}
// Keep unresolved guest promises under the supervisor deadline.
parentPort.on("message", () => {});
try {
  parentPort.postMessage({ output: await run(workerData) });
} catch (error) {
  const message = String(error?.message ?? error);
  parentPort.postMessage({ error: message.slice(0, 1024) });
}
