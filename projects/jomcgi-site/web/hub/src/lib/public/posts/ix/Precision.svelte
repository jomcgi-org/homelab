<script>
  import Fig from "./Fig.svelte";
  import { claim, settings, KL_SCALE } from "./data-precision.js";

  const SPEED_SCALE = 25;
  const klText = (kl) =>
    kl[0] === kl[1]
      ? `KL ${kl[0]}`
      : `KL ${kl[0].toFixed(2)}–${kl[1].toFixed(2)}`;
</script>

<Fig
  headline={claim(settings)}
  source="oom-inference precision tests · Change from the exact reference in %"
>
  <div class="post-grid">
    <span class="head"></span>
    <span class="head">Faster</span>
    <span class="head">Drift from exact</span>
    {#each settings as x}
      <div class="post-row" class:default={x.status === "Default"}>
        <span class="name">
          <b>{x.label}</b><code>{x.flag}</code><span class="status">
            {x.status}
          </span><span class="changes">{x.changes}</span>
        </span>
        <span class="cell">
          <span class="post-bar">
            <i
              class="speed"
              style={`width:${(x.gainPercent / SPEED_SCALE) * 100}%`}
            ></i>
          </span>
          <span class="val">{x.gainPercent}% {x.gainPhase}</span>
          <span class="detail">{x.gain}</span>
          {#if x.slots}<span class="detail">{x.slots}</span>{/if}
        </span>
        <span class="cell">
          <span class="post-bar">
            {#if x.kl}<i
                class="drift"
                style={`width:${(x.kl[1] / KL_SCALE) * 100}%`}
              ></i>{:else}<i class="drift noise"></i>{/if}
          </span>
          <span class="val">
            {x.kl ? `${klText(x.kl)}, ${x.top1} top-1` : "rounding noise"}
          </span>
          <span class="detail">{x.accuracy}</span>
        </span>
      </div>
    {/each}
  </div>

  {#snippet note()}
    Each setting measured on its own against the exact reference; the effects do
    not add. The demos used all four. Faster: share of that phase's time saved
    (decode rate gained for k8v6).
  {/snippet}
</Fig>

<style>
  .post-grid {
    display: grid;
    grid-template-columns: minmax(9rem, 1.2fr) minmax(0, 1fr) minmax(0, 1fr);
    column-gap: 1.25rem;
    font: 0.875rem / 1.4 var(--font-ui);
  }
  .head {
    padding-bottom: 0.35rem;
    color: var(--ink);
    font-weight: 600;
  }
  .post-row {
    display: grid;
    grid-column: 1 / -1;
    grid-template-columns: subgrid;
    align-items: start;
    padding: 0.6rem 0;
    border-top: 1px solid var(--line);
    color: var(--ink);
  }
  .name {
    display: flex;
    flex-direction: column;
    gap: 0.1rem;
    min-width: 0;
  }
  .name b {
    font-weight: 600;
  }
  .name code {
    padding: 0;
    background: none;
    color: var(--ink-2);
    font: 0.875rem / 1.4 var(--font-code);
    overflow-wrap: anywhere;
  }
  .status {
    color: var(--ink-2);
  }
  .changes {
    color: var(--ink-2);
  }
  .default .status {
    color: var(--ink);
  }
  .cell {
    display: flex;
    flex-direction: column;
    gap: 0.2rem;
    min-width: 0;
  }
  .post-bar {
    display: block;
    height: 0.75rem;
    margin-top: 0.25rem;
  }
  .post-bar i {
    display: block;
    box-sizing: border-box;
    height: 100%;
  }
  .speed {
    background: var(--data-focal);
  }
  .drift {
    background: var(--data-comparison);
  }
  /* A hollow bar has no measured length. */
  .drift.noise {
    width: 4%;
    border: 1.5px solid var(--data-comparison);
    background: none;
  }
  .val {
    font-variant-numeric: tabular-nums;
  }
  .detail {
    color: var(--ink-2);
  }
  @media (max-width: 600px) {
    .post-grid {
      grid-template-columns: minmax(0, 1fr) minmax(0, 1fr);
      column-gap: 0.75rem;
    }
    .head:first-child {
      display: none;
    }
    .name {
      grid-column: 1 / -1;
      margin-bottom: 0.35rem;
    }
  }
</style>
