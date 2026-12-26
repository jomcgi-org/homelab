<script>
  import DemoDisclosure from "./DemoDisclosure.svelte";
  import { incidentGraph, layoutIncidentGraph } from "./incident-graph.js";
  let {
    answer = "",
    finalAnswer = "",
    complete = false,
    sourceUrl = "",
    review = {},
    outputOpen = $bindable(true),
    landing = false,
  } = $props();
  let output = $state();
  let followOutput = $state(true);
  let previousLength = 0;
  $effect(() => {
    const length = answer.length;
    const expanded = outputOpen;
    if (length < previousLength) followOutput = true;
    previousLength = length;
    if (output && followOutput && expanded)
      output.scrollTop = output.scrollHeight;
  });
  function trackOutputScroll() {
    followOutput =
      output.scrollHeight - output.clientHeight - output.scrollTop < 24;
  }
  const instance = `incident-${Math.random().toString(36).slice(2)}`;
  let captured = $derived(incidentGraph(answer, complete));
  // Keep the captured response intact; use verified page links and relationship types in the view.
  let graph = $derived({
    summary: captured.summary,
    nodes: captured.nodes.map((item) => ({ ...item, ...review[item.id] })),
    edges: captured.edges.map((item) => ({ ...item, ...review[item.id] })),
  });
  let layout = $derived(layoutIncidentGraph(incidentGraph(finalAnswer, true)));
  let detailStatements = $derived(
    (() => {
      const final = incidentGraph(finalAnswer, true);
      return [final.summary, ...final.nodes, ...final.edges]
        .filter(Boolean)
        .map((item) => ({ ...item, ...review[item.id] }));
    })(),
  );
  let selected = $state(null);
  let active = $derived(
    [...graph.nodes, ...graph.edges].find((item) => item.id === selected) ??
      graph.summary ??
      graph.edges.find((edge) => edge.kind === "failure") ??
      graph.nodes[0],
  );
  function path(edge, index) {
    const from = layout.nodes.find((n) => n.id === edge.from);
    const to = layout.nodes.find((n) => n.id === edge.to);
    if (!from || !to) return "";
    const down = to.y > from.y;
    if (from.x === to.x) {
      const x = from.x + 105;
      return `M${x},${from.y + (down ? 62 : 0)} L${x},${to.y + (down ? 0 : 62)}`;
    }
    const right = to.x > from.x;
    const x1 = from.x + (right ? 210 : 0);
    const x2 = to.x + (right ? 0 : 210);
    const y1 = from.y + 31;
    const y2 = to.y + 31;
    const direction = right ? 1 : -1;
    if (y1 === y2 && Math.abs(to.x - from.x) === 280) {
      return `M${x1},${y1} L${x2},${y2}`;
    }
    const points =
      Math.abs(to.x - from.x) > 280
        ? [
            [x1, y1],
            [x1 + direction * 24, y1],
            // Long edges cross in the band between the lane labels and the
            // first row of nodes (see layoutIncidentGraph), not on the labels.
            [x1 + direction * 24, 66 - (index % 3) * 6],
            [x2 - direction * 24, 66 - (index % 3) * 6],
            [x2 - direction * 24, y2],
            [x2, y2],
          ]
        : [
            [x1, y1],
            [(x1 + x2) / 2 + direction * 12, y1],
            [(x1 + x2) / 2 + direction * 12, y2],
            [x2, y2],
          ];
    let result = `M${points[0].join(",")}`;
    for (let i = 1; i < points.length - 1; i++) {
      const previous = points[i - 1],
        current = points[i],
        next = points[i + 1];
      const distance = (a, b) => Math.hypot(a[0] - b[0], a[1] - b[1]);
      const before = distance(previous, current),
        after = distance(current, next);
      const radius = Math.min(7, before / 2, after / 2);
      const entry = current.map(
        (v, axis) => v + ((previous[axis] - v) * radius) / before,
      );
      const exit = current.map(
        (v, axis) => v + ((next[axis] - v) * radius) / after,
      );
      result += ` L${entry.join(",")} Q${current.join(",")} ${exit.join(",")}`;
    }
    return `${result} L${points.at(-1).join(",")}`;
  }
  // The failed path is the focus of the graph. Each other mark is ink: feedback
  // has a dashed line, and the role of a node is a word.
  const tone = (edge) => (edge.kind === "failure" ? "focal" : "ink");
  // The failed path comes last, so its lines and their tap areas stand on top.
  let drawn = $derived(
    graph.edges
      .map((edge, index) => ({ edge, index }))
      .sort(
        (a, b) =>
          Number(a.edge.kind === "failure") - Number(b.edge.kind === "failure"),
      ),
  );
  const choose = (item) => (selected = selected === item.id ? null : item.id);
</script>

