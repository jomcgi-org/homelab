<script>
  import Fig from "./Fig.svelte";
  import { claim, runs, REUSED } from "./data-prefix-race.js";

  const end = Math.max(...runs.map((r) => r.seconds));
</script>

<Fig
  headline={claim(runs)}
  source="oom-inference prefix tests (#6859) · Time to first token in seconds"
>
  <div class="race">
    {#each runs as r}
      <div class="lane">
        <span class="name">{r.label}</span>
        <span class="track">
          <i class={r.key} style={`width:${(r.seconds * 100) / end}%`}></i>
        </span>
        <span class="time">{r.seconds} s</span>
        <span class="detail">{r.detail}</span>
      </div>
    {/each}
  </div>

  {#snippet note()}
    {REUSED}. Max-perf config; the 13.1 s is the first question, with nothing to
    reuse (#6859).
  {/snippet}
</Fig>

<style>
  .race {
    display: flex;
    flex-direction: column;
    gap: 0.75rem;
  }
  .lane {
    display: grid;
    grid-template-columns: 7rem minmax(0, 1fr) 3.5rem;
    column-gap: 0.75rem;
    row-gap: 0.15rem;
    align-items: center;
    font: 0.875rem / 1.4 var(--font-ui);
    color: var(--ink);
  }
  .track i {
    display: block;
    height: 0.9rem;
  }
  .prefill {
    background: var(--color-context);
  }
  /* The two ways that reuse the document. */
  .stored,
  .live {
    background: var(--data-focal);
  }
  .time {
    text-align: right;
    font-variant-numeric: tabular-nums;
  }
  .detail {
    grid-column: 2 / -1;
    color: var(--ink-2);
  }
  @media (max-width: 600px) {
    .lane {
      grid-template-columns: 6.5rem minmax(0, 1fr) 3rem;
      column-gap: 0.5rem;
    }
    .detail {
      grid-column: 1 / -1;
    }
  }
</style>
