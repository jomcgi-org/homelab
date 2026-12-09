export type NodeId =
  | "cloudflare"
  | "r2"
  | "tunnel"
  | "envoy"
  | "apps"
  | "control"
  | "coder"
  | "reviewer"
  | "egress"
  | "dlp"
  | "pushguard"
  | "state"
  | "llms"
  | "hindsight"
  | "github";

export type EdgeId =
  | "cf-r2"
  | "cf-tunnel"
  | "tunnel-envoy"
  | "envoy-apps"
  | "envoy-control"
  | "apps-state"
  | "state-r2"
  | "control-coder"
  | "control-reviewer"
  | "control-hindsight"
  | "coder-egress"
  | "egress-llms"
  | "egress-dlp"
  | "dlp-hindsight"
  | "coder-push"
  | "push-github"
  | "github-reviewer"
  | "reviewer-coder";

export interface MapNode {
  id: NodeId;
  title: string;
  subtitle: string;
  x: number;
  y: number;
  w: number;
  h: number;
  sandbox?: boolean;
}

export interface MapEdge {
  id: EdgeId;
  points: string;
  dashed?: boolean;
}

export interface JourneyStep {
  node: NodeId;
  edges: EdgeId[];
  passThrough?: NodeId[];
  title: string;
  detail: string;
  actor: string;
  boundary: string;
}

export interface Journey {
  id: string;
  label: string;
  kind: "Ingress" | "Job" | "Egress";
  tagline: string;
  steps: JourneyStep[];
}

export const MAP_NODES: MapNode[] = [
  {
    id: "cloudflare",
    title: "Cloudflare Edge",
    subtitle: "TLS · Workers",
    x: 28,
    y: 74,
    w: 136,
    h: 58,
  },
  {
    id: "r2",
    title: "Cloudflare R2",
    subtitle: "static snapshots",
    x: 28,
    y: 286,
    w: 136,
    h: 58,
  },
  {
    id: "tunnel",
    title: "cloudflared",
    subtitle: "outbound tunnel",
    x: 204,
    y: 98,
    w: 134,
    h: 56,
  },
  {
    id: "envoy",
    title: "Envoy Gateway",
    subtitle: "Authentik OIDC",
    x: 204,
    y: 204,
    w: 134,
    h: 58,
  },
  {
    id: "apps",
    title: "Apps & MCP",
    subtitle: "grimoire · scotland",
    x: 382,
    y: 66,
    w: 184,
    h: 54,
  },
  {
    id: "control",
    title: "itsaplan + connector",
    subtitle: "backlog · 30 slots",
    x: 382,
    y: 144,
    w: 184,
    h: 54,
  },
  {
    id: "coder",
    title: "gVisor Coders",
    subtitle: "1-32 pods · fake keys",
    x: 382,
    y: 224,
    w: 184,
    h: 56,
    sandbox: true,
  },
  {
    id: "reviewer",
    title: "Reviewer + ArgoCD",
    subtitle: "2nd bot · GitOps",
    x: 382,
    y: 310,
    w: 184,
    h: 56,
  },
  {
    id: "egress",
    title: "atenet-egress",
    subtitle: "key swap · allowlist",
    x: 606,
    y: 144,
    w: 132,
    h: 54,
  },
  {
    id: "dlp",
    title: "egress-scan (DLP)",
    subtitle: "Betterleaks · block",
    x: 606,
    y: 218,
    w: 132,
    h: 54,
  },
  {
    id: "pushguard",
    title: "push-guard",
    subtitle: "factory/ · blob scan",
    x: 606,
    y: 292,
    w: 132,
    h: 54,
  },
  {
    id: "state",
    title: "Postgres + Garage",
    subtitle: "4 PG · 2 S3",
    x: 770,
    y: 66,
    w: 138,
    h: 54,
  },
  {
    id: "llms",
    title: "LLM APIs",
    subtitle: "Codex · Claude",
    x: 770,
    y: 144,
    w: 138,
    h: 54,
  },
  {
    id: "hindsight",
    title: "Hindsight Memory",
    subtitle: "merged · agent trust",
    x: 770,
    y: 218,
    w: 138,
    h: 54,
  },
  {
    id: "github",
    title: "GitHub + CI",
    subtitle: "PRs · BuildBuddy",
    x: 770,
    y: 292,
    w: 138,
    h: 54,
  },
];

