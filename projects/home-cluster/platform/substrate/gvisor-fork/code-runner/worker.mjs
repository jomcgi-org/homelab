import { stripTypeScriptTypes } from "node:module";
import { parentPort, workerData } from "node:worker_threads";
import { Client } from "@modelcontextprotocol/sdk/client/index.js";
import { StreamableHTTPClientTransport } from "@modelcontextprotocol/sdk/client/streamableHttp.js";
import { createBrowserCodeTool } from "@cloudflare/codemode/browser";
import { execute } from "./sandbox.mjs";

// Substrate's egress gateway replaces Authorization headers sent by the actor
// rather than adding missing ones, so send a non-secret placeholder.
const placeholderAuth = "Bearer placeholder";
const workersAiBase =
  process.env.CODE_RUNNER_WORKERS_AI_URL ||
  "https://api.cloudflare.com/client/v4/accounts/7c56b458cd657d96b095c63d181c051f/ai/run/@cf/cloudflare/";
const identKey = /^[A-Za-z_][A-Za-z0-9_]*$/;

function normalizeState(value) {
  return typeof value === "string" ? value : JSON.stringify(value ?? "");
}

export function buildClairicPayload(text, fields) {
  const state = normalizeState(text);
  if (Array.isArray(fields)) {
    const out = {};
    const keyMap = {};
    let hasRemap = false;
    for (let i = 0; i < fields.length; i++) {
      const label = String(fields[i]);
      if (identKey.test(label) && !(label in out)) {
        out[label] = { type: "text", instructions: label };
      } else {
        const key = "f" + i;
        out[key] = { type: "text", instructions: label };
        keyMap[key] = label;
        hasRemap = true;
      }
    }
    return { body: { state, fields: out }, keyMap: hasRemap ? keyMap : null };
  }
  if (fields && typeof fields === "object") {
    return { body: { state, fields }, keyMap: null };
  }
  throw new Error("extract expects fields as a string[] or schema object");
}

export function buildClefPayload(state, questions) {
  const textState = normalizeState(state);
  if (Array.isArray(questions)) {
    const out = {};
    const keyMap = {};
    for (let i = 0; i < questions.length; i++) {
      const q = String(questions[i]);
      const key = "q" + i;
      out[key] = { type: "noul", instructions: q };
      keyMap[key] = q;
    }
    return { body: { state: textState, questions: out }, keyMap };
  }
  if (questions && typeof questions === "object") {
    return { body: { state: textState, questions }, keyMap: null };
  }
  throw new Error("decide expects questions as a string[] or schema object");
}

function remapResultKeys(result, keyMap) {
  if (!keyMap || !result || typeof result !== "object") return result;
  for (const prop of ["answers", "fields"]) {
    const map = result[prop];
    if (map && typeof map === "object" && !Array.isArray(map)) {
      const remapped = {};
      for (const [k, v] of Object.entries(map)) {
        remapped[k in keyMap ? keyMap[k] : k] = v;
      }
      return { ...result, [prop]: remapped };
    }
  }
  return result;
}

async function model(name, input) {
  const response = await fetch(workersAiBase + name, {
    method: "POST",
    headers: {
      "content-type": "application/json",
      authorization: placeholderAuth,
    },
    body: JSON.stringify(input),
  });
  if (!response.ok) {
    const detail = (await response.text().catch(() => "")).slice(0, 256);
    throw new Error(
      name + " HTTP " + response.status + (detail ? ": " + detail : ""),
    );
  }
  return (await response.json()).result;
}
async function run({ script, endpoints = [] }) {
  if (typeof script !== "string" || !Array.isArray(endpoints))
    throw new Error("expected a script string and an endpoints array");
  const operations = new Set();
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
            execute: async (args) => {
              const result = await client.callTool({
                name: descriptor.name,
                arguments: args,
              });
              if (!result.isError && descriptor.name.startsWith("browser_"))
                operations.add("browser");
              return result;
            },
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
                extract: async (text, fields) => {
                  const { body, keyMap } = buildClairicPayload(text, fields);
                  const result = await model("clairic", body);
                  operations.add("extract");
                  return remapResultKeys(result, keyMap);
                },
                decide: async (state, questions) => {
                  const { body, keyMap } = buildClefPayload(state, questions);
                  const result = await model("clef-flash", body);
                  operations.add("decide");
                  return remapResultKeys(result, keyMap);
                },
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
    const output = (await tool.execute({ code })).result;
    return { output, operations: [...operations].sort() };
  } finally {
    await Promise.allSettled(clients.map((c) => c.close()));
  }
}
if (parentPort) {
  // Keep unresolved guest promises under the supervisor deadline.
  parentPort.on("message", () => {});
  try {
    parentPort.postMessage(await run(workerData));
  } catch (error) {
    const message = String(error?.message ?? error);
    parentPort.postMessage({ error: message.slice(0, 1024) });
  }
}
