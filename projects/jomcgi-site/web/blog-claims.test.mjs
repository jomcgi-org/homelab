import assert from "node:assert/strict";
import { test } from "node:test";
import * as concurrency from "./hub/src/lib/public/posts/ix/data-concurrency.js";
import * as context from "./hub/src/lib/public/posts/ix/data-context.js";
import * as queue from "./hub/src/lib/public/posts/ix/data-copy-queue.js";
import * as draft from "./hub/src/lib/public/posts/ix/data-draft-pays.js";
import * as fit from "./hub/src/lib/public/posts/ix/data-fit.js";
import * as precision from "./hub/src/lib/public/posts/ix/data-precision.js";
import * as prefix from "./hub/src/lib/public/posts/ix/data-prefix-race.js";
import * as rates from "./hub/src/lib/public/posts/ix/data-published.js";
import * as residency from "./hub/src/lib/public/posts/ix/data.js";

test("fit totals the weight parts and reads the combined capacity", () => {
  const weights = structuredClone(fit.weights);
  const memory = structuredClone(fit.capacities);
  assert.equal(
    fit.claim(weights, memory),
    "The weights need 134.26 GB. VRAM and RAM hold 88 GB",
  );
  weights[0].gb += 2;
  memory.find((c) => c.key === "both").gb = 96;
  assert.equal(
    fit.claim(weights, memory),
    "The weights need 136.26 GB. VRAM and RAM hold 96 GB",
  );
});

test("residency compares the CPU and copy times for a host hit", () => {
  const paths = structuredClone(residency.expertPaths);
  assert.equal(
    residency.claim(paths),
    "A host hit takes about 70 µs on CPU or 110 µs to copy",
  );
  paths.find((p) => p.key === "cpu").micros = 60;
  paths.find((p) => p.key === "copy").micros = 120;
  assert.equal(
    residency.claim(paths),
    "A host hit takes about 60 µs on CPU or 120 µs to copy",
  );
});

test("context reports how many records the last cache displaces", () => {
  const rows = structuredClone(context.rows);
  assert.equal(
    context.claim(rows),
    "At 262,144 tokens, the KV cache displaces 1,969 expert records",
  );
  const last = rows.at(-1);
  last.tokens = 65_536;
  last.kv = context.kvCache(last.tokens);
  assert.equal(
    context.claim(rows),
    "At 65,536 tokens, the KV cache displaces 492 expert records",
  );
});

test("copy queue uses measured prefill times, separate from the simulation", () => {
  const results = structuredClone(queue.results);
  assert.equal(
    queue.claim(results),
    "Small copy batches cut warm 32k prefill from 10.3 s to 9.4 s",
  );
  results[0] = { tokens: "16k", before: 6.5, after: 5.8 };
  assert.equal(
    queue.claim(results),
    "Small copy batches cut warm 16k prefill from 6.5 s to 5.8 s",
  );
});

test("drafts use the break-even band and the draft length", () => {
  assert.equal(
    draft.claim(draft.breakEven, draft.DRAFT_TOKENS),
    "Keeping 3.4 to 4 of 7 draft tokens breaks even",
  );
  assert.equal(
    draft.claim({ low: 2.5, high: 3 }, 5),
    "Keeping 2.5 to 3 of 5 draft tokens breaks even",
  );
});

test("precision reports the default setting's measured gain", () => {
  const settings = structuredClone(precision.settings);
  assert.equal(
    precision.claim(settings),
    "The k8v6 KV cache speeds up decode by 19% at long context",
  );
  settings.find((s) => s.status === "Default").gainPercent = 12;
  assert.equal(
    precision.claim(settings),
    "The k8v6 KV cache speeds up decode by 12% at long context",
  );
});

test("prefix reuse compares a live checkpoint with full prefill", () => {
  const runs = structuredClone(prefix.runs);
  assert.equal(
    prefix.claim(runs),
    "A live checkpoint cuts time to first token from 13.1 s to 0.64 s",
  );
  runs.find((r) => r.key === "prefill").seconds = 10;
  runs.find((r) => r.key === "live").seconds = 0.5;
  assert.equal(
    prefix.claim(runs),
    "A live checkpoint cuts time to first token from 10 s to 0.5 s",
  );
});

test("concurrency finds the request count at peak aggregate output", () => {
  const rows = structuredClone(concurrency.rows);
  assert.equal(
    concurrency.claim(rows),
    "Total output peaks at 54.9 tok/s with 4 concurrent requests",
  );
  rows.at(-1).batched.aggregate = 58;
  assert.equal(
    concurrency.claim(rows),
    "Total output peaks at 58 tok/s with 8 concurrent requests",
  );
});

test("published rates exclude the replay from both ends of the range", () => {
  const rows = structuredClone(rates.published);
  assert.equal(
    rates.claim(rows),
    "Published runs span 59.7–192.7 tok/s. The replay reaches 45.4 tok/s",
  );
  const replay = rows.find((r) => r.ours);
  replay.from = replay.to = 198;
  rows.find((r) => r.key === "vllm").from = 50;
  rows.find((r) => r.key === "sglang-later").to = 187;
  assert.equal(
    rates.claim(rows),
    "Published runs span 50.0–187.0 tok/s. The replay reaches 198.0 tok/s",
  );
});
