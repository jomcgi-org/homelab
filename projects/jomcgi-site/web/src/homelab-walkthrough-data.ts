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
  | "pushguard"
  | "state"
  | "llms"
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
  | "coder-egress"
  | "egress-llms"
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
    y: 306,
    w: 184,
    h: 56,
  },
  {
    id: "egress",
    title: "atenet-egress",
    subtitle: "key swap · scan",
    x: 608,
    y: 148,
    w: 128,
    h: 56,
  },
  {
    id: "pushguard",
    title: "push-guard",
    subtitle: "factory/ · blob scan",
    x: 608,
    y: 248,
    w: 128,
    h: 56,
  },
  {
    id: "state",
    title: "Postgres + Garage",
    subtitle: "4 PG · 2 S3",
    x: 772,
    y: 66,
    w: 134,
    h: 54,
  },
  {
    id: "llms",
    title: "LLM APIs",
    subtitle: "Codex · Claude",
    x: 772,
    y: 148,
    w: 134,
    h: 56,
  },
  {
    id: "github",
    title: "GitHub + CI",
    subtitle: "PRs · BuildBuddy",
    x: 772,
    y: 248,
    w: 134,
    h: 56,
  },
];

export const MAP_EDGES: MapEdge[] = [
  { id: "cf-r2", points: "96,132 96,286" },
  { id: "cf-tunnel", points: "164,103 184,103 184,126 204,126" },
  { id: "tunnel-envoy", points: "271,154 271,204" },
  { id: "envoy-apps", points: "338,220 356,220 356,93 382,93" },
  { id: "envoy-control", points: "338,238 364,238 364,171 382,171" },
  { id: "apps-state", points: "566,93 772,93" },
  {
    id: "state-r2",
    points: "839,66 839,42 12,42 12,315 28,315",
    dashed: true,
  },
  { id: "control-coder", points: "474,198 474,224" },
  {
    id: "control-reviewer",
    points: "382,184 372,184 372,334 382,334",
    dashed: true,
  },
  { id: "coder-egress", points: "566,242 588,242 588,176 608,176" },
  { id: "egress-llms", points: "736,176 772,176" },
  { id: "coder-push", points: "566,262 588,262 588,276 608,276" },
  { id: "push-github", points: "736,276 772,276" },
  { id: "github-reviewer", points: "839,304 839,334 566,334" },
  {
    id: "reviewer-coder",
    points: "474,362 474,382 356,382 356,252 382,252",
    dashed: true,
  },
];

