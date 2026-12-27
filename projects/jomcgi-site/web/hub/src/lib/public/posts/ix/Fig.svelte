<script>
  // Frame shared by the post's figures. It has the look of the Figure of the
  // package: the claim, the chart, and its note and source, with no
  // card. Figures use div and span only: the post's p, ul, li and table rules
  // outrank component-scoped styles.
  //
  // The page renders each figure once, on the server, so no figure can measure
  // its width. A chart draws its marks in an SVG that stretches, and its labels
  // are HTML, so a label is 14px on each screen.
  let { headline, source, children, note } = $props();
</script>

<figure class="fig ix">
  <figcaption>{headline}</figcaption>
  <div class="ix-body">{@render children()}</div>
  {#if note}<div class="ix-note">{@render note()}</div>{/if}
  <div class="ix-source">Source · {source} · Post of 1 Sep 2026</div>
</figure>

<style>
  .ix-body {
    display: flow-root;
    min-width: 0;
  }
  .ix-note {
    max-width: 34rem;
  }
  .ix-note,
  .ix-source {
    margin-top: 0.75rem;
    color: var(--ink-2);
    font: 0.875rem / 1.45 var(--font-ui);
    text-wrap: pretty;
  }
</style>