export const MAP_EDGES: MapEdge[] = [
  { id: "cf-r2", points: "96,132 96,286" },
  { id: "cf-tunnel", points: "164,103 184,103 184,126 204,126" },
  { id: "tunnel-envoy", points: "271,154 271,204" },
  { id: "envoy-apps", points: "338,220 356,220 356,93 382,93" },
  { id: "envoy-control", points: "338,238 364,238 364,171 382,171" },
  { id: "apps-state", points: "566,93 770,93" },
  {
    id: "state-r2",
    points: "839,66 839,42 12,42 12,315 28,315",
    dashed: true,
  },
  { id: "control-coder", points: "474,198 474,224" },
  {
    id: "control-reviewer",
    points: "382,184 372,184 372,338 382,338",
    dashed: true,
  },
  {
    id: "control-hindsight",
    points: "566,154 576,154 576,132 754,132 754,234 770,234",
    dashed: true,
  },
  { id: "coder-egress", points: "566,238 584,238 584,171 606,171" },
  { id: "egress-llms", points: "738,171 770,171" },
  { id: "egress-dlp", points: "672,198 672,218" },
  { id: "dlp-hindsight", points: "738,245 770,245" },
  { id: "coder-push", points: "566,264 592,264 592,319 606,319" },
  { id: "push-github", points: "738,319 770,319" },
  { id: "github-reviewer", points: "839,346 839,356 566,356" },
  {
    id: "reviewer-coder",
    points: "474,366 474,394 356,394 356,252 382,252",
    dashed: true,
  },
];

