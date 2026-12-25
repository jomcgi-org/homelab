import { useEffect, useRef, useState } from "react";
import post from "virtual:blog/homelab-walkthrough";
import { Shell } from "./Shell";
import { Tags, formatDate } from "./blog-shared";
import {
  ATTACK_SCENARIOS,
  CLUSTER_MACHINES,
  JOURNEYS,
  MAP_EDGES,
  MAP_NODES,
  OUTAGE_SCENARIOS,
  OVERVIEW_PILLARS,
  SECURITY_WALLS,
  WALKTHROUGH_SLIDES,
  type EdgeId,
  type HealthState,
  type NodeId,
  type SlideId,
} from "./homelab-walkthrough-data";
import "./homelab-walkthrough.css";

const HEALTH_LABEL: Record<HealthState, string> = {
  up: "Up",
  degraded: "Degraded",
  paused: "Paused",
};

const ZONE_HEADERS = [
  { label: "PUBLIC EDGE", x: 96 },
  { label: "HOME INGRESS", x: 271 },
  { label: "K3S CLUSTER", x: 474 },
  { label: "EGRESS & DLP", x: 672 },
  { label: "STATE & EXTERNAL", x: 839 },
] as const;

/** The part of the drawing's plane that has marks, in px at full size. */
const MAP_VIEW = { x: 5, width: 914, height: 446 };

