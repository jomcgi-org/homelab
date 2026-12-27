<script>
  import Fig from "./Fig.svelte";
  import { claim, capacities, totalGb, weights, widthPct } from "./data-fit.js";

  const total = totalGb();
  // VRAM alone, and VRAM plus host RAM, marked on the weights bar itself.
  const marks = capacities.filter((c) => c.key !== "ram");
  // Where each part starts on the bar: its key repeats that place.
  const parts = weights.map((w, i) => ({
    ...w,
    from: totalGb(weights.slice(0, i)),
  }));
</script>

<Fig
  headline={claim(weights, capacities)}
  source="oom-inference release inventory · Text weights and memory in GB"
>
  <div class="post-chart">
    <div
      class="post-bar"
      role="img"
      aria-label={`${total} GB of weights: ${weights.map((w) => `${w.label} ${w.gb} GB`).join(", ")}. VRAM holds 24 GB; VRAM and host RAM together hold 88 GB.`}
    >
      {#each weights as w}
        <span class="part" style={`width:${widthPct(w.gb)}%`}></span>
      {/each}
      {#each marks as c}
        <span class="mark" style={`left:${widthPct(c.gb)}%`}>
          <span class="mark-label">
            {c.key === "vram" ? "VRAM" : "+ RAM"}
            {c.gb} GB
          </span>
        </span>
      {/each}
    </div>
    <div class="post-scale" aria-hidden="true">
      <span>0</span><span>{total} GB</span>
    </div>
  </div>

  <div class="post-key">
    {#each parts as w}
      <div class="key-row">
        <span class="place">
          <i style={`left:${widthPct(w.from)}%;width:${widthPct(w.gb)}%`}></i>
        </span>
        <span class="name">{w.label} <b>{w.gb} GB</b></span>
        <span class="where">{w.where}</span>
      </div>
    {/each}
  </div>
</Fig>

<style>
  .post-chart {
    padding-top: 1.5rem;
  }
  .post-bar {
    position: relative;
    display: flex;
    height: 1.8rem;
  }
  .part {
    height: 100%;
    background: var(--data-focal);
  }
  .part + .part {
    border-left: 1.5px solid var(--sheet);
  }
  .mark {
    position: absolute;
    top: -1.5rem;
    bottom: -0.3rem;
    border-left: 1.5px solid var(--ink);
  }
  .mark-label {
    position: absolute;
    top: 0;
    left: 0.35rem;
    white-space: nowrap;
    color: var(--ink);
    font: 0.875rem / 1.3 var(--font-ui);
    font-variant-numeric: tabular-nums;
  }
  .post-scale {
    display: flex;
    justify-content: space-between;
    margin-top: 0.4rem;
    color: var(--ink-2);
    font: 0.875rem / 1.4 var(--font-ui);
    font-variant-numeric: tabular-nums;
  }
  .post-key {
    display: grid;
    gap: 0.55rem;
    margin-top: 1rem;
    font: 0.875rem / 1.45 var(--font-ui);
  }
  .key-row {
    display: grid;
    grid-template-columns: 4rem 11.5rem minmax(0, 46rem);
    gap: 0.75rem;
    align-items: baseline;
  }
  /* The bar again, small, with only this part of it filled. */
  .place {
    position: relative;
    height: 0.6rem;
    background: var(--band);
  }
  .place i {
    position: absolute;
    height: 100%;
    background: var(--data-focal);
  }
  .name {
    color: var(--ink);
  }
  .name b {
    font-weight: 600;
    font-variant-numeric: tabular-nums;
  }
  .where {
    color: var(--ink-2);
  }
  @media (max-width: 600px) {
    .key-row {
      grid-template-columns: 4rem minmax(0, 1fr);
      row-gap: 0.1rem;
    }
    .where {
      grid-column: 2;
    }
  }
</style>