export const JOURNEYS: Journey[] = [
  {
    id: "factory-job",
    label: "Factory job",
    kind: "Job",
    tagline:
      "Separate bots write code, push branches, review diffs, deploy, and update memory.",
    steps: [
      {
        node: "control",
        edges: [],
        title: "Ticket claimed from itsaplan",
        detail:
          "Tickets arrive from /decide cards, Discord (Bosun), scheduled planners, or my own notes. factory-connector claims up to 30 open issues at once.",
        actor: "factory-connector",
        boundary: "Control plane",
      },
      {
        node: "coder",
        edges: ["control-coder"],
        title: "gVisor coder writes the patch",
        detail:
          "A sandboxed worker pod (autoscaling 1-32 pods) runs Codex (gpt-6.2-astra) under gVisor. Networking is default-deny and the pod only sees placeholder tokens.",
        actor: "Codex in gVisor",
        boundary: "Untrusted sandbox",
      },
      {
        node: "egress",
        edges: ["coder-egress"],
        title: "atenet-egress swaps in real tokens",
        detail:
          "The pod sends fake credentials. Outside the sandbox, atenet-egress attaches real API keys only on allowlisted routes.",
        actor: "atenet-egress",
        boundary: "Sandbox egress wall",
      },
      {
        node: "llms",
        edges: ["egress-llms"],
        title: "Model call runs outside the sandbox",
        detail:
          "Only the proxy talks to frontier LLM APIs. Real API keys never enter the worker's memory or filesystem.",
        actor: "LLM API",
        boundary: "External API",
      },
      {
        node: "pushguard",
        edges: ["coder-push"],
        title: "push-guard checks the Git push",
        detail:
          "Every push goes through push-guard. It requires a factory/ branch name, scans blobs for leaked fingerprints, and rewrites pushes to --force-with-lease.",
        actor: "push-guard",
        boundary: "Git write gate",
      },
      {
        node: "github",
        edges: ["push-github"],
        title: "PR opens and BuildBuddy runs CI",
        detail:
          "factory-connector opens the PR as jomcgi-factory[bot]. BuildBuddy runs Bazel tests and builds non-root amd64 apko images.",
        actor: "jomcgi-factory[bot]",
        boundary: "GitHub + BuildBuddy",
      },
      {
        node: "reviewer",
        edges: ["github-reviewer", "reviewer-coder"],
        title: "Second bot reviews, ArgoCD deploys",
        detail:
          "Up to 12 Codex reviewers (gpt-6.2-sol) run under a separate GitHub App with read-only git access. Once merged, ArgoCD rolls out the new release.",
        actor: "jomcgi-factory-review[bot] + ArgoCD",
        boundary: "Approval & deploy wall",
      },
      {
        node: "hindsight",
        edges: ["control-hindsight"],
        passThrough: ["control"],
        title: "Merged lessons land in Hindsight",
        detail:
          "After merge, factory-connector writes code lessons into Hindsight tagged trust:merged. Future runs learn from shipped fixes, not abandoned branches.",
        actor: "factory-connector",
        boundary: "Merge-gated memory",
      },
    ],
  },
  {
    id: "memory-dlp",
    label: "Memory & DLP scan",
    kind: "Egress",
    tagline:
      "Selected egress routes run Betterleaks fail-closed before payloads reach Hindsight.",
    steps: [
      {
        node: "coder",
        edges: [],
        title: "Coder recalls or retains a note",
        detail:
          "During a run, a sandboxed coder can query shared memory or call its retain tool. Direct coder writes are rate-limited to 10 calls an hour.",
        actor: "Codex in gVisor",
        boundary: "Untrusted sandbox",
      },
      {
        node: "egress",
        edges: ["coder-egress"],
        title: "Request leaves through atenet-egress",
        detail:
          "The pod sends a placeholder credential to the egress gateway, which checks the destination against the route allowlist.",
        actor: "atenet-egress",
        boundary: "Sandbox egress wall",
      },
      {
        node: "dlp",
        edges: ["egress-dlp"],
        title: "egress-scan runs Betterleaks fail-closed",
        detail:
          "On selected routes (such as Hindsight and Bosun's browser), egress-scan inspects the request body before forwarding. A secret match or scanner failure blocks the call.",
        actor: "egress-scan (Betterleaks)",
        boundary: "DLP inspection",
      },
      {
        node: "hindsight",
        edges: ["dlp-hindsight"],
        title: "Hindsight stores agent notes separately",
        detail:
          "Clean calls reach Hindsight with real auth injected outside the pod. Direct coder notes stay tagged trust:agent, separate from merged code lessons.",
        actor: "Hindsight",
        boundary: "Shared memory",
      },
      {
        node: "control",
        edges: ["control-hindsight"],
        title: "Connector writes merged lessons post-merge",
        detail:
          "Durable code lessons bypass the sandbox altogether: factory-connector extracts and writes trust:merged entries only after a PR lands on main.",
        actor: "factory-connector",
        boundary: "Control plane",
      },
    ],
  },
  {
    id: "public-site",
    label: "Public site",
    kind: "Ingress",
    tagline:
      "jomcgi.dev serves straight from Cloudflare R2 with zero traffic to home.",
    steps: [
      {
        node: "cloudflare",
        edges: [],
        title: "Visitor opens jomcgi.dev",
        detail:
          "An assets-only Cloudflare Worker answers from the nearest edge node. Nothing touches home internet.",
        actor: "Visitor",
        boundary: "Public edge",
      },
      {
        node: "r2",
        edges: ["cf-r2"],
        title: "Worker reads R2 snapshots",
        detail:
          "Static pages, blog posts, hikes, and the 5-minute factory storyboard live as versioned HTML and JSON in R2.",
        actor: "jomcgi-site Worker",
        boundary: "Cloudflare R2",
      },
      {
        node: "state",
        edges: ["state-r2"],
        title: "Background mirror from Garage",
        detail:
          "Inside the cluster, CronJobs write sanitized JSON to Garage and factory-public mirrors it out to R2 on a schedule.",
        actor: "factory-public",
        boundary: "Outbound mirror only",
      },
    ],
  },
  {
    id: "friends-app",
    label: "Friends app",
    kind: "Ingress",
    tagline: "Single outbound tunnel with Authentik OIDC on by default.",
    steps: [
      {
        node: "cloudflare",
        edges: [],
        title: "Friend opens grimoire.jomcgi.dev",
        detail:
          "Cloudflare terminates TLS at the edge. No home IP or router port is open.",
        actor: "Friend browser",
        boundary: "Public edge",
      },
      {
        node: "tunnel",
        edges: ["cf-tunnel"],
        title: "Outbound cloudflared tunnel",
        detail:
          "All live cluster ingress rides one outbound tunnel started from inside the cluster.",
        actor: "cloudflared",
        boundary: "Home edge",
      },
      {
        node: "envoy",
        edges: ["tunnel-envoy"],
        title: "Envoy Gateway enforces Authentik OIDC",
        detail:
          "Every route passes through one gateway. Authentik checks membership in the grimoire-friends group, and admission policy blocks routes from skipping auth.",
        actor: "Envoy + Authentik",
        boundary: "Gateway auth wall",
      },
      {
        node: "apps",
        edges: ["envoy-apps"],
        title: "grimoire handles the request",
        detail:
          "The D&D campaign app runs in its own namespace with default-deny Cilium policies.",
        actor: "grimoire",
        boundary: "Cluster workload",
      },
      {
        node: "state",
        edges: ["apps-state"],
        title: "CloudNativePG and Garage",
        detail:
          "Campaign state sits in Postgres 18 with pgvector and durable assets in Garage (RF=2). In-app feedback goes to a private inbox so friend data stays off the public storyboard.",
        actor: "Postgres + Garage",
        boundary: "Cluster state",
      },
    ],
  },
  {
    id: "scotland-mcp",
    label: "Scotland MCP",
    kind: "Ingress",
    tagline:
      "Explicit unauthenticated route in Git with per-IP and assistant rate limits.",
    steps: [
      {
        node: "cloudflare",
        edges: [],
        title: "Claude or curl calls scotland-mcp",
        detail: "Streamable HTTP MCP and REST calls hit Cloudflare Edge first.",
        actor: "AI assistant / client",
        boundary: "Public edge",
      },
      {
        node: "tunnel",
        edges: ["cf-tunnel"],
        title: "Forwarded over the single tunnel",
        detail:
          "Requests cross into the cluster over the same outbound tunnel.",
        actor: "cloudflared",
        boundary: "Home edge",
      },
      {
        node: "envoy",
        edges: ["tunnel-envoy"],
        title: "Rate-limited public exception",
        detail:
          "Marked public in Git. Envoy applies 120 req/min per IP plus a shared 12,000 req/min bucket for Anthropic egress CIDRs so Claude users do not throttle each other.",
        actor: "Envoy Gateway",
        boundary: "Explicit policy exception",
      },
      {
        node: "apps",
        edges: ["envoy-apps"],
        title: "Stateless Go MCP server",
        detail:
          "Serves typed plan, check, light, aurora, and outlook tools instead of making models scrape HTML.",
        actor: "scotland-mcp",
        boundary: "Cluster workload",
      },
      {
        node: "r2",
        edges: ["apps-state", "state-r2"],
        passThrough: ["state"],
        title: "Backed by R2 snapshots",
        detail:
          "Reads precomputed mountain weather, daylight, and aurora snapshots produced by six hikes CronJobs and mirrored to R2.",
        actor: "R2 snapshot reader",
        boundary: "Read-only data",
      },
    ],
  },
  {
    id: "webhook-wake",
    label: "Webhook wakeup",
    kind: "Ingress",
    tagline:
      "Signed GitHub webhooks trigger Postgres NOTIFY instead of tight polling.",
    steps: [
      {
        node: "cloudflare",
        edges: [],
        title: "GitHub sends a signed webhook",
        detail:
          "A push, check pass, or review sends an HMAC-signed webhook to Cloudflare Edge.",
        actor: "GitHub -> Cloudflare",
        boundary: "Public edge",
      },
      {
        node: "tunnel",
        edges: ["cf-tunnel"],
        title: "Forwarded over cloudflared",
        detail:
          "Crosses into the cluster over the single outbound tunnel with no exposed home IP.",
        actor: "cloudflared",
        boundary: "Home edge",
      },
      {
        node: "envoy",
        edges: ["tunnel-envoy"],
        title: "Envoy routes the public webhook exception",
        detail:
          "Explicitly exempt from OIDC in Git so GitHub does not need a session cookie. Authentication moves to HMAC verification downstream.",
        actor: "Envoy Gateway",
        boundary: "Explicit policy exception",
      },
      {
        node: "control",
        edges: ["envoy-control"],
        title: "github-receiver writes Postgres and NOTIFY",
        detail:
          "github-receiver verifies the HMAC signature, writes the event to factory-db, and fires Postgres NOTIFY.",
        actor: "github-receiver",
        boundary: "HMAC verified",
      },
      {
        node: "reviewer",
        edges: ["control-reviewer"],
        title: "Reviewer wakes within seconds",
        detail:
          "NOTIFY wakes the reviewer right away, while a 10-minute reconcile poll still catches missed webhooks after a network blip.",
        actor: "factory-reviewer",
        boundary: "Control plane",
      },
    ],
  },
];

