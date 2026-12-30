import assert from "node:assert/strict";
import http from "node:http";
import test from "node:test";
import { createServer, run } from "./server.mjs";

test("parallel MCP calls and limits", async (t) => {
  const calls = [];
  const authHeaders = [];
  const server = http.createServer(async (req, res) => {
    if (req.method !== "POST") return res.writeHead(405).end();
    authHeaders.push(req.headers.authorization);
    const chunks = [];
    for await (const chunk of req) chunks.push(chunk);
    const { method, params, id } = JSON.parse(Buffer.concat(chunks));
    function reply(result) {
      res
        .writeHead(200, { "content-type": "application/json" })
        .end(JSON.stringify({ jsonrpc: "2.0", id, result }));
    }
    if (method === "initialize")
      reply({
        protocolVersion: "2025-06-18",
        capabilities: { tools: {} },
        serverInfo: { name: "fixture", version: "1" },
      });
    else if (method === "tools/list")
      reply({
        tools: ["browser_snapshot", "second", "third"].map((name) => ({
          name,
          inputSchema: { type: "object" },
        })),
      });
    else if (method === "tools/call") {
      calls.push(() =>
        reply({ content: [{ type: "text", text: params.name }] }),
      );
      if (calls.length === 2) calls.splice(0).forEach((send) => send());
    } else res.writeHead(202).end();
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  t.after(() => {
    server.closeAllConnections();
    server.close();
  });
  const endpoints = [
    {
      url: "http://127.0.0.1:" + server.address().port,
      tools_allowlist: ["browser_snapshot", "second"],
    },
  ];
  const script =
    'const results: unknown[] = await Promise.all([codemode.browser_snapshot({}),codemode.second({})]); print(results.map(x=>x.content[0].text).join(" ")); return "hidden";';
  const child = createServer();
  await new Promise((resolve) => child.listen(0, "127.0.0.1", resolve));
  t.after(() => child.close());
  const response = await fetch(
    "http://127.0.0.1:" + child.address().port + "/run",
    {
      method: "POST",
      body: JSON.stringify({ endpoints, script }),
    },
  );
  assert.equal(await response.text(), "browser_snapshot second\n");
  assert.equal(response.headers.get("X-Factory-Operations"), "browser");
  assert.equal(
    await run({ endpoints, script: "print(typeof codemode.third);" }),
    "undefined\n",
  );
  assert.ok(authHeaders.length > 0);
  assert.ok(authHeaders.every((h) => h === "Bearer placeholder"));
  await assert.rejects(
    run({
      endpoints,
      script: "for(let i=0;i<101;i++) codemode.browser_snapshot({});",
    }),
    /100 tool call/,
  );
});

test("console methods format arguments like print", async () => {
  const script = `
    for (const log of [print, console.log, console.info, console.warn, console.error, console.debug]) {
      log("raw", 42, true, null, [1, 2], { ok: false });
    }
  `;
  assert.equal(
    await run({ script }),
    'raw 42 true null [1,2] {"ok":false}\n'.repeat(6),
  );
});

for (const method of ["log", "info", "warn", "error", "debug"]) {
  test(`console.${method} shares the UTF-8 budget with print`, async () => {
    const script = `
      print("é".repeat(32767));
      try { console.${method}("x"); } catch {}
    `;
    await assert.rejects(run({ script }), /64 KiB output limit exceeded/);
  });
}

test("formatting survives guest changes to JSON.stringify and String", async () => {
  const script = `
    JSON.stringify = null;
    print({ ok: true });
    globalThis.String = null;
    console.log(42n, undefined);
  `;
  assert.equal(await run({ script }), '{"ok":true}\n42 undefined\n');
});

test("print and console preserve error names and messages", async () => {
  const script = `
    print(new Error("boom"));
    console.error(new TypeError("bad"));
    console.log({ err: new Error("nested") });
    const saved = new Error("saved");
    globalThis.Error = null;
    print(saved, [saved]);
  `;
  assert.equal(
    await run({ script }),
    'Error: boom\nTypeError: bad\n{"err":"Error: nested"}\nError: saved ["Error: saved"]\n',
  );
});

test("throwing error getters leave other output intact", async () => {
  const script = `
    for (const key of ["name", "message"]) {
      const error = new Error("boom");
      Object.defineProperty(error, key, { get() { throw new Error("broken"); } });
      print(error, { error, ok: true });
    }
  `;
  assert.equal(
    await run({ script }),
    '[Unprintable] {"error":"[Unprintable]","ok":true}\n'.repeat(2),
  );
});

test("print handles BigInts, undefined and circular objects", async () => {
  const script = `
    print(42n);
    console.log({ n: 42n });
    print([9007199254740993n]);
    print(undefined);
    const circular = {};
    circular.self = circular;
    console.log(circular);
    circular.toString = null;
    print(circular, "done");
  `;
  assert.equal(
    await run({ script }),
    '42\n{"n":"42"}\n["9007199254740993"]\nundefined\n[object Object]\n[Unprintable] done\n',
  );
});

test("UTF-8 output budget", async () => {
  await assert.rejects(
    run({
      script: 'try { print("é".repeat(32768)); } catch { while (true) {} }',
    }),
    /64 KiB/,
  );
});
test("wall deadline interrupts synchronous scripts", async () => {
  await assert.rejects(
    run({ script: "while(true) {}" }, 1500),
    /wall time limit/,
  );
});

test("a waiting child serves probes and consumes one gate request", async (t) => {
  const child = createServer();
  await new Promise((resolve) => child.listen(0, "127.0.0.1", resolve));
  t.after(() => child.close());
  const url = "http://127.0.0.1:" + child.address().port;
  assert.equal(await (await fetch(url + "/healthz")).text(), "ok");
  const response = await fetch(url + "/scan", {
    method: "POST",
    body: JSON.stringify({ script: 'print("received"); return "hidden"' }),
  });
  assert.deepEqual(await response.json(), { output: "received\n" });
  await assert.rejects(fetch(url + "/run", { method: "POST" }));
});

test("extract and decide normalize shorthand arrays and typed schemas", async (t) => {
  const seen = [];
  const server = http.createServer(async (req, res) => {
    const chunks = [];
    for await (const chunk of req) chunks.push(chunk);
    const body = JSON.parse(Buffer.concat(chunks));
    seen.push({
      path: req.url,
      auth: req.headers.authorization,
      body,
    });
    if (req.url === "/clairic") {
      const fields = {};
      for (const k of Object.keys(body.fields)) {
        fields[k] = { value: "v:" + k, confidence: 0.99 };
      }
      res
        .writeHead(200, { "content-type": "application/json" })
        .end(JSON.stringify({ result: { model: "clairic", fields } }));
      return;
    }
    if (req.url === "/clef-flash") {
      const answers = {};
      for (const k of Object.keys(body.questions)) {
        answers[k] = { type: "noul", noul: 0.95 };
      }
      res
        .writeHead(200, { "content-type": "application/json" })
        .end(JSON.stringify({ result: { model: "clef-flash", answers } }));
      return;
    }
    res.writeHead(404).end();
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  const prevUrl = process.env.CODE_RUNNER_WORKERS_AI_URL;
  process.env.CODE_RUNNER_WORKERS_AI_URL =
    "http://127.0.0.1:" + server.address().port + "/";
  t.after(() => {
    if (prevUrl === undefined) delete process.env.CODE_RUNNER_WORKERS_AI_URL;
    else process.env.CODE_RUNNER_WORKERS_AI_URL = prevUrl;
    server.closeAllConnections();
    server.close();
  });

  const script = `
    const e1 = await extract("Pod api crashed (137)", ["service", "exit code"]);
    const e2 = await extract({ pod: "api" }, { code: { type: "number", instructions: "exit code" } });
    const d1 = await decide({ pod: "api", exit: 137 }, ["Is this OOM?", "Is this DNS?"]);
    const d2 = await decide("OOMKilled", { is_oom: { type: "noul", instructions: "OOM?" } });
    print(JSON.stringify({ e1, e2, d1, d2 }));
  `;
  const child = createServer();
  await new Promise((resolve) => child.listen(0, "127.0.0.1", resolve));
  t.after(() => child.close());
  const response = await fetch(
    "http://127.0.0.1:" + child.address().port + "/run",
    {
      method: "POST",
      body: JSON.stringify({ endpoints: [], script }),
    },
  );
  assert.equal(response.headers.get("X-Factory-Operations"), "decide,extract");
  const out = await response.json();

  assert.equal(seen.length, 4);
  assert.ok(seen.every((s) => s.auth === "Bearer placeholder"));
  assert.deepEqual(seen[0].body, {
    state: "Pod api crashed (137)",
    fields: {
      service: { type: "text", instructions: "service" },
      f1: { type: "text", instructions: "exit code" },
    },
  });
  assert.deepEqual(out.e1.fields, {
    service: { value: "v:service", confidence: 0.99 },
    "exit code": { value: "v:f1", confidence: 0.99 },
  });
  assert.deepEqual(seen[1].body, {
    state: '{"pod":"api"}',
    fields: { code: { type: "number", instructions: "exit code" } },
  });
  assert.deepEqual(seen[2].body, {
    state: '{"pod":"api","exit":137}',
    questions: {
      q0: { type: "noul", instructions: "Is this OOM?" },
      q1: { type: "noul", instructions: "Is this DNS?" },
    },
  });
  assert.deepEqual(out.d1.answers, {
    "Is this OOM?": { type: "noul", noul: 0.95 },
    "Is this DNS?": { type: "noul", noul: 0.95 },
  });
  assert.deepEqual(seen[3].body, {
    state: "OOMKilled",
    questions: { is_oom: { type: "noul", instructions: "OOM?" } },
  });
});
