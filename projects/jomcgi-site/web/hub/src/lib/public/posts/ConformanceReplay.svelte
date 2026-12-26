<script>
  import recording from "./conformance-replay.json";

  // The figure is the system: the runner drives the control plane, the
  // control plane primes and destroys VMs on the brick over gRPC, and every
  // move it makes is a record in the trace store. Play animates the same
  // drawing with a recorded run.
  //
  // Step time, not wall time: state changes sit one unit apart and every
  // other record is placed proportionally between the state changes it
  // fell between. The order is the real run's; the spacing is not, so the
  // 36 s of heartbeats while a session slept is one step like any other.
  const STEP = 1000;
  const isState = (e) =>
    e.action !== "recv_status" && e.action !== "checkpoint";
  const anchors = [
    0,
    ...recording.events.filter(isState).map((e) => e.at),
    recording.durationMs,
  ];
  function stepTime(ms) {
    let i = 0;
    while (i < anchors.length - 2 && ms > anchors[i + 1]) i++;
    const a = anchors[i];
    const b = anchors[i + 1];
    return (i + (b > a ? (ms - a) / (b - a) : 0)) * STEP;
  }
  const events = recording.events.map((e, i) => ({
    ...e,
    i,
    at: stepTime(e.at),
  }));
  const duration = (anchors.length - 1) * STEP;
  const stateTimes = events.filter(isState).map((e) => e.at);
  // Short names for the drawing; the recording keeps the runner's own titles.
  const names = {
    S1: "clones over vsock",
    S2: "sleep and relight",
    S3: "second session",
    S4: "invariants",
    S5: "guest round trip",
  };
  let wall = 0;
  const scenarios = recording.scenarios.map((s, i) => {
    const from = wall;
    wall += s.ms;
    return {
      id: s.id,
      n: i + 1,
      title: names[s.id] ?? s.title,
      from: stepTime(from),
      to: stepTime(Math.min(wall, recording.durationMs)),
    };
  });
  const RATE = 1.4;
  const FLIGHT = 650;

  // VM slots on the brick as state segments.
  const nextState = {
    prime: "primed",
    dispatch_miss: "running",
    succeed: "finished",
    begin_destroy: "destroying",
    confirm_destroy: "destroyed",
  };
  const vms = (() => {
    const byId = new Map();
    for (const e of events) {
      const id = e.vars.vm;
      if (!id || !nextState[e.action]) continue;
      let vm = byId.get(id);
      if (!vm) {
        vm = { id, role: recording.roles?.[id] ?? id, segments: [] };
        byId.set(id, vm);
      }
      const last = vm.segments.at(-1);
      if (last && last.to == null) last.to = e.at;
      vm.segments.push({ from: e.at, to: null, state: nextState[e.action] });
    }
    return [...byId.values()];
  })();

  // Edge endpoints in drawing units, and which edge a record travels.
  const P = {
    runner: [232, 100],
    cpIn: [290, 100],
    cpOut: [490, 92],
    brickIn: [548, 92],
    brickOut: [548, 112],
    cpBack: [490, 112],
    writer: [390, 196],
    store: [390, 276],
  };
  const toBrick = new Set(["prime", "dispatch_miss", "begin_destroy"]);
  const fromBrick = new Set(["succeed", "confirm_destroy"]);
  const route = (e) =>
    fromBrick.has(e.action)
      ? [P.brickOut, P.cpBack]
      : toBrick.has(e.action)
        ? [P.cpOut, P.brickIn]
        : null;

  // The rules this run exercises, each with the records that establish it
  // and one sentence on why those records satisfy it.
  const evidence = {
    no_double_assign: {
      actions: ["dispatch_miss"],
      why: "Each dispatch names a different VM, so no VM was handed to two tasks.",
    },
    dispatch_provenance: {
      actions: ["dispatch_miss"],
      why: "Each dispatch says where its VM came from: a miss, freshly primed for it.",
    },
    prime_before_checkpoint: {
      actions: ["prime", "checkpoint"],
      why: "Every VM the eleven checkpoints list was primed earlier in the trace.",
    },
    destroy_intent_precedes_record: {
      actions: ["begin_destroy", "confirm_destroy"],
      why: "Both destroy intents are recorded before their confirmations arrive from the node.",
    },
    no_destroy_before_confirm: {
      actions: ["begin_destroy", "confirm_destroy"],
      why: "Both destroyed records come after the node confirmed that VM's teardown; nothing was marked gone on a guess.",
    },
    inventory_reconciled: {
      actions: ["checkpoint"],
      why: "At every checkpoint the VMs the node reports live are the VMs the control plane knows.",
    },
  };
  const shown = recording.invariants.filter(
    (inv) => events.at(-1).verdicts[inv.key][1] > 0 && evidence[inv.key],
  );
  const traceRows = [
    ["state changes", isState],
    ["checkpoints", (e) => e.action === "checkpoint"],
  ];
  const describe = (e) => {
    const v = e.vars;
    const vm = recording.roles?.[v.vm] ?? v.vm;
    switch (e.action) {
      case "prime":
        return `${vm} is booted and waiting`;
      case "dispatch_miss":
        return `a task is dispatched to ${vm}`;
      case "succeed":
        return `the task on ${vm} finishes`;
      case "begin_destroy":
        return `the control plane records that it intends to destroy ${vm}`;
      case "confirm_destroy":
        return `the node confirms ${vm} is gone`;
      case "checkpoint":
        return `checkpoint: the node reports ${v.live_vms} live VM${v.live_vms === 1 ? "" : "s"}, the control plane knows ${v.known}`;
      default:
        return "node heartbeat";
    }
  };

  let position = $state(0);
  let playing = $state(false);
  let selected = $state(null);
  let complete = $derived(position >= duration);
  let seen = $derived(events.filter((e) => e.at <= position).length);
  let current = $derived(seen ? events[seen - 1] : null);
  let verdicts = $derived((current ?? events[0]).verdicts);
  let chapter = $derived(
    scenarios.findLast((s) => position >= s.from) ?? scenarios[0],
  );
  let focus = $derived(selected ? evidence[selected] : null);
  let evidenceActions = $derived(new Set(focus?.actions ?? []));
  let evidenceVms = $derived(
    new Set(
      focus
        ? events
            .filter((e) => evidenceActions.has(e.action) && e.vars.vm)
            .map((e) => e.vars.vm)
        : [],
    ),
  );
  let dots = $derived.by(() => {
    if (complete) return [];
    const out = [];
    for (const e of events) {
      if (e.action === "recv_status") continue;
      const f = (position - e.at) / FLIGHT;
      if (f < 0 || f > 1) continue;
      const r = route(e);
      if (r) out.push({ path: r, f, small: false });
      out.push({
        path: [P.writer, P.store],
        f,
        small: e.action === "checkpoint",
      });
    }
    for (const s of scenarios) {
      const f = (position - s.from) / FLIGHT;
      if (f >= 0 && f <= 1)
        out.push({ path: [P.runner, P.cpIn], f, small: false });
    }
    return out;
  });
  const slotState = (vm) =>
    vm.segments.findLast((g) => g.from <= position)?.state ?? null;

  // Starting a play brings the whole figure onto the screen first, so the
  // run is watched in one place rather than scrolled after.
  let root;
  function toggle() {
    if (complete) position = 0;
    playing = !playing;
    if (playing && root?.scrollIntoView) {
      const reduce = window.matchMedia?.(
        "(prefers-reduced-motion: reduce)",
      )?.matches;
      root.scrollIntoView({
        behavior: reduce ? "auto" : "smooth",
        block: "start",
      });
    }
  }
  function seekTo(ms) {
    playing = false;
    position = Math.max(0, Math.min(duration, ms));
  }
  // Arrow keys step between state changes, not through the 10 ms grid.
  function onKey(event) {
    const dir =
      event.key === "ArrowRight" || event.key === "ArrowUp"
        ? 1
        : event.key === "ArrowLeft" || event.key === "ArrowDown"
          ? -1
          : 0;
    if (!dir) return;
    event.preventDefault();
    const next =
      dir > 0
        ? (stateTimes.find((t) => t > position + 1) ?? duration)
        : (stateTimes.findLast((t) => t < position - 1) ?? 0);
    seekTo(next);
  }
  // The trace rows are the scrub surface: drag across them. The playhead is
  // placed from the measured track box, so it lines up with the marks at any
  // width.
  let track;
  function scrubAt(event) {
    const box = track.getBoundingClientRect();
    seekTo(((event.clientX - box.left) / box.width) * duration);
  }
  function onPointer(event) {
    if (event.type === "pointerdown") {
      event.currentTarget.setPointerCapture(event.pointerId);
      scrubAt(event);
    } else if (event.buttons & 1) scrubAt(event);
  }
  function pick(key) {
    selected = selected === key ? null : key;
  }
  $effect(() => {
    if (!playing) return;
    let previous = performance.now();
    const timer = setInterval(() => {
      const now = performance.now();
      position = Math.min(duration, position + (now - previous) * RATE);
      previous = now;
      if (position >= duration) playing = false;
    }, 40);
    return () => clearInterval(timer);
  });