export const JOURNEYS: Journey[] = [
  {
    id: "public-site",
    label: "Public site",
    kind: "Ingress",
    tagline:
      "Zero home traffic: jomcgi.dev serves straight from Cloudflare R2.",
    steps: [
      {
        node: "cloudflare",
        edges: [],
        title: "Visitor hits jomcgi.dev",
        detail:
          "An assets-only Cloudflare Worker answers from the nearest edge node. Nothing crosses into home internet.",
        actor: "Anonymous visitor",
        boundary: "Public edge",
      },
      {
        node: "r2",
        edges: ["cf-r2"],
        title: "Worker reads R2 snapshots",
        detail:
          "Static pages, blog posts, hikes, and the 5-minute factory storyboard all live as versioned JSON and HTML in R2.",
        actor: "jomcgi-site Worker",
        boundary: "Cloudflare R2",
      },
      {
        node: "state",
        edges: ["state-r2"],
        title: "Background mirror from Garage",
        detail:
          "Inside the cluster, CronJobs write sanitized JSON to Garage and factory-public pushes it out to R2 on a schedule.",
        actor: "factory-public",
        boundary: "Outbound mirror only",
      },
    ],
  },
  {
    id: "friends-app",
    label: "Friends app (grimoire)",
    kind: "Ingress",
    tagline: "Single outbound tunnel + Authentik OIDC by default.",
    steps: [
      {
        node: "cloudflare",
        edges: [],
        title: "Friend opens grimoire.jomcgi.dev",
        detail:
          "Cloudflare terminates TLS at the edge. No home IP or router port is exposed.",
        actor: "Friend browser",
        boundary: "Public edge",
      },
      {
        node: "tunnel",
        edges: ["cf-tunnel"],
        title: "Outbound cloudflared tunnel",
        detail:
          "All live cluster ingress rides one outbound tunnel initiated from inside the cluster.",
        actor: "cloudflared",
        boundary: "Home edge",
      },
      {
        node: "envoy",
        edges: ["tunnel-envoy"],
        title: "Envoy Gateway enforces Authentik OIDC",
        detail:
          "One gateway is the choke point. Authentik requires membership in the grimoire-friends group, and admission policy blocks rogue routes from skipping auth.",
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
        title: "CloudNativePG + Garage",
        detail:
          "Campaign state lives in Postgres 18 with pgvector and durable assets in Garage (RF=2). In-app feedback goes to a private inbox so friend data never hits the public storyboard.",
        actor: "Postgres + Garage",
        boundary: "Cluster state",
      },
    ],
  },
  {
    id: "scotland-mcp",
    label: "Public API (scotland-mcp)",
    kind: "Ingress",
    tagline:
      "Explicit unauthenticated route in Git with per-IP and assistant rate limits.",
    steps: [
      {
        node: "cloudflare",
        edges: [],
        title: "Claude or curl calls scotland-mcp",
        detail:
          "Streamable HTTP MCP and REST requests hit Cloudflare Edge first.",
        actor: "AI assistant / client",
        boundary: "Public edge",
      },
      {
        node: "tunnel",
        edges: ["cf-tunnel"],
        title: "Forwarded over the single tunnel",
        detail:
          "Traffic crosses into the cluster over the same outbound tunnel.",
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
          "Exposes typed plan, check, light, aurora, and outlook tools instead of making models scrape HTML.",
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
    id: "factory-job",
    label: "Factory job (ticket to deploy)",
    kind: "Job",
    tagline: "Separate bots code, push, review, and deploy each change.",
    steps: [
      {
        node: "control",
        edges: [],
        title: "Ticket claimed from itsaplan",
        detail:
          "Work enters from /decide cards, Discord (Bosun), scheduled planners, or my notes. factory-connector claims up to 30 issues at once.",
        actor: "factory-connector",
        boundary: "Control plane",
      },
      {
        node: "coder",
        edges: ["control-coder"],
        title: "gVisor coder writes the patch",
        detail:
          "An autoscaling worker pool (1-32 pods) runs Codex (gpt-6.2-astra) inside a gVisor sandbox with default-deny networking and placeholder tokens.",
        actor: "Codex in gVisor",
        boundary: "Untrusted sandbox",
      },
      {
        node: "egress",
        edges: ["coder-egress"],
        title: "atenet-egress swaps real tokens outside",
        detail:
          "The sandbox sends fake credentials. Outside the pod, atenet-egress attaches real API keys on allowlisted routes, and Betterleaks scans selected routes fail-closed.",
        actor: "atenet-egress + scan",
        boundary: "Sandbox egress wall",
      },
      {
        node: "llms",
        edges: ["egress-llms"],
        title: "Model call completes",
        detail:
          "Only the proxy talks to frontier LLM APIs. Real API keys never enter the sandbox's memory or filesystem.",
        actor: "LLM API",
        boundary: "External API",
      },
      {
        node: "pushguard",
        edges: ["coder-push"],
        title: "push-guard validates the Git push",
        detail:
          "Intercepts every push, enforces the factory/ branch prefix, scans Git blobs for fingerprints, and rewrites to --force-with-lease.",
        actor: "push-guard",
        boundary: "Git write gate",
      },
      {
        node: "github",
        edges: ["push-github"],
        title: "PR opens + BuildBuddy runs Bazel CI",
        detail:
          "factory-connector opens the PR as jomcgi-factory[bot]. BuildBuddy builds non-root amd64 apko images and runs tests in parallel.",
        actor: "jomcgi-factory[bot]",
        boundary: "GitHub + BuildBuddy",
      },
      {
        node: "reviewer",
        edges: ["github-reviewer", "reviewer-coder"],
        title: "2nd bot reviews, ArgoCD deploys, Hindsight learns",
        detail:
          "Up to 12 Codex reviewers (gpt-6.2-sol) run under a separate GitHub App with read-only git access. After merge, ArgoCD rolls out and only merged PRs write code lessons into Hindsight.",
        actor: "jomcgi-factory-review[bot] + ArgoCD",
        boundary: "Approval & deploy wall",
      },
    ],
  },
  {
    id: "webhook-wake",
    label: "Webhook wakeup",
    kind: "Ingress",
    tagline:
      "Signed GitHub webhooks trigger Postgres NOTIFY instead of blind polling.",
    steps: [
      {
        node: "cloudflare",
        edges: [],
        title: "GitHub fires signed webhook to Cloudflare",
        detail:
          "A push, check pass, or review emits an HMAC-signed webhook toward the public edge.",
        actor: "GitHub -> Cloudflare",
        boundary: "Public edge",
      },
      {
        node: "tunnel",
        edges: ["cf-tunnel"],
        title: "Forwarded over outbound cloudflared tunnel",
        detail:
          "Passes over the single outbound tunnel without exposing a home IP.",
        actor: "cloudflared",
        boundary: "Home edge",
      },
      {
        node: "envoy",
        edges: ["tunnel-envoy"],
        title: "Envoy routes public webhook exception",
        detail:
          "Explicitly exempt from OIDC in Git so GitHub does not need a browser cookie; auth moves to HMAC verification downstream.",
        actor: "Envoy Gateway",
        boundary: "Explicit policy exception",
      },
      {
        node: "control",
        edges: ["envoy-control"],
        title: "github-receiver writes Postgres + NOTIFY",
        detail:
          "github-receiver verifies the HMAC signature, writes the event to factory-db, and fires Postgres NOTIFY.",
        actor: "github-receiver",
        boundary: "HMAC verified",
      },
      {
        node: "reviewer",
        edges: ["control-reviewer"],
        title: "Reviewer wakes in seconds",
        detail:
          "NOTIFY wakes the reviewer immediately, while a 10-minute reconcile poll still catches missed deliveries if home internet blips.",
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
    title: "2. Egress & Push Proxies",
    sub: "atenet-egress · push-guard",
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
    label: "Dump env vars for API keys",
    attempt: "Agent runs env / cat /proc/self/environ to exfiltrate tokens.",
    stoppedAt: 0,
    verdict: "Nothing to steal",
    why: "Only placeholder strings like Authorization: Basic factory-placeholder exist inside the pod. Real tokens live in factory-broker outside the sandbox.",
  },
  {
    id: "force-push",
    label: "Force-push directly to main",
    attempt: "Agent tries git push --force origin HEAD:main to skip review.",
    stoppedAt: 1,
    verdict: "Rejected by push-guard",
    why: "All Git traffic goes through push-guard, which blocks any branch outside factory/, scans blobs for leaked fingerprints, and enforces --force-with-lease.",
  },
  {
    id: "self-approve",
    label: "Edit REVIEW.md and self-approve",
    attempt:
      "Agent weakens review rules or CI scripts and asks the review bot to approve.",
    stoppedAt: 2,
    verdict: "Locked by exact-head human gate",
    why: "factory-review-broker lives in its own namespace with a separate GitHub App key. Any edit to REVIEW.md, CODEOWNERS, gate code, broker config, or CI scripts requires an exact-head approval from Joe.",
  },
  {
    id: "poison-memory",
    label: "Poison shared agent memory",
    attempt:
      "An abandoned branch tries to write bad lessons into Hindsight for future runs.",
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
    label: "All healthy",
    summary:
      "Three k3s servers share embedded etcd quorum. One is my workstation; two run sandboxed agents.",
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
    label: "Kill one node",
    summary:
      "Pulling power on one server keeps Kubernetes quorum and public pages up. Only single-instance grimoire or local ephemeral snapshots feel it.",
    nodesDown: ["agent-a"],
    services: [
      { name: "jomcgi.dev (R2)", state: "up", note: "Zero origin dependency" },
      {
        name: "etcd & k3s API",
        state: "up",
        note: "2/3 servers keep quorum",
      },
      {
        name: "Postgres (4 clusters)",
        state: "degraded",
        note: "3 fail over; grimoire has 1 instance",
      },
      {
        name: "Garage S3 (2 clusters)",
        state: "degraded",
        note: "RF=2 keeps serving reads; lost RF=1 sessions restart fresh",
      },
      {
        name: "Live cluster apps",
        state: "up",
        note: "Rescheduled on remaining 2 nodes",
      },
    ],
  },
  {
    id: "cut-wan",
    label: "Cut home internet / power",
    summary:
      "Home goes completely dark. The public site stays online on Cloudflare R2; inbound apps pause until cloudflared reconnects.",
    nodesDown: ["workstation", "agent-a", "agent-b"],
    tunnelDown: true,
    services: [
      {
        name: "jomcgi.dev (R2)",
        state: "up",
        note: "100% up on Cloudflare Workers + R2",
      },
      {
        name: "etcd & k3s API",
        state: "paused",
        note: "Local only until power returns",
      },
      {
        name: "Postgres (4 clusters)",
        state: "paused",
        note: "WAL intact on NVMe + backups",
      },
      {
        name: "Garage S3 (2 clusters)",
        state: "paused",
        note: "Waits for power / network",
      },
      {
        name: "Live cluster apps",
        state: "paused",
        note: "Paused; queued jobs resume on reconnect",
      },
    ],
  },
  {
    id: "dec3-nvme",
    label: "Dec 3 NVMe saturation (fixed)",
    summary:
      "Real incident: Garage's second copy of agent snapshots (~21 MB/s) collided with a Postgres replica catch-up on my workstation and stalled the kubelet. Fix: split Garage into durable RF=2 and ephemeral RF=1 on the two agent nodes.",
    nodesDown: ["workstation"],
    services: [
      {
        name: "jomcgi.dev (R2)",
        state: "up",
        note: "Unaffected on Cloudflare edge",
      },
      {
        name: "etcd & k3s API",
        state: "up",
        note: "2 agent nodes kept quorum",
      },
      {
        name: "Postgres (4 clusters)",
        state: "degraded",
        note: "Replica catch-up triggered disk contention",
      },
      {
        name: "Garage S3 (2 clusters)",
        state: "up",
        note: "Now split: durable RF=2 vs agent snapshots RF=1",
      },
      {
        name: "Live cluster apps",
        state: "up",
        note: "Workstation no longer takes agent snapshot writes",
      },
    ],
  },
];
