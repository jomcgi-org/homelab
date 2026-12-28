import assert from "node:assert/strict";
import test from "node:test";

import { mermaidBlocks, parseError } from "./mermaid_lib.mjs";

test("accepts valid sequence and flowchart diagrams", async () => {
  assert.equal(
    await parseError("sequenceDiagram\n  A->>B: ok, then done"),
    null,
  );
  assert.equal(await parseError('flowchart LR\n  A["x; y"] --> B'), null);
});

test("rejects a semicolon in a sequence message", async () => {
  const error = await parseError("sequenceDiagram\n  A->>A: verify; record");
  assert.match(error, /^Error at line 2, column 24: Expected an arrow/);
});

test("rejects quoted text inside an unquoted node label", async () => {
  const error = await parseError('flowchart LR\n  P{"a" / "b"} --> Q');
  assert.match(error, /^Error at line 2, column 11: Expected label text/);
});

test("finds indented, quoted and unclosed mermaid fences", () => {
  const markdown = [
    "  ```mermaid",
    "  graph LR",
    "  ```",
    "> ~~~mermaid",
    "> graph TD",
    "> ~~~",
    "```mermaid",
    "graph RL",
  ].join("\n");
  assert.deepEqual(mermaidBlocks(markdown), [
    { line: 1, source: "graph LR" },
    { line: 4, source: "graph TD" },
    { line: 7, source: "graph RL" },
  ]);
});

test("is not misled by backticks that open no fence", () => {
  const markdown = "```code``` is inline.\n\n- ```mermaid\n  graph LR\n  ```";
  assert.deepEqual(mermaidBlocks(markdown), [{ line: 3, source: "graph LR" }]);
});

test("ignores a mermaid example inside a longer fence", () => {
  const markdown = "````markdown\n```mermaid\nbroken;\n```\n````";
  assert.deepEqual(mermaidBlocks(markdown), []);
});
