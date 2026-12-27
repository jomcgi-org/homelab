<script>
  import Fig from "./Fig.svelte";
  import {
    claim,
    DRAFT_TOKENS,
    ONE_TOKEN_MS,
    ONE_TOKEN_RATE,
    STEP_MS,
    breakEven,
    catchUp,
    draftRate,
    lookupKept,
    lookupOutcome,
  } from "./data-draft-pays.js";

  // One unit of the drawing is one kept token across and one tok/s down.
  const YMAX = 80;
  const y = (r) => YMAX - r;
  const left = (k) => `left:${(k / DRAFT_TOKENS) * 100}%`;
  const top = (r) => `top:${(y(r) / YMAX) * 100}%`;
  const bottom = (r) => `bottom:${(r / YMAX) * 100}%`;
  const ks = Array.from({ length: DRAFT_TOKENS + 1 }, (_, i) => i);
  const band = [
    ...ks.map((k) => `${k},${y(draftRate(k).high)}`),
    ...ks.toReversed().map((k) => `${k},${y(draftRate(k).low)}`),
  ].join(" ");
  // Prompt lookup on file edits keeps 92–95% of its 7-token drafts.
  const lookup = {
    low: lookupKept.low * DRAFT_TOKENS,
    high: lookupKept.high * DRAFT_TOKENS,
  };
  const r0 = (v) => Math.round(v);
  const pct = (v) => Math.round(v * 100);
  const marked = [3, 4, 5, 7].map((k) => ({ k, ...draftRate(k) }));
</script>

<Fig
  headline={claim(breakEven, DRAFT_TOKENS)}
  source="oom-inference prompt lookup · Break-even from step times in ms"
>
  <div
    class="plot"
    role="img"
    aria-label={`Tokens per second against draft tokens kept. A draft step beats ${r0(ONE_TOKEN_RATE)} tok/s once it keeps ${breakEven.low.toFixed(1)} to ${breakEven.high} tokens. Prompt lookup on file edits keeps ${lookup.low.toFixed(1)} to ${lookup.high.toFixed(1)}.`}
  >
    <svg viewBox={`0 0 ${DRAFT_TOKENS} ${YMAX}`} preserveAspectRatio="none">
      <rect
        x={breakEven.low}
        width={breakEven.high - breakEven.low}
        height={YMAX}
        class="zone"
      />
      <rect
        x={lookup.low}
        width={lookup.high - lookup.low}
        height={YMAX}
        class="zone"
      />
      {#each [0, 20, 40, 60, 80] as v}
        <line x2={DRAFT_TOKENS} y1={y(v)} y2={y(v)} class="post-grid" />
      {/each}
      <polygon points={band} class="band" />
      <line
        x2={DRAFT_TOKENS}
        y1={y(ONE_TOKEN_RATE)}
        y2={y(ONE_TOKEN_RATE)}
        class="one"
      />
    </svg>
    {#each [0, 20, 40, 60, 80] as v}
      <span class="post-tick y" style={top(v)}>{v}</span>
    {/each}
    <span class="mark even" style={left(breakEven.low)}>break-even</span>
    <span
      class="mark kept"
      style={`width:${(lookup.high / DRAFT_TOKENS) * 100}%`}
    >
      lookup, file edits · {pct(lookupKept.low)}–{pct(lookupKept.high)}% kept
    </span>
    <span class="mark single" style={bottom(ONE_TOKEN_RATE)}>
      1 token per step · {r0(ONE_TOKEN_RATE)} tok/s
    </span>
    <span
      class="mark step"
      style={`width:${(5.5 / DRAFT_TOKENS) * 100}%;${bottom(draftRate(5.5).high)}`}
    >
      8-token draft step
    </span>
    {#each ks as k}
      <span class="post-tick x" style={left(k)}>{k}</span>
    {/each}
    <span class="post-tick axis">draft tokens kept of {DRAFT_TOKENS}</span>
    <span class="post-tick post-unit">tok/s</span>
  </div>

  <div class="values">
    {#each marked as m}
      <span>
        <span class="label">{m.k} of {DRAFT_TOKENS} kept</span><b>
          {r0(m.low)}–{r0(m.high)} tok/s
        </b>
      </span>
    {/each}
  </div>

  {#snippet note()}
    Arithmetic on measured step costs: {STEP_MS.low}–{STEP_MS.high} ms for 8 new tokens,
    about {ONE_TOKEN_MS} ms for one. Lookup, measured: file edits {lookupOutcome.edits}
    output, tests {lookupOutcome.tests}, prose {lookupOutcome.prose}. Catching
    the MTP head up after lookup steps raised its kept drafts from {catchUp.before}%
    to
    {catchUp.after}%.
  {/snippet}
</Fig>

<style>
  .plot {
    position: relative;
    height: 14rem;
    margin: 1.75rem 0.25rem 3rem 1.75rem;
    font: 0.875rem / 20px var(--font-ui);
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
    stroke-width: 1;
  }
  .zone {
    fill: var(--band);
  }
  .band {
    fill: var(--data-focal);
    fill-opacity: 0.08;
    stroke: var(--data-focal);
    stroke-width: 2;
  }
  .one {
    stroke: var(--ink);
    stroke-width: 1.5;
    stroke-dasharray: 5 3;
  }
  .plot span {
    position: absolute;
  }
  .mark {
    color: var(--ink);
  }
  .even {
    bottom: 0.15rem;
    padding-left: 0.3rem;
  }
  .kept {
    bottom: 100%;
    left: 0;
    text-align: right;
  }
  .single {
    left: 0.3rem;
    padding-bottom: 0.1rem;
  }
  .step {
    left: 0;
    padding-bottom: 0.4rem;
    text-align: right;
  }
  .post-tick {
    color: var(--ink-2);
  }
  .y {
    right: 100%;
    padding-right: 0.4rem;
    transform: translateY(-50%);
  }
  .x {
    top: 100%;
    padding-top: 0.2rem;
    transform: translateX(-50%);
  }
  .axis {
    top: calc(100% + 1.45rem);
    right: 0;
  }
  .post-unit {
    bottom: calc(100% + 0.6rem);
    left: -1.75rem;
  }
  .values {
    display: grid;
    grid-template-columns: repeat(4, minmax(0, 11rem));
    gap: 0.5rem 1rem;
    padding-top: 0.6rem;
    border-top: 1px solid var(--line);
    font: 0.875rem / 1.4 var(--font-ui);
  }
  .values > span {
    display: flex;
    flex-direction: column;
  }
  .label {
    color: var(--ink-2);
  }
  .values b {
    color: var(--ink);
    font-weight: 600;
    font-variant-numeric: tabular-nums;
  }
  @media (max-width: 600px) {
    .single {
      max-width: 7.25rem;
    }
    .values {
      grid-template-columns: 1fr 1fr;
    }
  }
</style>
