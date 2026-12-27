import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import { act } from "react";
import figureStyles from "virtual:blog/figure-styles";
import inference from "virtual:blog/125b-on-a-4090";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { BlogEmbed } from "./blog-embed";
import { Root } from "./root";

// Keep the chart text, keys and recordings from HOME-2751, with the calculated
// headlines and sources from HOME-2734. Ignore only the spaces between labels
// that depend on the markup.

const words = (text: string) => text.replace(/\s+/g, "");
const body = document.createElement("div");
body.innerHTML = inference.html;

/** Each figure: its text in the order of the page, then its spoken labels. */
const FIGURES: [name: string, text: string, labels: string[]][] = [
  [
    "fit",
    "The weights need 134.26 GB. VRAM and RAM hold 88 GB VRAM 24 GB + RAM 88 GB 0 134.26 GB Decoder experts 67.95 GB 48 layers × 512 experts, one 2.7 MB record each. Hot records sit in VRAM, warm ones in pinned RAM, all of them on NVMe. PLE tables 51.2 GB FP8 n-gram tables. They stay on NVMe; buffered reads gather the rows a prompt needs. Dense 10.08 GB Everything that is not an expert or a PLE table. Loaded into VRAM at start-up. MTP experts 5.03 GB The draft head's 512 BF16 experts. Their own small tier: one VRAM chunk, records in pinned RAM from start-up. Source · oom-inference release inventory · Text weights and memory in GB · Post of 1 Sep 2026",
    [
      "134.26 GB of weights: Decoder experts 67.95 GB, PLE tables 51.2 GB, Dense 10.08 GB, MTP experts 5.03 GB. VRAM holds 24 GB; VRAM and host RAM together hold 88 GB.",
    ],
  ],
  [
    "residency",
    "A host hit takes about 70 µs on CPU or 110 µs to copy VRAM · 24 GB dense weights · state · hot experts PINNED RAM warm experts CPU · 8 cores computes host hits NVMe every expert copy 2.7 MB About 110 µs direct read ~0.45 ms, illustrative 10 KB row About 70 µs In VRAM 0 Host hit, run on CPU 70 µs Host hit, copied 110 µs NVMe miss (illustrative) 560 µs Running a host hit on the CPU applies to one-token decode. The NVMe row is arithmetic for a 2.7 MB read plus the copy, not an engine measurement. Source · oom-inference host compute tests · Time per expert in µs · Post of 1 Sep 2026",
    [
      "In VRAM: No transfer; Host hit, run on CPU: About 70 µs; Host hit, copied: About 110 µs; NVMe miss: About 0.45 ms, then the copy",
    ],
  ],
  [
    "context",
    "At 262,144 tokens, the KV cache displaces 1,969 expert records 2,048 tokens 0.04 GB KV · 15 records out 32,768 tokens 0.68 GB KV · 246 records out 131,072 tokens 2.73 GB KV · 985 records out 262,144 tokens 5.45 GB KV · 1,969 records out dense weights KV cache expert records bar = 24 GB VRAM Source · oom-inference buffer sizes · KV cache in GB and expert records · Post of 1 Sep 2026",
    [
      "0.04 GB of KV cache, 13.88 GB left for experts",
      "0.68 GB of KV cache, 13.24 GB left for experts",
      "2.73 GB of KV cache, 11.19 GB left for experts",
      "5.45 GB of KV cache, 8.47 GB left for experts",
    ],
  ],
  [
    "copy-queue",
    "Small copy batches cut warm 32k prefill from 10.3 s to 9.4 s All at once · this layer waits 41 ms copy engine GPU 8 at a time · this layer waits under 1 ms copy engine GPU 0 10 20 30 40 50 ms next layer's stage-ahead copies this layer needs now GPU computing GPU idle this layer needs its experts 32k prefill 10.30 → 9.40 s 95k prefill 28.10 → 27.40 s GPU idle before 2.7 of 10.5 s A layer's stage-ahead is about 450 records, 1.2 GB and 45 ms of copy-engine time. Timelines are schematic; prefill times are measured, warm. Source · oom-inference copy queue tests · Warm prefill in seconds · Post of 1 Sep 2026",
    [
      "All at once: this layer's copies waits 41 ms; 8 at a time: this layer's copies waits under 1 ms",
      "Measured, warm prefill",
    ],
  ],
  [
    "draft-pays",
    "Keeping 3.4 to 4 of 7 draft tokens breaks even 0 20 40 60 80 break-even lookup, file edits · 92–95% kept 1 token per step · 40 tok/s 8-token draft step 0 1 2 3 4 5 6 7 draft tokens kept of 7 tok/s 3 of 7 kept 32–36 tok/s 4 of 7 kept 40–45 tok/s 5 of 7 kept 48–55 tok/s 7 of 7 kept 64–73 tok/s Arithmetic on measured step costs: 110–125 ms for 8 new tokens, about 25 ms for one. Lookup, measured: file edits +22 to +40% output, tests level, prose −2 to −9%. Catching the MTP head up after lookup steps raised its kept drafts from 76% to 83%. Source · oom-inference prompt lookup · Break-even from step times in ms · Post of 1 Sep 2026",
    [
      "Tokens per second against draft tokens kept. A draft step beats 40 tok/s once it keeps 3.4 to 4 tokens. Prompt lookup on file edits keeps 6.4 to 6.6.",
    ],
  ],
  [
    "precision",
    "The k8v6 KV cache speeds up decode by 19% at long context Faster Drift from exact k8v6 KV cache --kv-cache k8v6 Default 8-bit keys and 6-bit values in the KV cache. 19% decode About 3x less KV memory; decode +19% at long context About 1,400 more expert slots at 95k tokens rounding noise Inside the model's own rounding noise FP8 dense --dense fp8 Opt-in Dense weights stored as FP8, one scale per 128 weights. 23% decode step Verify step 35–37 ms against 43–50 ms at 32k–95k About 1,660 more expert slots KL 0.10–0.13, 86–88% top-1 About 3x the rounding floor BF16 expert prefill --expert-precision bf16 Opt-in Prefill expert activations rounded to BF16 once, not split into three terms. 14% prefill Warm 32k prefill 16.2 s to 14.0 s KL 0.058, 92.1% top-1 About at the rounding floor BF16 attention prefill --attention-precision bf16 Opt-in Prefill attention on BF16 tensor cores; decode stays FP32. 16% prefill attention Prefill attention 1.51 s to 1.27 s per 32k prompt KL 0.051, 92.6% top-1 Inside the rounding floor Each setting measured on its own against the exact reference; the effects do not add. The demos used all four. Faster: share of that phase's time saved (decode rate gained for k8v6). Source · oom-inference precision tests · Change from the exact reference in % · Post of 1 Sep 2026",
    [],
  ],
  [
    "prefix-race",
    "A live checkpoint cuts time to first token from 13.1 s to 0.64 s Full prefill 13.1 s No reuse: reads the whole 32k-token prompt. Stored entry 0.95 s Restores a 1.1 GB entry from the prefix store, then reads the rest. Live checkpoint 0.64 s Rewinds the live sequence to its checkpoint, then reads the rest. Both reuse 32,531 of about 32,549 prompt tokens. Max-perf config; the 13.1 s is the first question, with nothing to reuse (#6859). Source · oom-inference prefix tests (#6859) · Time to first token in seconds · Post of 1 Sep 2026",
    [],
  ],
  [
    "concurrency",
    "Total output peaks at 54.9 tok/s with 4 concurrent requests 0 20 40 60 1 2 4 8 tok/s Total, 8 streams Total, 1 stream Each request's decode, 8 streams 128-token requests, temperature 0, median of two rounds. Two runs at 4 requests that schedule identically differed by 15% (54.9 against 47.8 tok/s). The server defaults to 2 streams. Source · oom-inference HTTP benchmark · Total output in tokens per second · Post of 1 Sep 2026",
    [
      "Total, 8 streams: 1 requests 43.6 tok/s, 2 requests 48 tok/s, 4 requests 54.9 tok/s, 8 requests 47.3 tok/s. Total, 1 stream: 1 requests 43.4 tok/s, 2 requests 42.6 tok/s, 4 requests 41.5 tok/s, 8 requests 39.9 tok/s. Each request's decode, 8 streams: 1 requests 53.4 tok/s, 2 requests 31.3 tok/s, 4 requests 16.9 tok/s, 8 requests 7.1 tok/s",
    ],
  ],
  [
    "published",
    "Published runs span 59.7–192.7 tok/s. The replay reaches 45.4 tok/s vLLM, NVFP4 74.4 tok/s 8k input, 512 output, cache-free. Keeps a roughly 95 GB BF16 PLE table in host RAM. SGLang, paired, MTP off 97.9 tok/s NVFP4 + W4 PLE, 512 output, warm, one request at a time. SGLang, paired, tuned 144.6 tok/s Same campaign with MTP and other tuning. KV capacity, memory settings and idle conditions also changed, so not all of the gain is MTP. SGLang, later stack 179.4–192.7 tok/s Four workloads, 8,192 output tokens: long reasoning outputs and different sampling. llama.cpp, UD-Q4_K_XL 59.7 tok/s 22.7k-token prompt. Different weight, PLE and KV choices from the other rows. oom-inference, 4090 45.4 tok/s The research replay: 21,878-token prompt, warm tiers, fresh prefix. MTP and prompt lookup. 24 GB VRAM, 64 GB RAM, NVMe. 0 50 100 150 200 Speculation on Speculation off Author-reported scale references: different checkpoints, precisions and workloads. Not a controlled ranking. Source · RTX PRO 6000 reports below and the 4090 replay · Decode in tokens per second · Post of 1 Sep 2026",
    [
      "Decode rate by configuration",
      "vLLM, NVFP4: 74.4 tok/s, speculation off",
      "SGLang, paired, MTP off: 97.9 tok/s, speculation off",
      "SGLang, paired, tuned: 144.6 tok/s, speculation on",
      "SGLang, later stack: 179.4–192.7 tok/s, speculation on",
      "llama.cpp, UD-Q4_K_XL: 59.7 tok/s, speculation off",
      "oom-inference, 4090: 45.4 tok/s, speculation on",
    ],
  ],
  [
    "one layer",
    "One layer: 10 of 512 routed experts run for a token token ROUTER pick 10 1 512 ROUTED EXPERTS IN THIS LAYER 2 COMBINE outputs shared expert: runs for every token 3 heavy = routed faint = idle for this token",
    ["One layer: 10 of 512 routed experts run for a token"],
  ],
];

