import { useEffect, useRef, useState, type KeyboardEvent } from "react";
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
  SECURITY_WALLS,
  type EdgeId,
  type HealthState,
  type NodeId,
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
  { label: "EGRESS GATES", x: 672 },
  { label: "STATE & EXTERNAL", x: 839 },
] as const;

export function PostHomelabWalkthroughPage() {
  const [journeyId, setJourneyId] = useState("factory-job");
  const [stepIndex, setStepIndex] = useState(0);
  const [playing, setPlaying] = useState(false);
  const [attackId, setAttackId] = useState("force-push");
  const [outageId, setOutageId] = useState("healthy");
  const mapWrapRef = useRef<HTMLDivElement>(null);

  const journey = JOURNEYS.find((j) => j.id === journeyId) ?? JOURNEYS[0]!;
  const safeStep = Math.min(stepIndex, journey.steps.length - 1);
  const currentStep = journey.steps[safeStep]!;
  const attack =
    ATTACK_SCENARIOS.find((a) => a.id === attackId) ?? ATTACK_SCENARIOS[0]!;
  const outage =
    OUTAGE_SCENARIOS.find((o) => o.id === outageId) ?? OUTAGE_SCENARIOS[0]!;

  useEffect(() => {
    const wrap = mapWrapRef.current;
    if (!wrap || wrap.scrollWidth <= wrap.clientWidth) return;
    const node = MAP_NODES.find((n) => n.id === currentStep.node);
    if (!node) return;
    const centerRatio = (node.x + node.w / 2) / 924;
    const target = centerRatio * wrap.scrollWidth - wrap.clientWidth / 2;
    wrap.scrollLeft = Math.max(0, target);
  }, [journey.id, currentStep.node]);

  useEffect(() => {
    if (!playing) return;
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
  }, [playing, journey.steps.length]);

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

  const handleMapKeyDown = (event: KeyboardEvent<HTMLDivElement>) => {
    if (event.key === "ArrowRight") {
      event.preventDefault();
      stepBy(1);
    } else if (event.key === "ArrowLeft") {
      event.preventDefault();
      stepBy(-1);
    }
  };

  // Compute step index for each node in the active journey and its visual state.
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
        <nav className="walkthrough-back" aria-label="Blog navigation">
          <a href="/blog">blog</a>
        </nav>

        <header className="walkthrough-header">
          <time dateTime={post.date}>{formatDate(post.date)}</time>
          <h1>{post.title}</h1>
          <p className="walkthrough-lede">{post.summary}</p>
          <Tags tags={post.tags} />
        </header>

        <section
          className="walkthrough-section"
          aria-labelledby="cluster-service-map"
        >
          <h2 id="cluster-service-map">Cluster service map</h2>
          <p className="walkthrough-section-sub">
            Pick a request or factory job to trace how traffic crosses public
            edge, home ingress, sandboxed workers, and egress gates. Click any
            service box or use the step controls to jump.
          </p>

          <div
            className="wt-pills"
            role="group"
            aria-label="Choose a cluster journey"
          >
            {JOURNEYS.map((item) => (
              <button
                key={item.id}
                type="button"
                className="wt-pill"
                aria-pressed={item.id === journey.id}
                onClick={() => selectJourney(item.id)}
              >
                <span className="wt-pill-tag">{item.kind}</span>
                <span>{item.label}</span>
              </button>
            ))}
          </div>

          <div className="wt-panel" onKeyDown={handleMapKeyDown}>
            <div className="wt-panel-bar">
              <p className="wt-tagline">{journey.tagline}</p>
              <div className="wt-controls">
                <span className="wt-step-count" aria-live="polite">
                  Step {safeStep + 1} / {journey.steps.length}
                </span>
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

            <div className="wt-map-wrap" ref={mapWrapRef}>
              <svg
                className="wt-map-svg"
                viewBox="0 0 924 416"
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
                  y2={388}
                  className="wt-boundary-line"
                />
                <text
                  x={184}
                  y={404}
                  textAnchor="middle"
                  className="wt-boundary-label"
                >
                  NO PUBLIC HOME IP
                </text>

                <line
                  x1={588}
                  y1={36}
                  x2={588}
                  y2={388}
                  className="wt-boundary-line"
                />
                <text
                  x={588}
                  y={404}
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
                        rx={8}
                        className="wt-node-rect"
                      />
                      <text
                        x={node.x + node.w / 2}
                        y={node.y + 23}
                        textAnchor="middle"
                        className="wt-node-title"
                      >
                        {node.title}
                      </text>
                      <text
                        x={node.x + node.w / 2}
                        y={node.y + 40}
                        textAnchor="middle"
                        className="wt-node-sub"
                      >
                        {node.subtitle}
                      </text>
                      {stepNum !== undefined && (
                        <>
                          <circle
                            cx={node.x + node.w - 4}
                            cy={node.y + 4}
                            r={10}
                            className="wt-node-badge"
                          />
                          <text
                            x={node.x + node.w - 4}
                            y={node.y + 7.5}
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
              <span>Click any box or press Left / Right keys</span>
            </div>

            <div className="wt-step-detail" aria-live="polite">
              <div className="wt-step-head">
                <h3 className="wt-step-title">
                  {safeStep + 1}. {currentStep.title}
                </h3>
                <div className="wt-step-meta">
                  <span className="wt-chip">{currentStep.actor}</span>
                  <span className="wt-chip">{currentStep.boundary}</span>
                </div>
              </div>
              <p className="wt-step-body">{currentStep.detail}</p>
              <div
                className="wt-step-dots"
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
            </div>
          </div>
        </section>

        <section
          className="walkthrough-section"
          aria-labelledby="try-to-break-it"
        >
          <h2 id="try-to-break-it">Try to break it</h2>
          <p className="walkthrough-section-sub">
            Coding agents run as untrusted code. Pick a rogue action to see
            which wall stops it.
          </p>

          <div
            className="wt-pills"
            role="group"
            aria-label="Choose a rogue agent action"
          >
            {ATTACK_SCENARIOS.map((item) => (
              <button
                key={item.id}
                type="button"
                className="wt-pill"
                aria-pressed={item.id === attack.id}
                onClick={() => setAttackId(item.id)}
              >
                {item.label}
              </button>
            ))}
          </div>

          <div className="wt-panel">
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
        </section>

        <section
          className="walkthrough-section"
          aria-labelledby="pull-the-plug"
        >
          <h2 id="pull-the-plug">Pull the plug</h2>
          <p className="walkthrough-section-sub">
            Three k3s machines sit at home, while public pages serve from
            Cloudflare R2. Click a failure mode to see what stays up.
          </p>

          <div
            className="wt-pills"
            role="group"
            aria-label="Choose a failure scenario"
          >
            {OUTAGE_SCENARIOS.map((item) => (
              <button
                key={item.id}
                type="button"
                className="wt-pill"
                aria-pressed={item.id === outage.id}
                onClick={() => setOutageId(item.id)}
              >
                {item.label}
              </button>
            ))}
          </div>

          <div className="wt-panel">
            <div className="wt-panel-bar">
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

        <section
          className="walkthrough-section"
          aria-labelledby="three-things-that-surprised-me"
        >
          <h2 id="three-things-that-surprised-me">
            Three things that surprised me
          </h2>
          <p className="walkthrough-section-sub">
            The parts that only showed up once real tickets were flowing through
            the cluster.
          </p>

          <div className="wt-stories">
            <article className="wt-story">
              <h3>Reviewers burned 71% of my Codex calls</h3>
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
                reuseUnchangedTree kept verdicts when a new commit shared the
                same tree, and Postgres NOTIFY replaced tight polling.
              </p>
            </article>

            <article className="wt-story">
              <h3>TLA+ caught a 3-step race before re-enable</h3>
              <p>
                pool_sweep.tla caught a stale snapshot race in an egress-scan
                child pool that deleted a child still serving a request, failing
                NoLostChild in three steps. The tier was already off after a
                November 24 run, so the fix landed before any re-enable. Sibling
                models caught a Postgres lock leak (reaper_lease.tla) and
                duplicate coder runs (work_item_writer.tla) the same way.
              </p>
            </article>

            <article className="wt-story">
              <h3>Holding PRs without babysitting</h3>
              <p>
                When an agent hits ambiguity, Arbiter (zero write tokens) clears
                routine scope splits and sends policy questions to /decide. For
                fixes filed by the delivery-metrics planner, factory-connector
                records a 72-hour ArgoCD-verified verdict in Postgres so I can
                see whether automated fixes stick.
              </p>
            </article>
          </div>
        </section>

        <section
          className="walkthrough-section"
          aria-labelledby="live-surfaces"
        >
          <h2 id="live-surfaces">Live surfaces</h2>
          <p className="walkthrough-section-sub">
            The public pieces you can poke right now, plus one friends-only app
            behind Authentik.
          </p>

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
                Stateless Go API and MCP server for mountain weather, daylight,
                and aurora snapshots.
              </span>
            </a>

            <a
              className="wt-link-card"
              href="https://grimoire.jomcgi.dev"
              rel="noreferrer"
            >
              <span className="wt-link-card-title">grimoire.jomcgi.dev</span>
              <span className="wt-link-card-desc">
                Friends-only D&amp;D campaign manager running on the cluster
                behind Authentik OIDC.
              </span>
            </a>
          </div>
        </section>
      </article>
    </Shell>
  );
}
