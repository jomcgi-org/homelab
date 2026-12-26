<script>
  import Fig from "./Fig.svelte";
  import { weights } from "./data-fit.js";
  import { CONTEXTS, kvCache, gb } from "./data-context.js";

  const VRAM = 24e9;
  const DENSE = weights.find((w) => w.key === "dense").gb * 1e9;
  const rows = CONTEXTS.map((tokens) => {
    const kv = kvCache(tokens);
    return { tokens, kv, experts: VRAM - DENSE - kv.bytes };
  });
  const pct = (bytes) => `${(bytes / VRAM) * 100}%`;
  // The key repeats the place of each part on the longest cache.
  const { kv, experts } = rows.at(-1);
  const parts = [
    { key: "b-dense", label: "dense weights", from: 0, bytes: DENSE },
    { key: "b-kv", label: "KV cache", from: DENSE, bytes: kv.bytes },
    {
      key: "b-experts",
      label: "expert records",
      from: VRAM - experts,
      bytes: experts,
    },
  ];
</script>

<Fig title="KV cache and experts share the same VRAM">
  <div class="post-rows">
    {#each rows as r}
      <div class="post-row">
        <span class="tokens">{r.tokens.toLocaleString("en-US")} tokens</span>
        <span
          class="post-bar"
          role="img"
          aria-label={`${gb(r.kv.bytes)} GB of KV cache, ${gb(r.experts)} GB left for experts`}
        >
          <i class="b-dense" style:width={pct(DENSE)}></i>
          <i class="b-kv" style:width={pct(r.kv.bytes)}></i>
          <i class="b-experts" style:width={pct(r.experts)}></i>
        </span>
        <span class="post-value">
          <b>{gb(r.kv.bytes)} GB</b> KV · {r.kv.records.toLocaleString("en-US")} records
          out
        </span>
      </div>
    {/each}
  </div>
  <div class="post-key" aria-hidden="true">
    {#each parts as p}
      <span class="k">
        <span class="place">
          <i class={p.key} style={`left:${pct(p.from)};width:${pct(p.bytes)}`}
          ></i>
        </span>{p.label}
      </span>
    {/each}
    <span class="post-scale">bar = 24 GB VRAM</span>
  </div>
</Fig>

<style>
  .post-rows {
    display: grid;
    gap: 0.6rem;
  }
  .post-row {
    display: grid;
    grid-template-columns: 7rem minmax(0, 1fr) 13.5rem;
    gap: 0.75rem;
    align-items: center;
    font: 0.875rem / 1.4 var(--font-ui);
  }
  .tokens {
    color: var(--ink);
    font-variant-numeric: tabular-nums;
  }
  .post-bar {
    display: flex;
    height: 1.25rem;
    border: 1px solid var(--ink);
  }
  .post-bar i {
    display: block;
    box-sizing: border-box;
    height: 100%;
  }
  /* The dense part and the experts are both weights, so they share a hue. */
  .b-dense,
  .b-experts {
    background: var(--data-focal);
  }
  .post-bar .b-dense {
    border-right: 1.5px solid var(--sheet);
  }
  .b-kv {
    background: var(--data-comparison);
  }
  .post-value {
    color: var(--ink-2);
    font-variant-numeric: tabular-nums;
  }
  .post-value b {
    color: var(--ink);
    font-weight: 600;
  }
  .post-key {
    display: flex;
    flex-wrap: wrap;
    gap: 0.25rem 1rem;
    margin-top: 0.85rem;
    color: var(--ink);
    font: 0.875rem / 1.4 var(--font-ui);
  }
  .place {
    position: relative;
    display: inline-block;
    width: 3rem;
    height: 0.6rem;
    margin-right: 0.4rem;
    background: var(--band);
  }
  .place i {
    position: absolute;
    height: 100%;
  }
  .post-scale {
    margin-left: auto;
    color: var(--ink-2);
  }
  @media (max-width: 600px) {
    .post-row {
      grid-template-columns: minmax(0, 1fr) auto;
      gap: 0.3rem 0.5rem;
    }
    .post-bar {
      grid-column: 1 / -1;
      grid-row: 2;
    }
    .post-scale {
      margin-left: 0;
    }
  }
</style>