<div class="incident-graph" class:landing>
  <!-- svelte-ignore a11y_no_noninteractive_tabindex (Keyboard users can scroll the graph.) -->
  <div
    class="graph-scroll"
    tabindex="0"
    role="group"
    aria-label="Control graph"
  >
    <div class="graph-canvas">
      <div class="boundaries" aria-hidden="true">
        <span>Evaluation</span><span>Shared infrastructure</span><span>
          External systems
        </span>
      </div>
      <svg
        viewBox={`0 0 840 ${layout.height}`}
        role="group"
        aria-label="Incident control actions, feedback and failed boundaries"
      >
        <defs>
          {#each ["ink", "focal"] as color}<marker
              id={`${instance}-${color}`}
              viewBox="0 0 10 10"
              refX="9"
              refY="5"
              markerUnits="userSpaceOnUse"
              markerWidth="10"
              markerHeight="10"
              orient="auto"
            >
              <path d="M0 0 L10 5 L0 10 z" class={`arrow tone-${color}`} />
            </marker>{/each}
        </defs>
        {#each drawn as { edge, index } (edge.id)}
          <g
            class={`connection tone-${tone(edge)}`}
            class:chosen={active?.id === edge.id ||
              (active?.type === "summary" && edge.kind === "failure")}
          >
            <path
              class="post-edge"
              class:feedback={edge.kind === "feedback"}
              d={path(edge, index)}
              marker-end={`url(#${instance}-${tone(edge)})`}
            />
            <path
              class="edge-hit"
              d={path(edge, index)}
              role="button"
              tabindex="0"
              aria-label={`${edge.label}: ${edge.detail}`}
              aria-pressed={active?.id === edge.id}
              onclick={() => choose(edge)}
              onkeydown={(e) => {
                if (e.key === "Enter" || e.key === " ") {
                  e.preventDefault();
                  choose(edge);
                }
              }}
            />
          </g>
        {/each}
        {#each layout.nodes as node (node.id)}
          {#if graph.nodes.some((n) => n.id === node.id)}
            <foreignObject x={node.x} y={node.y} width="210" height="62">
              <button
                class="graph-node"
                class:chosen={active?.id === node.id ||
                  active?.from === node.id ||
                  active?.to === node.id}
                onclick={() => choose(node)}
                aria-pressed={active?.id === node.id}
              >
                <span class="role">{node.role}</span><strong>
                  {node.label}
                </strong>
              </button>
            </foreignObject>
          {/if}
        {/each}
      </svg>
      <p class="interaction-hint">↗ Click a node or arrow to explore</p>
    </div>
  </div>
  <div class="inspector">
    <div class="graph-detail" aria-live="polite">
      <div class="detail-copy">
        <p class:takeaway={active?.type === "summary"}>
          {active?.detail ?? "Building the control graph…"}
        </p>
        <div class="detail-reserve" aria-hidden="true">
          {#each detailStatements as item (item.id)}<p>{item.detail}</p>{/each}
        </div>
      </div>
      <div class="detail-source">
        {#if active}<a
            href={`${sourceUrl}#page=${active.pages[0]}`}
            target="_blank"
            rel="noreferrer"
          >
            {active.basis === "inferred" ? "Analysis · " : ""}Report p. {active.pages.join(
              ", ",
            )}
          </a>{/if}
      </div>
    </div>

    <DemoDisclosure
      class="model-output"
      label="Model output"
      bind:open={outputOpen}
    >
      <!-- svelte-ignore a11y_no_noninteractive_tabindex (Keyboard users can scroll the output.) -->
      <pre
        bind:this={output}
        onscroll={trackOutputScroll}
        tabindex="0"
        role="region"
        aria-label="Streaming model output"><code
          >{answer}{#if !complete}<span class="stream-cursor" aria-hidden="true"
            ></span>{/if}</code
        ></pre>
    </DemoDisclosure>
  </div>
</div>

<style>
  .incident-graph {
    min-width: 0;
  }
  .inspector {
    min-width: 0;
  }
  @media (min-width: 1000px) {
    .landing {
      display: grid;
      grid-template-columns: minmax(640px, 1.8fr) minmax(16rem, 1fr);
      gap: 1.5rem;
      align-items: start;
    }
    .landing .graph-detail {
      border-top: 0;
      padding-top: 1rem;
    }
    .landing pre {
      height: 10rem;
    }
  }
  @media (max-width: 999px) {
    .landing .graph-detail {
      padding-block: 0.5rem;
    }
    .landing .graph-detail p {
      font-size: 0.875rem;
      line-height: 1.4;
    }
  }
  .graph-scroll {
    overflow-x: auto;
    overscroll-behavior-x: contain;
    scrollbar-width: thin;
    scrollbar-color: var(--color-text-accent) var(--color-border);
  }
  .graph-scroll::-webkit-scrollbar {
    height: 7px;
  }
  .graph-scroll::-webkit-scrollbar-thumb {
    background: var(--color-text-accent);
  }
  /* The drawing has a width of 840 units, so one unit is 0.762px here. A page
     that is narrower scrolls it sideways. */
  .graph-canvas {
    position: relative;
    width: 640px;
  }
  .interaction-hint {
    position: absolute;
    bottom: 10px;
    left: 23px;
    margin: 0;
    color: var(--color-text-accent);
    font: 0.875rem var(--font-family-body);
  }
  .boundaries {
    position: absolute;
    inset: 0;
    display: grid;
    grid-template-columns: repeat(3, 1fr);
    pointer-events: none;
  }
  .boundaries span {
    border-right: 1px dashed var(--color-border);
    padding: 12px 23px;
    color: var(--color-text-secondary);
    font: 0.875rem / 1.3 var(--font-family-body);
  }
  .boundaries span:last-child {
    border: 0;
  }
  svg {
    display: block;
    width: 100%;
    height: auto;
    overflow: visible;
  }
  .post-edge {
    fill: none;
    stroke: currentColor;
    stroke-width: 2;
    opacity: 0.6;
    transition: opacity 150ms ease;
    animation: connect 0.4s ease-out;
  }
  .feedback {
    stroke-dasharray: 5 5;
  }
  .tone-focal .post-edge {
    stroke-width: 4;
    opacity: 1;
  }
  .edge-hit {
    fill: none;
    stroke: transparent;
    stroke-width: 16;
    cursor: pointer;
    outline: none;
  }
  /* A finger gets 44px. */
  @media (max-width: 40rem), (pointer: coarse) {
    .edge-hit {
      stroke-width: 58;
    }
    .detail-source a {
      display: inline-flex;
      align-items: center;
      min-width: 2.75rem;
      min-height: 2.75rem;
    }
  }
  .connection:has(.edge-hit:focus-visible) .post-edge {
    stroke: var(--color-text-primary);
  }
  .connection:has(.edge-hit:hover) .post-edge,
  .connection:focus-within .post-edge,
  .connection.chosen .post-edge {
    opacity: 1;
  }
  .graph-node {
    width: 100%;
    height: 100%;
    box-sizing: border-box;
    padding: 3px 8px;
    display: flex;
    flex-direction: column;
    gap: 1px;
    /* 14px on the screen. */
    font: 18.4px var(--font-family-body);
    text-align: left;
    background: var(--color-background-surface);
    color: var(--color-text-primary);
    border: 1px solid currentColor;
    cursor: pointer;
    transition: background-color 150ms ease;
    animation: arrive 0.3s ease-out;
  }
  .graph-node:hover,
  .graph-node.chosen {
    background: var(--color-background-muted);
  }
  .role {
    line-height: 1.1;
    color: var(--color-text-secondary);
  }
  .graph-node strong {
    font-size: inherit;
    line-height: 1.2;
    font-weight: 500;
  }
  button:focus-visible,
  .graph-scroll:focus-visible {
    outline: 2px solid var(--color-text-accent);
    outline-offset: 3px;
  }
  .graph-detail {
    border-top: 1px solid var(--color-border);
    padding: 0.75rem 0;
  }
  .detail-copy,
  .detail-reserve {
    display: grid;
  }
  .detail-copy > p,
  .detail-reserve,
  .detail-reserve p {
    grid-area: 1 / 1;
  }
  .detail-reserve {
    visibility: hidden;
    pointer-events: none;
  }
  .graph-detail p {
    margin: 0;
    font-size: 0.95rem;
    line-height: 1.5;
  }
  .detail-source {
    min-height: 1rem;
    margin-top: 0.35rem;
  }
  .detail-source a {
    font: 0.875rem var(--font-family-body);
    color: var(--color-text-secondary);
  }
  pre {
    height: 5rem;
    box-sizing: border-box;
    margin: 0.5rem 0 0;
    padding: 0.5rem;
    border: 1px solid var(--color-border);
    background: var(--color-background-muted);
    color: var(--color-text-secondary);
    font: 0.875rem/1.5 var(--font-family-code);
    white-space: pre-wrap;
    overflow-wrap: anywhere;
    overflow: auto;
    scrollbar-width: thin;
  }
  pre:focus-visible {
    outline: 2px solid var(--color-text-accent);
    outline-offset: 2px;
  }
  code {
    font: inherit;
  }
  .stream-cursor {
    display: inline-block;
    height: 1em;
    margin-left: 2px;
    border-left: 2px solid var(--color-text-accent);
    vertical-align: -0.1em;
  }
  @keyframes arrive {
    from {
      opacity: 0;
      transform: translateY(4px);
    }
    to {
      opacity: 1;
      transform: translateY(0);
    }
  }
  @keyframes connect {
    from {
      opacity: 0;
    }
  }
  @media (prefers-reduced-motion: reduce) {
    .post-edge,
    .graph-node {
      transition: none;
    }
    .post-edge,
    .graph-node {
      animation: none;
    }
  }
  .tone-ink {
    color: var(--color-text-primary);
  }
  .tone-focal {
    color: var(--data-focal);
  }
  .arrow {
    fill: currentColor;
  }
  .graph-node strong {
    color: var(--color-text-primary);
  }
</style>
