<script>
  import Fig from "./Fig.svelte";
  import {
    claim,
    ARRIVE_MS,
    PIECE_RECORDS,
    STAGE_MS,
    STAGE_RECORDS,
    idleBefore,
    results,
    simulate,
  } from "./data-copy-queue.js";

  const SPAN = 50; // ms shown
  const waitLabel = (wait) =>
    wait >= 1 ? `waits ${Math.round(wait)} ms` : "waits under 1 ms";

  // The two ways to submit a layer's stage-ahead, one above the other.
  const panels = [
    { mode: "all", title: "All at once" },
    { mode: "trickle", title: `${PIECE_RECORDS} at a time` },
  ].map((p) => {
    const run = simulate(p.mode);
    return { ...p, run, fetch: run.blocks.find((b) => b.kind === "fetch") };
  });
</script>

<Fig
  headline={claim(results)}
  source="oom-inference copy queue tests · Warm prefill in seconds"
>
  <div
    class="plot"
    role="img"
    aria-label={panels
      .map((p) => `${p.title}: this layer's copies ${waitLabel(p.run.wait)}`)
      .join("; ")}
  >
    {#each panels as p}
      <div class="title">
        {p.title}
        <span class="wait">· this layer {waitLabel(p.run.wait)}</span>
      </div>
      <!-- One unit is one millisecond across and one pixel down. -->
      <div class="lane">
        <span>copy engine</span>
        <svg viewBox={`0 0 ${SPAN} 20`} preserveAspectRatio="none">
          {#each p.run.blocks as b}
            <rect
              x={b.start}
              width={b.end - b.start}
              height="20"
              class={b.kind}
            />
          {/each}
          <line x1={ARRIVE_MS} x2={ARRIVE_MS} y1="-4" y2="32" class="need" />
        </svg>
      </div>
      <div class="lane">
        <span>GPU</span>
        <svg viewBox={`0 0 ${SPAN} 20`} preserveAspectRatio="none">
          <rect width={ARRIVE_MS} height="20" class="busy" />
          <rect
            x={ARRIVE_MS}
            y="1"
            width={p.fetch.end - ARRIVE_MS}
            height="18"
            class="idle"
          />
          <rect
            x={p.fetch.end}
            width={SPAN - p.fetch.end}
            height="20"
            class="busy"
          />
          <line x1={ARRIVE_MS} x2={ARRIVE_MS} y1="0" y2="24" class="need" />
        </svg>
      </div>
    {/each}
    <div class="ticks">
      {#each [0, 10, 20, 30, 40, 50] as ms}
        <span style={`left:${(ms / SPAN) * 100}%`}>{ms}</span>
      {/each}
    </div>
    <div class="post-unit">ms</div>
  </div>

  <div class="post-key">
    <span class="k stage">next layer's stage-ahead</span>
    <span class="k fetch">copies this layer needs now</span>
    <span class="k busy">GPU computing</span>
    <span class="k idle">GPU idle</span>
    <span class="k need">this layer needs its experts</span>
  </div>

  <div class="results" aria-label="Measured, warm prefill">
    {#each results as r}
      <div>
        <span class="label">{r.tokens} prefill</span>
        <span class="post-num">
          {r.before.toFixed(2)} → {r.after.toFixed(2)} s
        </span>
      </div>
    {/each}
    <div>
      <span class="label">GPU idle before</span>
      <span class="post-num">{idleBefore.idle} of {idleBefore.total} s</span>
    </div>
  </div>

  {#snippet note()}
    A layer's stage-ahead is about {STAGE_RECORDS} records, 1.2 GB and {STAGE_MS}
    ms of copy-engine time. Timelines are schematic; prefill times are measured, warm.
  {/snippet}
</Fig>

<style>
  .plot {
    min-width: 0;
    font: 0.875rem / 20px var(--font-ui);
    font-variant-numeric: tabular-nums;
  }
  .title {
    color: var(--ink);
    font-weight: 600;
  }
  .lane + .title {
    margin-top: 1.25rem;
  }
  .wait {
    color: var(--ink-2);
    font-weight: 400;
  }
  .lane {
    display: grid;
    grid-template-columns: 5.5rem minmax(0, 1fr);
    margin-top: 12px;
    color: var(--ink-2);
  }
  .title + .lane {
    margin-top: 0.5rem;
  }
  .lane svg {
    display: block;
    width: 100%;
    height: 20px;
    overflow: visible;
  }
  .lane rect,
  .lane line {
    vector-effect: non-scaling-stroke;
  }
  /* A thin line of the ground parts one batch from the next. */
  .stage {
    fill: var(--color-context);
    stroke: var(--sheet);
    stroke-width: 0.8;
  }
  .fetch {
    fill: var(--data-focal);
  }
  .busy {
    fill: var(--color-context);
  }
  .idle {
    fill: none;
    stroke: var(--color-context);
    stroke-width: 1.5;
  }
  .need {
    stroke: var(--ink);
    stroke-width: 1.5;
    stroke-dasharray: 3 2;
  }
  .ticks {
    position: relative;
    height: 20px;
    margin: 0.5rem 0 0 5.5rem;
    color: var(--ink-2);
  }
  .ticks span {
    position: absolute;
    transform: translateX(-50%);
  }
  .ticks span:first-child {
    transform: none;
  }
  .ticks span:last-child {
    transform: translateX(-100%);
  }
  .post-unit {
    color: var(--ink-2);
    text-align: right;
  }
  .post-key {
    display: flex;
    flex-wrap: wrap;
    gap: 0.3rem 1rem;
    margin-top: 0.5rem;
    color: var(--ink);
    font: 0.875rem / 1.4 var(--font-ui);
  }
  .k::before {
    content: "";
    display: inline-block;
    box-sizing: border-box;
    width: 0.75rem;
    height: 0.75rem;
    margin-right: 0.4rem;
    vertical-align: -0.05rem;
  }
  .k.stage::before,
  .k.busy::before {
    background: var(--color-context);
  }
  .k.fetch::before {
    background: var(--data-focal);
  }
  .k.idle::before {
    border: 1.5px solid var(--color-context);
  }
  .k.need::before {
    width: 0;
    border-left: 1.5px dashed var(--ink);
  }
  .results {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 14rem));
    gap: 0.5rem 1rem;
    margin-top: 0.75rem;
    padding-top: 0.6rem;
    border-top: 1px solid var(--line);
    font: 0.875rem / 1.4 var(--font-ui);
  }
  .results div {
    display: flex;
    flex-direction: column;
    min-width: 0;
  }
  .label {
    color: var(--ink-2);
  }
  .post-num {
    color: var(--ink);
    font-weight: 600;
    font-variant-numeric: tabular-nums;
  }
  @media (max-width: 600px) {
    .results {
      grid-template-columns: 1fr 1fr;
    }
  }
</style>