const KEY =
  "KeyPart 1The router scores the token and picks 10 of the layer's 512 routed experts. 2The expert pool. Heavy squares are the experts selected for this token; faint ones sit idle. Their positions are illustrative. 3The shared expert runs for every token whatever the route, and its output joins the routed experts'. Attention and the other dense layers also run for every token.";

/** The digest of the text of a recording at its start, its middle and its end. */
const RECORDINGS = [
  [
    "research",
    [
      "ed5393b6cc934bdb35773d66f8c9cb380d61b426dda422bd0d005f32d338ae61",
      "d1b643a1605501cdd57cd12d5dcf3ca574f01cd6b6b60d4c3c85be1376f2c59e",
      "dcfd5935e954aac6c7ddc4b5e4d6c0c5b622f58eaead4d6fb746fc014b4a3f83",
    ],
  ],
  [
    "coding",
    [
      "a27bd14a6c23585a2c6eb9569980a771fe5ee5db0a3fbef5506cf7b6b04d416f",
      "f6d935db944b23f9c24316b1c5f7eb1504543e415736b1b6b23c0bc9cf3c6995",
      "297f2c6efe936767a6d24d39120e2a982386f9da635047b88c0609caba2fc60b",
    ],
  ],
] as const;

describe("words of the figures of the 4090 post", () => {
  it("has nine drawn figures and the figure of one layer", () => {
    expect(body.querySelectorAll("figure.ix")).toHaveLength(9);
    expect(body.querySelectorAll("figure")).toHaveLength(FIGURES.length);
  });

  it.each(FIGURES)("keeps the words of %s", (_name, text, labels) => {
    const figure = [...body.querySelectorAll("figure")].find(
      (figure) => words(figure.textContent!) === words(text),
    );
    expect(figure).toBeDefined();
    const spoken = [...figure!.querySelectorAll("[aria-label]")].map((mark) =>
      mark.getAttribute("aria-label"),
    );
    for (const label of labels) expect(spoken).toContain(label);
  });

  it("keeps the words of the key", () => {
    const keys = [...body.querySelectorAll("table.fig-key")];
    expect(keys.map((key) => words(key.textContent!))).toEqual([words(KEY)]);
  });

  it.each(RECORDINGS)(
    "keeps the words of the %s recording",
    async (kind, digests) => {
      const { container } = render(
        <Root>
          <BlogEmbed kind={kind} label={kind} />
        </Root>,
      );
      fireEvent.click(screen.getByRole("button", { name: `Load ${kind}` }));
      const slider = await screen.findByRole<HTMLInputElement>(
        "slider",
        {},
        { timeout: 10000 },
      );
      await waitFor(() =>
        expect(screen.queryByRole("button", { name: /^Load/ })).toBeNull(),
      );
      const { tick } = await import("svelte");
      const max = Number(slider.max);
      const seen = [];
      for (const at of [0, Math.round(max / 2), max]) {
        await act(async () => {
          if (at) fireEvent.input(slider, { target: { value: String(at) } });
          await tick();
        });
        const text = words(
          container.querySelector(".blog-embed")!.textContent!,
        );
        seen.push(createHash("sha256").update(text).digest("hex"));
      }
      expect(seen).toEqual(digests);
    },
    30000,
  );
});

describe("look of the figures of the 4090 post", () => {
  const POSTS = "hub/src/lib/public/posts";
  const sheets: [name: string, css: string][] = [
    ["figures", figureStyles],
    ...[
      "CodeOutput",
      "DemoDisclosure",
      "DraftTrace",
      "IncidentGraph",
      "QwenReplay",
    ].map((name): [string, string] => [
      name,
      readFileSync(`${POSTS}/${name}.svelte`, "utf8").match(
        /<style>([\s\S]*)<\/style>/,
      )![1]!,
    ]),
  ];

  // The house check opens the page with each recording at its start. This rule
  // holds the later parts of a recording too.
  it.each(sheets)("has no small text and no capitals in %s", (_name, css) => {
    const sizes = [...css.matchAll(/font(?:-size)?:[^;]*?([\d.]+)(rem|px)/g)];
    for (const [rule, size, unit] of sizes)
      expect(Number(size) * (unit === "rem" ? 16 : 1), rule).toBeGreaterThan(
        13.99,
      );
    expect(css).not.toMatch(/text-transform/);
  });

  it.each(sheets)("has no status colour and no pattern in %s", (_name, css) => {
    expect(css).not.toMatch(/success|warning|error|danger|gradient/);
  });
});
