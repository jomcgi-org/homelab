import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";

const workflow = readFileSync(
  new URL("./regression-comparison.workflow.yml", import.meta.url),
  "utf8",
);
assert.match(workflow, /receipt: \$\{\{ steps\.compare\.outputs\.receipt \}\}/);
assert.match(
  workflow,
  /python3 -I bazel\/tools\/ci\/regression_probe\.py "\$BASE_SHA" "\$HEAD_SHA"/,
);
const publisher = workflow.split("\n  publish:\n")[1];
assert.match(publisher, /needs: pr-checks/);
assert.doesNotMatch(publisher, /actions\/checkout|^\s+run:/m);
assert.match(
  publisher,
  /RECEIPT: \$\{\{ needs\.pr-checks\.outputs\.receipt \}\}/,
);
const script = publisher.match(
  /          script: \|\n((?:            [^\n]+\n?)+)/,
)[1];
const receipt = JSON.stringify({
  head: "head",
  base: "base",
  name: "TestRetry",
  path: "retry_test.go",
  line: 10,
  headResult: "reported-pass",
  baseResult: "reported-pass",
});
const checks = [];
await vm.runInNewContext("(async () => {" + script + "})()", {
  process: { env: { RECEIPT: receipt } },
  github: { rest: { checks: { create: async (check) => checks.push(check) } } },
  context: {
    repo: { owner: "owner", repo: "repo" },
    payload: { pull_request: { head: { sha: "head" } } },
  },
});
assert.equal(checks.length, 1);
assert.equal(checks[0].name, "pr-checks/regression");
assert.equal(checks[0].head_sha, "head");
assert.equal(checks[0].status, "completed");
assert.equal(checks[0].conclusion, "success");
assert.equal(checks[0].output.summary, receipt);