</script>

<section
  class="replay"
  class:focused={!!focus}
  bind:this={root}
  aria-label="Trace conformance test, one recorded run"
>
  <div class="cap">
    <span class="figlabel"><b>Fig. 1</b> Trace conformance test</span>
    <span class="chapter" aria-live="polite">
      {#if complete}
        {events.length} records replayed, all {shown.length} rules passed
      {:else if seen}
        {chapter.n}. {chapter.title}
        <span class="post-count">record {seen} of {events.length}</span>
      {/if}
    </span>
    <span class="controls">
      <button
        type="button"
        onclick={toggle}
        onpointerdown={(event) =>
          (event.currentTarget.dataset.pointer = "true")}
        onkeydown={(event) => delete event.currentTarget.dataset.pointer}
        onblur={(event) => delete event.currentTarget.dataset.pointer}
      >
        {playing ? "Pause" : complete ? "Replay" : "Play"}
      </button>
      <label class="post-scrub">
        <span class="sr-only">Position in the run</span><input
          type="range"
          min="0"
          max={duration}
          step="10"
          bind:value={position}
          oninput={() => (playing = false)}
          onkeydown={onKey}
          aria-valuetext={seen
            ? `record ${seen} of ${events.length}`
            : "before the first record"}
        />
      </label>
    </span>
  </div>
  <p class="sr-only" aria-live="polite">
    {current ? describe(current) : "Nothing recorded yet."}
  </p>

  <div class="topo">
    <svg
      viewBox="0 0 780 370"
      role="group"
      aria-label="The runner drives the control plane; the control plane primes and destroys VMs on the brick over gRPC; every move is a trace record"
    >
      <defs>
        <marker
          id="cr-ah"
          viewBox="0 0 8 8"
          refX="7"
          refY="4"
          markerWidth="7"
          markerHeight="7"
          orient="auto"
        >
          <path d="M0,0 L8,4 L0,8 z" fill="currentColor" />
        </marker>
      </defs>
      <g class="pod dim">
        <rect x="16" y="20" width="216" height="330" />
        <line x1="16" y1="46" x2="232" y2="46" />
        <text class="t" x="26" y="38">RUNNER</text>
        <text class="sub" x="86" y="38">scenario tests</text>
        {#each scenarios as s (s.id)}
          {@const y = 72 + (s.n - 1) * 58}
          <!-- svelte-ignore a11y_no_static_element_interactions -->
          <g
            class="sc"
            class:on={position >= s.from && position < s.to}
            class:done={position >= s.to}
            role="button"
            tabindex="0"
            onclick={() => seekTo(s.from + 1)}
            onkeydown={(event) => {
              if (event.key === "Enter" || event.key === " ") {
                event.preventDefault();
                seekTo(s.from + 1);
              }
            }}
          >
            <rect x="17" y={y - 18} width="214" height="56" />
            {#if s.n < scenarios.length}<line
                x1="16"
                y1={y + 38}
                x2="232"
                y2={y + 38}
              />{/if}
            <text class="id" x="26" y={y + 11}>{s.n}</text>
            <text x="48" y={y + 11}>{s.title}</text>
            <text class="ok" x="222" y={y + 11} text-anchor="end">
              {position >= s.to ? "✓" : ""}
            </text>
          </g>
        {/each}
      </g>
      <g class="pod dim">
        <rect x="290" y="20" width="200" height="176" />
        <line x1="290" y1="46" x2="490" y2="46" />
        <text class="t" x="300" y="38">CONTROL PLANE</text>
        <text class="post-row" x="300" y="74">dispatcher</text>
        <text class="post-row" x="300" y="96">session manager</text>
        <text class="post-row" x="300" y="118">node registry</text>
        <line x1="290" y1="136" x2="490" y2="136" />
        <text class="post-row" x="300" y="160">SpecTrace writer</text>
        <text class="sub" x="300" y="180">one record per action</text>
      </g>
      <g class="pod dim">
        <rect x="290" y="276" width="200" height="74" />
        <line x1="290" y1="302" x2="490" y2="302" />
        <text class="t" x="300" y="294">TRACE store</text>
        <text class="big" x="300" y="336">
          {seen} record{seen === 1 ? "" : "s"}
        </text>
      </g>
      <g class="pod">
        <rect x="548" y="20" width="216" height="330" />
        <line x1="548" y1="46" x2="764" y2="46" />
        <text class="t" x="558" y="38">BRICK</text>
        <text class="sub" x="606" y="38">noded + Firecracker</text>
        {#each vms as vm, i (vm.id)}
          {@const x = 560 + (i % 2) * 98}
          {@const y = 64 + Math.floor(i / 2) * 92}
          {@const state = slotState(vm)}
          <g class="slot" class:lit={evidenceVms.has(vm.id)} data-state={state}>
            <rect {x} {y} width="94" height="72" rx="3" />
            <text x={x + 10} y={y + 26}>{vm.role}</text>
            <text class="st" x={x + 10} y={y + 50}>{state ?? ""}</text>
          </g>
        {/each}
      </g>
      <g class="post-edge dim">
        <line x1="232" y1="100" x2="290" y2="100" marker-end="url(#cr-ah)" />
        <text class="lbl" x="261" y="90" text-anchor="middle">HTTP</text>
        <line x1="490" y1="92" x2="548" y2="92" marker-end="url(#cr-ah)" />
        <line x1="548" y1="112" x2="490" y2="112" marker-end="url(#cr-ah)" />
        <text class="lbl" x="519" y="82" text-anchor="middle">gRPC</text>
        <line x1="390" y1="196" x2="390" y2="276" marker-end="url(#cr-ah)" />
        <text class="lbl" x="400" y="240">records</text>
      </g>
      <g class="dots" aria-hidden="true">
        {#each dots as d}
          <circle
            class:small={d.small}
            cx={d.path[0][0] + (d.path[1][0] - d.path[0][0]) * d.f}
            cy={d.path[0][1] + (d.path[1][1] - d.path[0][1]) * d.f}
            r={d.small ? 2.5 : 4}
          />
        {/each}
      </g>
    </svg>
  </div>

  <div class="part trace">
    <header>
      <span>Trace</span><small>records exported by the control plane</small>
      <small class="hint">drag the rows to scrub, arrow keys step</small>
    </header>
    <!-- svelte-ignore a11y_no_static_element_interactions -->
    <div
      class="post-rows"
      bind:this={track}
      onpointerdown={onPointer}
      onpointermove={onPointer}
    >
      {#each traceRows as [label, pick], r (label)}
        <div class="trow">
          <span class="label">{label}</span>
          <svg
            class="track"
            viewBox="0 0 1000 20"
            preserveAspectRatio="none"
            aria-hidden="true"
          >
            {#if r === 0}<rect
                class="playhead"
                x={(1000 * position) / duration}
                y="0"
                width="2"
                height="20"
              />{/if}
            {#each events as e (e.seq)}
              {#if pick(e)}
                <rect
                  class:seen={e.i < seen}
                  class:cur={e.i === seen - 1}
                  class:lit={evidenceActions.has(e.action)}
                  x={(1000 * e.at) / duration}
                  y="0"
                  width="4"
                  height="20"
                />
              {/if}
            {/each}
          </svg>
        </div>
      {/each}
    </div>
  </div>

  <div class="part check">
    <header>
      <span>Compliance</span><small>
        do record sequences conform to our TLA+ spec
      </small>
      <span class="verdict" role="status">
        {#if complete}verdict: <strong data-verdict={recording.suiteVerdict}>
            {recording.suiteVerdict}
          </strong>{/if}
      </span>
    </header>
    <div class="cells">
      {#each shown as inv (inv.key)}
        {@const [verdict, coverage] = verdicts[inv.key]}
        {@const state = verdict === "vacuous" ? "waiting" : verdict}
        <button
          type="button"
          class="cell"
          data-verdict={state}
          aria-pressed={selected === inv.key}
          onclick={() => pick(inv.key)}
        >
          <span class="mark" aria-hidden="true"></span>
          <span class="n">{inv.name}</span>
          <span class="v">
            {state === "pass" ? `${coverage} checked` : state}
          </span>
        </button>
      {/each}
    </div>
    {#if focus}
      <p class="post-why">{focus.why}</p>
    {/if}
  </div>
</section>

<style>
  .replay {
    scroll-margin-top: 1rem;
    /* The vivid tier tones the rest of the site charts with: blue for what
       moves, green for done and passing, amber for a destroy under way. */

    margin: 1.2rem 0 0;
    min-width: 0;
    color: var(--color-text-primary);
    font-family: var(--font-family-body);
    border-top: 1px solid var(--color-border-emphasized);
  }
  .cap {
    display: grid;
    grid-template-columns: auto minmax(0, 1fr) auto;
    align-items: center;
    gap: 1rem;
    padding: 0.5rem 1rem;
    border-bottom: 1px solid var(--color-border);
    font: 0.7rem var(--font-family-code);
  }
  .cap b {
    font-weight: 600;
  }
  .chapter {
    min-width: 0;
    overflow: hidden;
    white-space: nowrap;
    text-overflow: ellipsis;
    color: var(--color-text-secondary);
  }
  .chapter .post-count {
    margin-left: 0.6rem;
    color: var(--color-text-secondary);
  }
  .controls {
    display: flex;
    align-items: center;
    gap: 0.6rem;
  }
  button {
    font: inherit;
    color: var(--color-text-primary);
    background: var(--color-background-surface);
    border: 1px solid var(--color-border-emphasized);
    padding: 0.3rem 0.6rem;
    border-radius: 2px;
    cursor: pointer;
  }
  .controls :global(button[data-pointer]:focus) {
    outline: none;
  }
  button:focus-visible,
  input:focus-visible,
  .sc:focus-visible {
    outline: 2px solid var(--color-text-accent);
    outline-offset: 2px;
  }
  .post-scrub input {
    width: 9rem;
    margin: 0;
    accent-color: var(--color-text-accent);
  }
  .topo {
    padding: 1rem 1rem 0.8rem;
    border-bottom: 1px solid var(--color-border-emphasized);
    overflow-x: auto;
  }
  /* Capped by viewport height so the drawing, the trace and the rules fit
     one screen while the run plays. */
  .topo svg {
    display: block;
    width: 100%;
    min-width: 40rem;
    max-height: 46vh;
    height: auto;
    margin: 0 auto;
    color: var(--color-text-primary);
  }
  .pod rect {
    fill: var(--color-background-surface);
    stroke: currentColor;
    stroke-width: 1.25;
  }
  .pod line {
    stroke: currentColor;
    stroke-width: 1.25;
  }
  .pod text {
    font-family: var(--font-family-code);
    font-size: 12px;
    fill: currentColor;
  }
  .pod .sub,
  .pod .post-row {
    fill: var(--color-text-secondary);
  }
  .pod .t {
    font-weight: 600;
    letter-spacing: 0.03em;
  }
  .pod .big {
    font-size: 18px;
    font-weight: 600;
  }
  .post-edge line {
    stroke: currentColor;
    stroke-width: 1;
  }
  .post-edge .lbl {
    font-family: var(--font-family-code);
    font-size: 11px;
    fill: var(--color-text-secondary);
  }
  .sc {
    cursor: pointer;
  }
  .sc text {
    fill: var(--color-text-secondary);
  }
  .sc .id {
    font-weight: 600;
  }
  .sc.on text,
  .sc.done text {
    fill: var(--color-text-primary);
  }
  .sc rect {
    fill: transparent;
    stroke: none;
    transition: fill 200ms ease;
  }
  .sc:hover rect {
    fill: var(--color-background-muted);
  }
  .sc.on rect {
    fill: var(--color-background-muted);
  }
  .sc line {
    stroke: var(--color-border);
    stroke-width: 1;
  }
  .sc .ok {
    fill: var(--color-blog-success);
  }
  .slot rect {
    fill: var(--color-background-muted);
    stroke: var(--color-text-secondary);
    stroke-width: 1;
    stroke-dasharray: 4 3;
    transition:
      fill 240ms ease,
      stroke 240ms ease,
      opacity 240ms ease;
  }
  .slot text {
    font-size: 11.5px;
    fill: var(--color-text-secondary);
  }
  .slot .st {
    font-size: 10.5px;
  }
  .slot[data-state] text {
    fill: var(--color-text-primary);
  }
  .slot[data-state] .st {
    fill: var(--color-text-secondary);
  }
  .slot[data-state="primed"] rect {
    stroke: var(--color-text-secondary);
    stroke-dasharray: none;
  }
  .slot[data-state="running"] rect {
    fill: var(--color-background-muted);
    stroke: var(--color-text-accent);
    stroke-width: 2;
    stroke-dasharray: none;
  }
  .slot[data-state="finished"] rect {
    fill: var(--color-background-muted);
    stroke: var(--color-blog-success);
    stroke-dasharray: none;
  }
  .slot[data-state="destroying"] rect {
    fill: var(--color-background-muted);
    stroke: var(--color-blog-warning);
    stroke-width: 2;
    stroke-dasharray: none;
  }
  .slot[data-state="destroyed"] rect {
    fill: transparent;
  }
  .slot[data-state="destroyed"] text {
    fill: var(--color-text-secondary);
  }
  .dots circle {
    fill: var(--color-text-accent);
  }
  .dots circle.small {
    fill: var(--color-text-secondary);
  }
  /* A selected rule: its evidence stays lit, the rest of the drawing steps
     back. */
  .focused .dim,
  .focused .slot:not(.lit),
  .focused .dots {
    opacity: 0.3;
  }
  .focused .slot.lit rect {
    stroke: var(--color-text-accent);
    stroke-width: 2;
    stroke-dasharray: none;
  }
  .part header {
    display: flex;
    align-items: baseline;
    gap: 0.5rem;
    padding: 0.45rem 1rem;
    border-bottom: 1px solid var(--color-border-emphasized);
    font: 0.72rem var(--font-family-code);
    text-transform: uppercase;
    letter-spacing: 0.04em;
  }
  .part header small {
    text-transform: none;
    letter-spacing: 0;
    color: var(--color-text-secondary);
  }
  .part header .hint {
    margin-left: auto;
    color: var(--color-text-secondary);
  }
  .part header .verdict {
    margin-left: auto;
    text-transform: none;
    letter-spacing: 0;
  }
  .verdict strong[data-verdict="pass"] {
    color: var(--color-blog-success);
  }
  .verdict strong[data-verdict="fail"] {
    color: var(--color-blog-warning);
  }
  .trace {
    border-bottom: 1px solid var(--color-border-emphasized);
  }
  .post-rows {
    position: relative;
    display: grid;
    gap: 0.3rem;
    padding: 0.7rem 1rem 0.6rem;
    font: 0.72rem var(--font-family-code);
    cursor: ew-resize;
    touch-action: pan-y;
    user-select: none;
  }
  .trow {
    display: grid;
    grid-template-columns: 8.5rem minmax(0, 1fr);
    align-items: center;
    gap: 0.5rem;
    height: 1.4rem;
  }
  .trow .label {
    color: var(--color-text-secondary);
    white-space: nowrap;
  }
  .trow .track {
    min-width: 0;
    width: 100%;
    position: relative;
    display: block;
    height: 1rem;
    background: var(--color-background-muted);
  }
  .trow .track rect {
    fill: var(--color-text-accent);
    opacity: 0.35;
  }
  .trow .track rect.seen,
  .trow .track rect.lit {
    opacity: 1;
  }
  .focused .trow .track rect:not(.playhead) {
    opacity: 0.12;
  }
  .focused .trow .track rect.lit {
    opacity: 1;
  }
  .trow .track .playhead {
    fill: var(--color-text-primary);
    opacity: 1;
  }
  .cells {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    gap: 1px;
    background: var(--color-border);
  }
  .cell {
    display: grid;
    grid-template-columns: 1.3rem minmax(0, 1fr);
    grid-template-areas: "m n" "m v";
    gap: 0 0.55rem;
    align-items: center;
    min-height: 3.4rem;
    padding: 0.6rem 1rem;
    border: 0;
    border-radius: 0;
    text-align: left;
    background: var(--color-background-surface);
    font-size: 0.75rem;
  }
  .cell:hover {
    background: var(--color-background-muted);
  }
  .cell[aria-pressed="true"] {
    background: var(--color-background-muted);
    box-shadow: inset 0 0 0 2px var(--color-text-accent);
  }
  .cells .mark {
    grid-area: m;
    position: relative;
    box-sizing: border-box;
    width: 1.1rem;
    height: 1.1rem;
    border: 1.5px dashed var(--color-text-secondary);
    border-radius: 50%;
    transition:
      background-color 240ms ease,
      border-color 240ms ease;
  }
  .cells .n {
    grid-area: n;
    line-height: 1.2;
    overflow-wrap: anywhere;
  }
  .cells .v {
    grid-area: v;
    font: 0.65rem var(--font-family-code);
    color: var(--color-text-secondary);
  }
  .cell[data-verdict="waiting"] .n {
    color: var(--color-text-secondary);
  }
  .cell[data-verdict="pass"] .mark {
    border: 0;
    background: var(--color-blog-success);
  }
  .cell[data-verdict="pass"] .mark::after {
    content: "";
    position: absolute;
    left: 0.32rem;
    top: 0.17rem;
    width: 0.3rem;
    height: 0.55rem;
    border: solid var(--color-background-surface);
    border-width: 0 2px 2px 0;
    transform: rotate(45deg);
  }
  .cell[data-verdict="pass"] .v {
    color: var(--color-blog-success);
  }
  .cell[data-verdict="fail"] .mark {
    border: 0;
    background: var(--color-blog-warning);
  }
  .post-why {
    margin: 0;
    padding: 0.6rem 1rem;
    border-top: 1px solid var(--color-border);
    font-size: 0.8rem;
    line-height: 1.5;
    color: var(--color-text-secondary);
  }
  .sr-only {
    position: absolute;
    width: 1px;
    height: 1px;
    overflow: hidden;
    clip-path: inset(50%);
  }
  @media (max-width: 640px) {
    .trow {
      grid-template-columns: 6rem minmax(0, 1fr);
    }
    .cap {
      grid-template-columns: 1fr auto;
    }
    .chapter {
      grid-column: 1 / -1;
      grid-row: 2;
    }
    .post-scrub input {
      width: 7rem;
    }
    .part header .hint {
      display: none;
    }
    .cells {
      grid-template-columns: repeat(2, minmax(0, 1fr));
    }
  }
  @media (prefers-reduced-motion: reduce) {
    .sc rect,
    .slot rect,
    .cells .mark,
    .trow .track rect {
      transition: none;
    }
  }
</style>
