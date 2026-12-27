<script>
  import Fig from "./Fig.svelte";
  import { claim, rows, RATE_MAX } from "./data-concurrency.js";

  // One unit down is one tok/s. The number of requests has even steps.
  const last = rows.length - 1;
  const y = (v) => RATE_MAX - v;
  const line = (pick) => rows.map((r, i) => `${i},${y(pick(r))}`).join(" ");
  // Each label stands at its own line, in the space that no line crosses.
  const series = [
    {
      key: "agg",
      label: "Total, 8 streams",
      pick: (r) => r.batched.aggregate,
      at: "bottom:95%",
    },
    {
      key: "serial",
      label: "Total, 1 stream",
      pick: (r) => r.serial.aggregate,
      at: "top:36%",
    },
    {
      key: "each",
      label: "Each request's decode, 8 streams",
      pick: (r) => r.batched.perStream,
      at: "bottom:34%",
    },
  ];
</script>

<Fig
  headline={claim(rows)}
  source="oom-inference HTTP benchmark · Total output in tokens per second"
>
  <div
    class="plot"
    role="img"
    aria-label={series
      .map(
        (s) =>
          `${s.label}: ${rows.map((r) => `${r.k} requests ${s.pick(r)} tok/s`).join(", ")}`,
      )
      .join(". ")}
  >
    <svg viewBox={`0 0 ${last} ${RATE_MAX}`} preserveAspectRatio="none">
      {#each [0, 20, 40, 60] as v}
        <line class="post-grid" x2={last} y1={y(v)} y2={y(v)} />
      {/each}
      <!-- The focal line is the last one, so it stands on top. -->
      {#each series.toReversed() as s}
        <polyline class={`series ${s.key}`} points={line(s.pick)} />
        {#each rows as r, i}
          <path class={`pt ${s.key}`} d={`M${i} ${y(s.pick(r))}h0`} />
        {/each}
      {/each}
    </svg>
    {#each [0, 20, 40, 60] as v}
      <span class="axis y" style={`top:${(y(v) / RATE_MAX) * 100}%`}>{v}</span>
    {/each}
    {#each rows as r, i}
      <span class="axis x" style={`left:${(i / last) * 100}%`}>{r.k}</span>
    {/each}
    <span class="axis post-unit">tok/s</span>
    {#each series as s}
      <span class={`post-key ${s.key}`} style={s.at}>{s.label}</span>
    {/each}
  </div>

  {#snippet note()}
    128-token requests, temperature 0, median of two rounds. Two runs at 4
    requests that schedule identically differed by 15% (54.9 against 47.8
    tok/s). The server defaults to 2 streams.
  {/snippet}
</Fig>

<style>
  .plot {
    position: relative;
    height: 15rem;
    margin: 1.75rem 0.25rem 1.75rem 1.75rem;
    font: 0.875rem / 18px var(--font-ui);
    font-variant-numeric: tabular-nums;
  }
  svg {
    display: block;
    width: 100%;
    height: 100%;
    overflow: visible;
  }
  svg * {
    vector-effect: non-scaling-stroke;
  }
  .post-grid {
    stroke: var(--line);
  }
  .series {
    fill: none;
    stroke-width: 2.5;
  }
  .pt {
    stroke-width: 8;
    stroke-linecap: round;
  }
  .agg {
    stroke: var(--data-focal);
  }
  .each {
    stroke: var(--data-comparison);
  }
  .serial {
    stroke: var(--color-context);
  }
  .series.serial {
    stroke-width: 1.5;
    stroke-dasharray: 5 4;
  }
  .pt.serial {
    stroke-width: 6;
  }
  .plot span {
    position: absolute;
  }
  .axis {
    color: var(--ink-2);
  }
  .y {
    right: 100%;
    padding-right: 0.4rem;
    transform: translateY(-50%);
  }
  .x {
    top: 100%;
    padding-top: 0.4rem;
    transform: translateX(-50%);
  }
  .post-unit {
    bottom: calc(100% + 0.6rem);
    left: -1.75rem;
  }
  .post-key {
    right: 0;
    color: var(--ink);
    text-align: right;
  }
  .post-key.agg {
    right: 33.3%;
    transform: translateX(50%);
  }
  @media (max-width: 600px) {
    .post-key.each {
      max-width: 8rem;
    }
  }
</style>