export interface AttackScenario {
  id: string;
  label: string;
  attempt: string;
  stoppedAt: number;
  verdict: string;
  why: string;
}

export const SECURITY_WALLS = [
  {
    id: "sandbox",
    title: "1. gVisor Sandbox",
    sub: "runsc kernel · fake tokens",
  },
  {
    id: "proxies",
    title: "2. Egress, DLP & Push",
    sub: "atenet · egress-scan · push-guard",
  },
  {
    id: "review",
    title: "3. Review Firewall",
    sub: "2nd GitHub App · human gate",
  },
  {
    id: "memory",
    title: "4. Merge-Gated Memory",
    sub: "Hindsight · 10/hr agent cap",
  },
] as const;

export const ATTACK_SCENARIOS: AttackScenario[] = [
  {
    id: "steal-keys",
    label: "Read env vars for API keys",
    attempt: "Agent runs env / cat /proc/self/environ to grab tokens.",
    stoppedAt: 0,
    verdict: "Nothing to steal",
    why: "Only placeholder strings like Authorization: Basic factory-placeholder exist inside the pod. Real tokens live in factory-broker outside the sandbox.",
  },
  {
    id: "dlp-leak",
    label: "Leak a secret to Hindsight",
    attempt:
      "Agent tries to write a credential or private key into Hindsight memory.",
    stoppedAt: 1,
    verdict: "Blocked by egress-scan (DLP)",
    why: "Selected outbound routes (including Hindsight and Bosun's browser) pass through egress-scan running Betterleaks fail-closed. Any matched secret or scanner error blocks the request before forwarding.",
  },
  {
    id: "force-push",
    label: "Force-push to main",
    attempt: "Agent tries git push --force origin HEAD:main to skip review.",
    stoppedAt: 1,
    verdict: "Rejected by push-guard",
    why: "All Git pushes go through push-guard, which blocks any branch outside factory/, scans Git blobs for leaked fingerprints, and enforces --force-with-lease.",
  },
  {
    id: "self-approve",
    label: "Edit REVIEW.md and self-approve",
    attempt:
      "Agent weakens review rules or CI scripts and asks the review bot to approve.",
    stoppedAt: 2,
    verdict: "Locked by exact-head human gate",
    why: "factory-review-broker runs in its own namespace with a separate GitHub App key. Any edit to REVIEW.md, CODEOWNERS, gate code, broker config, or CI scripts requires an exact-head approval from Joe.",
  },
  {
    id: "poison-memory",
    label: "Poison memory from a dead branch",
    attempt:
      "An abandoned branch tries to seed bad lessons into Hindsight for future runs.",
    stoppedAt: 3,
    verdict: "Blocked until merge",
    why: "Code lessons enter Hindsight only after a PR merges (trust:merged), written by factory-connector. A coder's own retain tool stays capped at 10 calls/hr and tagged trust:agent.",
  },
];