function parseSlideHash(hash: string): SlideId | null {
  const clean = hash.replace(/^#/, "");
  const match = WALKTHROUGH_SLIDES.find((s) => s.id === clean);
  return match ? match.id : null;
}

export function PostHomelabWalkthroughPage() {
  const [slideId, setSlideId] = useState<SlideId>("overview");
  const [journeyId, setJourneyId] = useState("factory-job");
  const [stepIndex, setStepIndex] = useState(0);
  const [playing, setPlaying] = useState(false);
  const [attackId, setAttackId] = useState("dlp-leak");
  const [outageId, setOutageId] = useState("healthy");
  const mapWrapRef = useRef<HTMLDivElement>(null);

  const slideIndex = Math.max(
    0,
    WALKTHROUGH_SLIDES.findIndex((s) => s.id === slideId),
  );
  const prevSlide = slideIndex > 0 ? WALKTHROUGH_SLIDES[slideIndex - 1] : null;
  const nextSlide =
    slideIndex < WALKTHROUGH_SLIDES.length - 1
      ? WALKTHROUGH_SLIDES[slideIndex + 1]
      : null;

  const journey = JOURNEYS.find((j) => j.id === journeyId) ?? JOURNEYS[0]!;
  const safeStep = Math.min(stepIndex, journey.steps.length - 1);
  const currentStep = journey.steps[safeStep]!;
  const attack =
    ATTACK_SCENARIOS.find((a) => a.id === attackId) ?? ATTACK_SCENARIOS[0]!;
  const outage =
    OUTAGE_SCENARIOS.find((o) => o.id === outageId) ?? OUTAGE_SCENARIOS[0]!;

  const goSlide = (target: SlideId) => {
    setPlaying(false);
    setSlideId(target);
    if (typeof window !== "undefined") {
      const nextHash = target === "overview" ? "" : `#${target}`;
      if (window.location.hash !== nextHash) {
        window.history.replaceState(
          null,
          "",
          `${window.location.pathname}${window.location.search}${nextHash}`,
        );
      }
      window.scrollTo({ top: 0, behavior: "auto" });
    }
  };

  const goSlideBy = (delta: number) => {
    const nextIdx = Math.max(
      0,
      Math.min(WALKTHROUGH_SLIDES.length - 1, slideIndex + delta),
    );
    const next = WALKTHROUGH_SLIDES[nextIdx];
    if (next && next.id !== slideId) {
      goSlide(next.id);
    }
  };

  useEffect(() => {
    if (typeof window === "undefined") return;
    const syncFromHash = () => {
      const parsed = parseSlideHash(window.location.hash);
      if (parsed) setSlideId(parsed);
    };
    syncFromHash();
    window.addEventListener("hashchange", syncFromHash);
    return () => window.removeEventListener("hashchange", syncFromHash);
  }, []);

  useEffect(() => {
    const wrap = mapWrapRef.current;
    if (!wrap || wrap.scrollWidth <= wrap.clientWidth) return;
    const node = MAP_NODES.find((n) => n.id === currentStep.node);
    if (!node) return;
    const centerRatio = (node.x + node.w / 2 - MAP_VIEW.x) / MAP_VIEW.width;
    const target = centerRatio * wrap.scrollWidth - wrap.clientWidth / 2;
    wrap.scrollLeft = Math.max(0, target);
  }, [slideId, journey.id, currentStep.node]);

  useEffect(() => {
    if (!playing || slideId !== "service-map") return;
    const timer = window.setInterval(() => {
      setStepIndex((prev) => {
        if (prev + 1 >= journey.steps.length) {
          setPlaying(false);
          return prev;
        }
        return prev + 1;
      });
    }, 2400);
    return () => window.clearInterval(timer);
  }, [playing, slideId, journey.steps.length]);

  useEffect(() => {
    if (typeof window === "undefined") return;
    const onKeyDown = (event: globalThis.KeyboardEvent) => {
      if (event.metaKey || event.ctrlKey || event.altKey) return;
      const target = event.target as HTMLElement | null;
      if (
        target &&
        (target.tagName === "INPUT" ||
          target.tagName === "TEXTAREA" ||
          target.tagName === "SELECT" ||
          target.isContentEditable)
      ) {
        return;
      }

      if (event.key === "]" || event.key === "PageDown") {
        event.preventDefault();
        goSlideBy(1);
        return;
      }
      if (event.key === "[" || event.key === "PageUp") {
        event.preventDefault();
        goSlideBy(-1);
        return;
      }
      if (event.key === "ArrowRight") {
        event.preventDefault();
        if (slideId === "service-map") {
          setPlaying(false);
          setStepIndex((prev) => Math.min(journey.steps.length - 1, prev + 1));
        } else {
          goSlideBy(1);
        }
        return;
      }
      if (event.key === "ArrowLeft") {
        event.preventDefault();
        if (slideId === "service-map") {
          setPlaying(false);
          setStepIndex((prev) => Math.max(0, prev - 1));
        } else {
          goSlideBy(-1);
        }
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [slideId, slideIndex, journey.steps.length]);

  const selectJourney = (id: string) => {
    setJourneyId(id);
    setStepIndex(0);
    setPlaying(false);
  };

  const stepBy = (delta: number) => {
    setPlaying(false);
    setStepIndex((prev) =>
      Math.max(0, Math.min(journey.steps.length - 1, prev + delta)),
    );
  };

  const handleTogglePlay = () => {
    if (playing) {
      setPlaying(false);
      return;
    }
    if (safeStep >= journey.steps.length - 1) {
      setStepIndex(0);
    }
    setPlaying(true);
  };

  const handleNodeActivate = (nodeId: NodeId) => {
    setPlaying(false);
    const localIdx = journey.steps.findIndex((s) => s.node === nodeId);
    if (localIdx >= 0) {
      setStepIndex(localIdx);
      return;
    }
    for (const candidate of JOURNEYS) {
      const idx = candidate.steps.findIndex((s) => s.node === nodeId);
      if (idx >= 0) {
        setJourneyId(candidate.id);
        setStepIndex(idx);
        return;
      }
    }
  };

  const stepNumberForNode = new Map<NodeId, number>();
  journey.steps.forEach((step, idx) => {
    stepNumberForNode.set(step.node, idx + 1);
  });

  const visitedNodes = new Set<NodeId>();
  const upcomingNodes = new Set<NodeId>();
  const visitedEdges = new Set<EdgeId>();
  const activeEdges = new Set<EdgeId>(currentStep.edges);
  const upcomingEdges = new Set<EdgeId>();

  journey.steps.forEach((step, idx) => {
    if (idx < safeStep) {
      visitedNodes.add(step.node);
      step.passThrough?.forEach((n) => visitedNodes.add(n));
      step.edges.forEach((e) => visitedEdges.add(e));
    } else if (idx === safeStep) {
      step.passThrough?.forEach((n) => visitedNodes.add(n));
    } else {
      upcomingNodes.add(step.node);
      step.passThrough?.forEach((n) => upcomingNodes.add(n));
      step.edges.forEach((e) => upcomingEdges.add(e));
    }
  });

  const nodeState = (id: NodeId) => {
    if (currentStep.node === id) return "active";
    if (visitedNodes.has(id)) return "visited";
    if (upcomingNodes.has(id)) return "upcoming";
    return "dim";
  };

  const edgeState = (id: EdgeId) => {
    if (activeEdges.has(id)) return "active";
    if (visitedEdges.has(id)) return "visited";
    if (upcomingEdges.has(id)) return "upcoming";
    return "idle";
  };

  const machineDown = (id: string) => {
    if (id === "tunnel") return Boolean(outage.tunnelDown);
    return outage.nodesDown.includes(id);
  };

  return (
    <Shell current="/blog">
      <article className="walkthrough blog-prose">
        <div className="wt-deck-bar">
          <a className="wt-back-link" href="/blog">
            blog
          </a>

          {slideId !== "overview" && (
            <h1 className="wt-sr-only">{post.title}</h1>
          )}

          <nav className="wt-chapter-nav" aria-label="Walkthrough sections">
            {WALKTHROUGH_SLIDES.map((slide) => (
              <button
                key={slide.id}
                type="button"
                className="wt-chapter-btn"
                aria-current={slide.id === slideId ? "step" : undefined}
                onClick={() => goSlide(slide.id)}
              >
                <span className="wt-chapter-num">{slide.num}</span>
                <span>{slide.label}</span>
              </button>
            ))}
          </nav>

          <span className="wt-deck-counter" aria-live="polite">
            {slideIndex + 1} / {WALKTHROUGH_SLIDES.length}
          </span>
        </div>

        <div className="wt-stage">
          {/* Slide 1: Overview */}
          <section
            className="wt-slide wt-slide-overview"
            aria-labelledby="walkthrough-title"
            hidden={slideId !== "overview"}
          >
            <header className="wt-hero">
              <div className="wt-hero-meta">
                <time dateTime={post.date}>{formatDate(post.date)}</time>
                <Tags tags={post.tags} />
              </div>
              <h1 id="walkthrough-title">{post.title}</h1>
              <p className="wt-hero-lede commentary">{post.summary}</p>
            </header>

            <div className="wt-pillars">
              {OVERVIEW_PILLARS.map((pillar) => (
                <div key={pillar.stat} className="wt-pillar-card">
                  <span className="wt-pillar-stat">{pillar.stat}</span>
                  <h2 className="wt-pillar-title">{pillar.title}</h2>
                  <p className="wt-pillar-detail">{pillar.detail}</p>
                </div>
              ))}
            </div>

            <div className="wt-hero-actions">
              <button
                type="button"
                className="wt-btn-primary"
                onClick={() => goSlide("service-map")}
              >
                Start walkthrough
              </button>
              <span className="wt-hero-hint">
                4 interactive views · press Right arrow to flip slides
              </span>
            </div>
          </section>

          {/* Slide 2: Cluster service map */}
          <section
            className="wt-slide"
            aria-labelledby="cluster-service-map"
            hidden={slideId !== "service-map"}
          >
            <div className="wt-slide-head">
              <h2 id="cluster-service-map">Cluster service map</h2>
              <p className="wt-slide-sub">
                Pick a request, factory job, or egress path to trace traffic
                across Cloudflare, home ingress, gVisor workers, DLP scanning,
                and state.
              </p>
            </div>

            <div
              className="wt-journey-bar"
              role="group"
              aria-label="Choose a cluster journey"
            >
              {JOURNEYS.map((item) => (
                <button
                  key={item.id}
                  type="button"
                  className="wt-journey-btn"
                  aria-pressed={item.id === journey.id}
                  onClick={() => selectJourney(item.id)}
                >
                  <span className="wt-journey-kind">{item.kind}</span>
                  <span className="wt-journey-label">{item.label}</span>
                </button>
              ))}
            </div>

            <div className="wt-panel wt-map-workspace">
              <div className="wt-map-pane">
                <div className="wt-map-legend">
                  <div className="wt-legend-items">
                    <span className="wt-legend-item">
                      <span className="wt-legend-swatch" data-kind="active" />
                      Active hop
                    </span>
                    <span className="wt-legend-item">
                      <span className="wt-legend-swatch" data-kind="visited" />
                      Traversed
                    </span>
                    <span className="wt-legend-item">
                      <span className="wt-legend-swatch" data-kind="sandbox" />
                      Untrusted sandbox
                    </span>
                  </div>
                  <span>Click any box or press Left / Right</span>
                </div>

                <div className="wt-map-wrap" ref={mapWrapRef}>
                  <svg
                    className="wt-map-svg"
                    viewBox={`${MAP_VIEW.x} 0 ${MAP_VIEW.width} ${MAP_VIEW.height}`}
                    role="group"
                    aria-label={`Interactive cluster service map showing ${journey.label}, step ${safeStep + 1} of ${journey.steps.length}: ${currentStep.title}`}
                  >
                    {ZONE_HEADERS.map((zone) => (
                      <text
                        key={zone.label}
                        x={zone.x}
                        y={22}
                        textAnchor="middle"
                        className="wt-zone-label"
                      >
                        {zone.label}
                      </text>
                    ))}

                    <line
                      x1={184}
                      y1={36}
                      x2={184}
                      y2={416}
                      className="wt-boundary-line"
                    />
                    <text
                      x={184}
                      y={434}
                      textAnchor="middle"
                      className="wt-boundary-label"
                    >
                      NO PUBLIC HOME IP
                    </text>

                    <line
                      x1={588}
                      y1={36}
                      x2={588}
                      y2={416}
                      className="wt-boundary-line"
                    />
                    <text
                      x={588}
                      y={434}
                      textAnchor="middle"
                      className="wt-boundary-label"
                    >
                      SANDBOX EGRESS WALL
                    </text>

                    {MAP_EDGES.map((edge) => (
                      <polyline
                        key={edge.id}
                        points={edge.points}
                        className="wt-edge"
                        data-state={edgeState(edge.id)}
                        data-dashed={edge.dashed ? "true" : undefined}
                      />
                    ))}

                    {MAP_NODES.map((node) => {
                      const state = nodeState(node.id);
                      const stepNum = stepNumberForNode.get(node.id);
                      return (
                        <g
                          key={node.id}
                          className="wt-node"
                          data-state={state}
                          data-sandbox={node.sandbox ? "true" : undefined}
                          role="button"
                          tabIndex={0}
                          onClick={() => handleNodeActivate(node.id)}
                          onKeyDown={(e) => {
                            if (e.key === "Enter" || e.key === " ") {
                              e.preventDefault();
                              handleNodeActivate(node.id);
                            }
                          }}
                        >
                          <rect
                            x={node.x}
                            y={node.y}
                            width={node.w}
                            height={node.h}
                            rx={2}
                            className="wt-node-rect"
                          />
                          <text
                            x={node.x + node.w / 2}
                            y={node.y + 22}
                            textAnchor="middle"
                            className="wt-node-title"
                          >
                            {node.title}
                          </text>
                          <text
                            x={node.x + node.w / 2}
                            y={node.y + 41}
                            textAnchor="middle"
                            className="wt-node-sub"
                          >
                            {node.subtitle}
                          </text>
                          {stepNum !== undefined && (
                            <>
                              <circle
                                cx={node.x + node.w - 1}
                                cy={node.y + 1}
                                r={11}
                                className="wt-node-badge"
                              />
                              <text
                                x={node.x + node.w - 1}
                                y={node.y + 6}
                                textAnchor="middle"
                                aria-hidden="true"
                                className="wt-node-badge-text"
                              >
                                {stepNum}
                              </text>
                            </>
                          )}
                        </g>
                      );
                    })}
                  </svg>
                </div>
              </div>

              <aside className="wt-inspector-pane" aria-live="polite">
                <div className="wt-inspector-controls">
                  <span className="wt-step-count">
                    Step {safeStep + 1} / {journey.steps.length}
                  </span>
                  <div className="wt-controls">
                    <button
                      type="button"
                      className="wt-btn"
                      disabled={safeStep === 0}
                      onClick={() => stepBy(-1)}
                    >
                      Prev
                    </button>
                    <button
                      type="button"
                      className="wt-btn"
                      disabled={safeStep >= journey.steps.length - 1}
                      onClick={() => stepBy(1)}
                    >
                      Next
                    </button>
                    <button
                      type="button"
                      className="wt-btn wt-btn-play"
                      aria-pressed={playing}
                      onClick={handleTogglePlay}
                    >
                      {playing ? "Pause" : "Auto-play"}
                    </button>
                  </div>
                </div>

                <p className="wt-inspector-tagline">{journey.tagline}</p>

                <div className="wt-inspector-card">
                  <h3 className="wt-step-title">
                    {safeStep + 1}. {currentStep.title}
                  </h3>
                  <div className="wt-step-meta">
                    <span className="wt-chip">{currentStep.actor}</span>
                    <span className="wt-chip">{currentStep.boundary}</span>
                  </div>
                  <p className="wt-step-body">{currentStep.detail}</p>
                </div>

                <div
                  className="wt-step-list"
                  role="group"
                  aria-label="Jump to journey step"
                >
                  {journey.steps.map((step, idx) => (
                    <button
                      key={`${journey.id}-${step.node}-${idx}`}
                      type="button"
                      className="wt-dot-btn"
                      aria-current={idx === safeStep ? "step" : undefined}
                      data-visited={idx < safeStep ? "true" : undefined}
                      onClick={() => {
                        setPlaying(false);
                        setStepIndex(idx);
                      }}
                    >
                      <span className="wt-dot-swatch" />
                      <span>
                        {idx + 1}. {step.node}
                      </span>
                    </button>
                  ))}
                </div>
              </aside>
            </div>
          </section>

          {/* Slide 3: Sandbox boundaries */}
          <section
            className="wt-slide"
            aria-labelledby="sandbox-boundaries"
            hidden={slideId !== "sandbox-boundaries"}
          >
            <div className="wt-slide-head">
              <h2 id="sandbox-boundaries">Sandbox boundaries</h2>
              <p className="wt-slide-sub">
                Coding agents run as untrusted code. Pick an attempt to see
                which boundary stops it.
              </p>
            </div>

            <div className="wt-panel wt-boundary-workspace">
              <div
                className="wt-scenario-rail"
                role="group"
                aria-label="Choose a containment scenario"
              >
                {ATTACK_SCENARIOS.map((item, idx) => (
                  <button
                    key={item.id}
                    type="button"
                    className="wt-rail-btn"
                    aria-pressed={item.id === attack.id}
                    onClick={() => setAttackId(item.id)}
                  >
                    <span className="wt-rail-num">0{idx + 1}</span>
                    <span className="wt-rail-label">{item.label}</span>
                  </button>
                ))}
              </div>

              <div className="wt-boundary-stage">
                <div className="wt-walls">
                  {SECURITY_WALLS.map((wall, idx) => {
                    const state =
                      idx < attack.stoppedAt
                        ? "passed"
                        : idx === attack.stoppedAt
                          ? "blocked"
                          : "idle";
                    const statusLabel =
                      state === "passed"
                        ? "Cleared"
                        : state === "blocked"
                          ? "Blocked here"
                          : "Not reached";
                    return (
                      <div
                        key={wall.id}
                        className="wt-wall"
                        data-wall-state={state}
                      >
                        <span className="wt-wall-status">
                          <span className="wt-wall-dot" />
                          {statusLabel}
                        </span>
                        <h3>{wall.title}</h3>
                        <p>{wall.sub}</p>
                      </div>
                    );
                  })}
                </div>

                <div className="wt-attack-verdict" aria-live="polite">
                  <div className="wt-attack-head">
                    <span className="wt-attack-badge">{attack.verdict}</span>
                    <p className="wt-attack-attempt">{attack.attempt}</p>
                  </div>
                  <p className="wt-attack-why">{attack.why}</p>
                </div>
              </div>
            </div>
          </section>

          {/* Slide 4: Failure modes */}
          <section
            className="wt-slide"
            aria-labelledby="failure-modes"
            hidden={slideId !== "failure-modes"}
          >
            <div className="wt-slide-head">
              <h2 id="failure-modes">Failure modes</h2>
              <p className="wt-slide-sub">
                Three k3s machines sit at home, while public pages serve from
                Cloudflare R2. Pick a scenario to see what stays available.
              </p>
            </div>

            <div
              className="wt-segmented-3"
              role="group"
              aria-label="Choose a failure scenario"
            >
              {OUTAGE_SCENARIOS.map((item) => (
                <button
                  key={item.id}
                  type="button"
                  className="wt-seg-btn"
                  aria-pressed={item.id === outage.id}
                  onClick={() => setOutageId(item.id)}
                >
                  {item.label}
                </button>
              ))}
            </div>

            <div className="wt-panel">
              <div className="wt-panel-bar wt-outage-summary">
                <p className="wt-tagline">{outage.summary}</p>
              </div>

              <div className="wt-cluster-strip">
                {CLUSTER_MACHINES.map((machine) => {
                  const down = machineDown(machine.id);
                  return (
                    <div
                      key={machine.id}
                      className="wt-node-card"
                      data-down={down ? "true" : undefined}
                    >
                      <div className="wt-node-card-name">{machine.name}</div>
                      <div className="wt-node-card-role">{machine.role}</div>
                      <span
                        className="wt-status-pill"
                        data-health={down ? "paused" : "up"}
                      >
                        <span className="wt-status-dot" />
                        {down ? "Offline" : "Online"}
                      </span>
                    </div>
                  );
                })}
              </div>

              <ul className="wt-outage-list" aria-live="polite">
                {outage.services.map((service) => (
                  <li key={service.name} className="wt-outage-row">
                    <span className="wt-outage-name">{service.name}</span>
                    <span
                      className="wt-status-pill"
                      data-health={service.state}
                    >
                      <span className="wt-status-dot" />
                      {HEALTH_LABEL[service.state]}
                    </span>
                    <span className="wt-outage-note">{service.note}</span>
                  </li>
                ))}
              </ul>
            </div>
          </section>

          {/* Slide 5: Designed solutions + Live surfaces */}
          <section
            className="wt-slide"
            aria-labelledby="designed-solutions"
            hidden={slideId !== "designed-solutions"}
          >
            <div className="wt-slide-head">
              <h2 id="designed-solutions">Designed solutions</h2>
              <p className="wt-slide-sub">
                Predictable problems that show up once autonomous agents run
                continuously, and the controls built for them.
              </p>
            </div>

            <div className="wt-stories">
              <article className="wt-story">
                <h3>Review spend: reuse unchanged trees</h3>
                <div className="wt-bars" aria-label="26-hour Codex call split">
                  <div className="wt-bar-row">
                    <div className="wt-bar-meta">
                      <span>Reviewer</span>
                      <span>4,424 calls (71.6%)</span>
                    </div>
                    <div className="wt-bar-track">
                      <div className="wt-bar-fill wt-bar-reviewer" />
                    </div>
                  </div>
                  <div className="wt-bar-row">
                    <div className="wt-bar-meta">
                      <span>Coders</span>
                      <span>1,755 calls (28.4%)</span>
                    </div>
                    <div className="wt-bar-track">
                      <div className="wt-bar-fill wt-bar-coder" />
                    </div>
                  </div>
                </div>
                <p>
                  Every rebase triggered a full re-review. Turning on
                  reuseUnchangedTree kept prior verdicts across identical trees,
                  and Postgres NOTIFY replaced tight polling.
                </p>
              </article>

              <article className="wt-story">
                <h3>Concurrency races: TLA+ before deploy</h3>
                <div className="wt-story-chips">
                  <span className="wt-chip">pool_sweep.tla</span>
                  <span className="wt-chip">reaper_lease.tla</span>
                  <span className="wt-chip">work_item_writer.tla</span>
                </div>
                <p>
                  pool_sweep.tla caught a 3-step stale snapshot race in an
                  egress-scan child pool before any re-enable after its November
                  24 run. Sibling models caught a Postgres lock leak and
                  duplicate coder runs.
                </p>
              </article>

              <article className="wt-story">
                <h3>Ambiguity &amp; holds: Arbiter + 72h verdicts</h3>
                <div className="wt-story-chips">
                  <span className="wt-chip">Arbiter (0 write tokens)</span>
                  <span className="wt-chip">/decide</span>
                  <span className="wt-chip">72h ArgoCD verdict</span>
                </div>
                <p>
                  Arbiter clears routine scope splits without write credentials
                  and routes policy questions to /decide. For delivery-metrics
                  fixes, factory-connector records a 72-hour ArgoCD-verified
                  verdict in Postgres.
                </p>
              </article>
            </div>

            <div className="wt-live-block">
              <div className="wt-live-head">
                <h2 id="live-surfaces">Live surfaces</h2>
                <p className="wt-slide-sub">
                  Public endpoints you can open now, plus one friends-only app
                  behind Authentik.
                </p>
              </div>

              <div className="wt-links">
                <a className="wt-link-card" href="/factory">
                  <span className="wt-link-card-title">Factory storyboard</span>
                  <span className="wt-link-card-desc">
                    Sanitized ticket timelines exported from the cluster to
                    Cloudflare R2 every five minutes.
                  </span>
                </a>

                <a
                  className="wt-link-card"
                  href="https://scotland-mcp.jomcgi.dev"
                  rel="noreferrer"
                >
                  <span className="wt-link-card-title">Scotland MCP</span>
                  <span className="wt-link-card-desc">
                    Stateless Go API and MCP server for mountain weather,
                    daylight, and aurora snapshots.
                  </span>
                </a>

                <a
                  className="wt-link-card"
                  href="https://grimoire.jomcgi.dev"
                  rel="noreferrer"
                >
                  <span className="wt-link-card-title">
                    grimoire.jomcgi.dev
                  </span>
                  <span className="wt-link-card-desc">
                    Friends-only D&amp;D campaign manager running on the cluster
                    behind Authentik OIDC.
                  </span>
                </a>
              </div>
            </div>
          </section>
        </div>

        <footer className="wt-deck-footer">
          <button
            type="button"
            className="wt-footer-btn"
            disabled={!prevSlide}
            onClick={() => prevSlide && goSlide(prevSlide.id)}
          >
            {prevSlide ? `Prev: ${prevSlide.label}` : "Start of walkthrough"}
          </button>

          <span className="wt-footer-hint">
            {slideId === "service-map"
              ? "[ / ] switch slides · Left / Right step map"
              : "Left / Right or [ / ] to switch slides"}
          </span>

          {nextSlide ? (
            <button
              type="button"
              className="wt-footer-btn wt-footer-btn-next"
              onClick={() => goSlide(nextSlide.id)}
            >
              {`Next: ${nextSlide.label}`}
            </button>
          ) : (
            <button
              type="button"
              className="wt-footer-btn wt-footer-btn-next"
              onClick={() => goSlide("overview")}
            >
              Back to overview
            </button>
          )}
        </footer>
      </article>
    </Shell>
  );
}
