<script>
  import Fig from "./Fig.svelte";
  import { claim, expertPaths } from "./data.js";

  const max = Math.max(...expertPaths.map((p) => p.micros));
  const at = Object.fromEntries(expertPaths.map((p) => [p.key, p]));
</script>

<Fig
  headline={claim(expertPaths)}
  source="oom-inference host compute tests · Time per expert in µs"
>
  <svg
    role="img"
    aria-label={expertPaths.map((p) => `${p.label}: ${p.cost}`).join("; ")}
  >
    <g class="tier">
      <rect x="0" y="1" width="100%" height="64" />
      <text x="0" dx="12" y="27" class="title">VRAM · 24 GB</text>
      <text x="0" dx="12" y="50">dense weights · state · hot experts</text>
    </g>
    <g class="tier">
      <rect x="0" y="119" width="45%" height="64" />
      <text x="0" dx="12" y="145" class="title">PINNED RAM</text>
      <text x="0" dx="12" y="168">warm experts</text>
    </g>
    <g class="tier">
      <rect x="55%" y="119" width="45%" height="64" />
      <text x="55%" dx="12" y="145" class="title">CPU · 8 cores</text>
      <text x="55%" dx="12" y="168">computes host hits</text>
    </g>
    <g class="tier">
      <rect x="0" y="237" width="45%" height="64" />
      <text x="0" dx="12" y="263" class="title">NVMe</text>
      <text x="0" dx="12" y="286">every expert</text>
    </g>

    <g class="wires">
      <line x1="6%" x2="6%" y1="237" y2="183" />
      <line x1="6%" x2="6%" y1="119" y2="65" />
      <line x1="45%" x2="55%" y1="151" y2="151" />
      <line x1="61%" x2="61%" y1="119" y2="65" />
    </g>
    <text x="6%" dx="10" y="88" class="wire-label">copy 2.7 MB</text>
    <text x="6%" dx="10" y="106" class="wire-cost">{at.copy.cost}</text>
    <text x="6%" dx="10" y="206" class="wire-label">direct read</text>
    <text x="6%" dx="10" y="224" class="wire-cost">~0.45 ms, illustrative</text>
    <text x="61%" dx="10" y="88" class="wire-label">10 KB row</text>
    <text x="61%" dx="10" y="106" class="wire-cost">{at.cpu.cost}</text>
  </svg>

  <div class="ladder">
    {#each expertPaths as p}
      <div class="rung">
        <span class="name">
          {p.label}{p.illustrative ? " (illustrative)" : ""}
        </span>
        <span class="post-bar">
          <i
            class:illustrative={p.illustrative}
            style={`width:${Math.max(0.5, (p.micros / max) * 100)}%`}
          ></i>
        </span>
        <span class="post-value">{p.micros ? `${p.micros} µs` : "0"}</span>
      </div>
    {/each}
  </div>

  {#snippet note()}
    Running a host hit on the CPU applies to one-token decode. The NVMe row is
    arithmetic for a 2.7 MB read plus the copy, not an engine measurement.
  {/snippet}
</Fig>

<style>
  /* No viewBox: a box takes a share of the width, and a label its own size. */
  svg {
    display: block;
    width: 100%;
    max-width: 36rem;
    height: 302px;
    overflow: visible;
    font: 0.875rem var(--font-ui);
  }
  .tier rect {
    fill: none;
    stroke: var(--ink);
    stroke-width: 1.5;
  }
  text {
    fill: var(--ink);
  }
  .title,
  .wire-cost {
    font-weight: 600;
  }
  .wires line {
    stroke: var(--ink);
    stroke-width: 2;
  }
  .wire-label {
    fill: var(--ink-2);
  }
  .ladder {
    display: grid;
    gap: 0.5rem;
    margin-top: 1.5rem;
  }
  .rung {
    display: grid;
    grid-template-columns: 11rem minmax(0, 1fr) 4rem;
    gap: 0.75rem;
    align-items: center;
    color: var(--ink);
    font: 0.875rem / 1.35 var(--font-ui);
  }
  .post-bar i {
    display: block;
    box-sizing: border-box;
    height: 0.75rem;
    background: var(--color-context);
  }
  /* A hollow bar is arithmetic, not a measurement. */
  .post-bar i.illustrative {
    border: 1.5px solid var(--color-context);
    background: none;
  }
  .post-value {
    text-align: right;
    font-variant-numeric: tabular-nums;
  }
  @media (max-width: 600px) {
    .rung {
      grid-template-columns: 8.5rem minmax(0, 1fr) 3.25rem;
      gap: 0.5rem;
    }
  }
</style>