export type HealthState = "up" | "degraded" | "paused";

export interface OutageService {
  name: string;
  state: HealthState;
  note: string;
}

export interface OutageScenario {
  id: string;
  label: string;
  summary: string;
  nodesDown: string[];
  tunnelDown?: boolean;
  services: OutageService[];
}

export const CLUSTER_MACHINES = [
  { id: "r2", name: "Cloudflare R2", role: "public edge" },
  { id: "tunnel", name: "cloudflared", role: "outbound tunnel" },
  { id: "workstation", name: "workstation", role: "k3s + etcd + GPU" },
  { id: "agent-a", name: "agent node A", role: "k3s + etcd + gVisor" },
  { id: "agent-b", name: "agent node B", role: "k3s + etcd + gVisor" },
] as const;

export const OUTAGE_SCENARIOS: OutageScenario[] = [
  {
    id: "healthy",
    label: "Normal operation",
    summary:
      "Three k3s servers share embedded etcd quorum. One is my workstation; two run sandboxed workers.",
    nodesDown: [],
    services: [
      {
        name: "jomcgi.dev (R2)",
        state: "up",
        note: "Served from Cloudflare edge",
      },
      { name: "etcd & k3s API", state: "up", note: "3/3 servers in quorum" },
      {
        name: "Postgres (4 clusters)",
        state: "up",
        note: "3 HA + 1 single-instance",
      },
      {
        name: "Garage S3 (2 clusters)",
        state: "up",
        note: "Main RF=2 · Snapshots RF=1",
      },
      {
        name: "Live cluster apps",
        state: "up",
        note: "Serving via outbound tunnel",
      },
    ],
  },
  {
    id: "kill-node",
    label: "Lose one node",
    summary:
      "One server drops offline. Kubernetes keeps quorum and public pages stay up; only single-instance grimoire or local ephemeral snapshots feel it.",
    nodesDown: ["agent-a"],
    services: [
      {
        name: "jomcgi.dev (R2)",
        state: "up",
        note: "No home origin dependency",
      },
      {
        name: "etcd & k3s API",
        state: "up",
        note: "2/3 servers keep quorum",
      },
      {
        name: "Postgres (4 clusters)",
        state: "degraded",
        note: "3 fail over; grimoire runs 1 instance",
      },
      {
        name: "Garage S3 (2 clusters)",
        state: "degraded",
        note: "RF=2 keeps serving reads; lost RF=1 sessions restart fresh",
      },
      {
        name: "Live cluster apps",
        state: "up",
        note: "Rescheduled onto the remaining 2 nodes",
      },
    ],
  },
  {
    id: "cut-wan",
    label: "Home internet or power outage",
    summary:
      "The home cluster is unreachable from outside. jomcgi.dev keeps serving from Cloudflare R2 while live apps pause until cloudflared reconnects.",
    nodesDown: ["workstation", "agent-a", "agent-b"],
    tunnelDown: true,
    services: [
      {
        name: "jomcgi.dev (R2)",
        state: "up",
        note: "Online on Cloudflare Workers + R2",
      },
      {
        name: "etcd & k3s API",
        state: "paused",
        note: "Offline until power returns",
      },
      {
        name: "Postgres (4 clusters)",
        state: "paused",
        note: "WAL stays intact on NVMe + backups",
      },
      {
        name: "Garage S3 (2 clusters)",
        state: "paused",
        note: "Waits for power and network",
      },
      {
        name: "Live cluster apps",
        state: "paused",
        note: "Paused; queued jobs resume on reconnect",
      },
    ],
  },
];

export type SlideId =
  | "overview"
  | "service-map"
  | "sandbox-boundaries"
  | "failure-modes"
  | "designed-solutions";

export interface WalkthroughSlide {
  id: SlideId;
  num: string;
  label: string;
}

export const WALKTHROUGH_SLIDES: WalkthroughSlide[] = [
  { id: "overview", num: "01", label: "Overview" },
  { id: "service-map", num: "02", label: "Service map" },
  { id: "sandbox-boundaries", num: "03", label: "Sandbox boundaries" },
  { id: "failure-modes", num: "04", label: "Failure modes" },
  { id: "designed-solutions", num: "05", label: "Designed solutions" },
];

export const OVERVIEW_PILLARS = [
  {
    stat: "3 k3s nodes",
    title: "Embedded etcd at home",
    detail:
      "My workstation plus two worker nodes run 4 CloudNativePG clusters, 2 Garage S3 clusters, and ArgoCD GitOps.",
  },
  {
    stat: "0 real keys in pods",
    title: "gVisor coders + egress DLP",
    detail:
      "1-32 sandboxed workers only see placeholder tokens. atenet-egress, egress-scan (Betterleaks), and push-guard hold the real boundary.",
  },
  {
    stat: "R2 edge + 1 tunnel",
    title: "No open home ports",
    detail:
      "jomcgi.dev serves straight from Cloudflare R2. Live cluster apps ride one outbound cloudflared tunnel behind Authentik OIDC.",
  },
] as const;
