// Copy for /homelab, the living overview of the homelab repository.
//
// This page replaced the rendered Docs section. Per-project detail stays in
// the repository, where it is versioned with the code; this page says what
// runs today, how a threat is contained, and where to read more. Keep it at
// that altitude: no findings, hostnames or tracker ids. `public_content.py`
// guards the repository's public docs, and homelab.test.tsx applies the same
// markers to this copy.
//
// `source` names where the repository states a fact: a document, or the project
// directory whose README or architecture notes state it. The page does not show
// it. homelab.test.tsx fails when a source is gone, and when a directory of
// `projects/` is missing from the page.

export const REPO = "https://github.com/jomcgi-org/homelab";
export const repoFile = (path: string) => `${REPO}/blob/main/${path}`;
export const repoDir = (path: string, ref = "main") =>
  `${REPO}/tree/${ref}/${path}`;
/** The tag that keeps the code deleted with the cloud hub (HOME-262). */
export const HUB_FINAL = "hub-final";

/** The day someone last checked every statement on the page. Bump it only
 * after reading the page against the repository. */
export const REVIEWED = "2026-12-26";
/** A page older than this says so at the top. */
export const STALE_AFTER_DAYS = 90;

const DAY = 86_400_000;
/** Whole days from the review date to `now`, never negative. */
export function reviewAge(reviewed: string, now: number): number {
  return Math.max(0, Math.floor((now - Date.parse(reviewed)) / DAY));
}
export const isStale = (reviewed: string, now: number) =>
  reviewAge(reviewed, now) > STALE_AFTER_DAYS;

export const intro =
  "A small cluster at home runs a software factory: it takes work from a tracker, opens pull requests, and ships what passes review. This page is the current overview. The detail lives in the repository, and the history lives in the blog.";

/** Paths of the repository that state a fact, from its root. */
export type Source = string[];

export interface Path {
  id: string;
  title: string;
  /** One line on what the path is for. */
  summary: string;
  steps: string[];
  source: Source;
}

/** The three routes that matter for safety, drawn as steps in order. */
export const paths: Path[] = [
  {
    id: "visit",
    title: "A visitor reads a page",
    summary: "Static files on Cloudflare. No request reaches a cluster.",
    steps: ["Visitor", "Cloudflare", "Static site"],
    source: ["projects/jomcgi-site"],
  },
  {
    id: "change",
    title: "A change reaches the cluster",
    summary: "What merges is what runs, so the merge is the guarded step.",
    steps: [
      "Pull request",
      "Checks and factory review",
      "Merge queue",
      "main",
      "ArgoCD",
      "Cluster",
    ],
    source: ["README.md", "docs/THREAT-MODEL.md"],
  },
  {
    id: "task",
    title: "An agent does a task",
    summary:
      "The agent holds placeholders. Real credentials are added outside the sandbox.",
    steps: [
      "Task from the tracker",
      "Sandboxed agent",
      "Patch",
      "Apply worker",
      "Push guard",
      "GitHub",
    ],
    source: ["docs/THREAT-MODEL.md", "projects/factory"],
  },
];

export const layout: { title: string; body: string; source: Source }[] = [
  {
    title: "Home cluster",
    body: "Three k3s servers and three k3s agents run the factory and its tools. ArgoCD deploys the platform from Git.",
    source: ["projects/home-cluster"],
  },
  {
    title: "Cloud hub",
    body: `The cloud hub was retired on 2026-11-25. Its code is kept at the ${HUB_FINAL} tag.`,
    source: ["README.md", "projects/home-cluster"],
  },
  {
    title: "This site",
    body: "Static files served by a Cloudflare Worker. No script runs per request, and no public request reaches a cluster.",
    source: ["projects/jomcgi-site"],
  },
];

export interface Principle {
  id: string;
  title: string;
  body: string;
  source: Source;
}

export const containmentIntro =
  "The design assumes something will go wrong: an agent reads hostile text, a dependency is compromised, a token leaks, a bad change merges. The question for each is how far it can reach. Controls are layered so that one failure stays in one place.";

export const principles: Principle[] = [
  {
    id: "edge",
    title: "Nothing listens openly",
    body: "Services are published to the internet only through an outbound Cloudflare tunnel. The servers drop inbound traffic by default. Sign-in is enforced at the gateway by default, and the threat model lists the approved public routes.",
    source: ["docs/THREAT-MODEL.md", "README.md", "projects/home-cluster"],
  },
  {
    id: "agents",
    title: "Agents hold nothing worth stealing",
    body: "Each factory agent runs in a gVisor sandbox with no cluster identity and only placeholder credentials. Outbound calls pass an egress gateway, and a broker relays model calls, so credentials never enter the sandbox. A coding agent returns a patch, and an apply worker checks and pushes it. A GitHub token names one repository and its permissions, and a coding agent never holds one.",
    source: ["docs/THREAT-MODEL.md", "README.md", "projects/factory"],
  },
  {
    id: "merge",
    title: "One merge is not enough",
    body: "The main branch needs the checks pr-checks and factory review on the exact commit, through a merge queue. The reviewer reports findings, code computes the verdict, and the rules come from the base branch, so a change cannot loosen the rules that judge it. Only CI can raise deployment pins.",
    source: ["docs/THREAT-MODEL.md", "README.md"],
  },
  {
    id: "services",
    title: "Each service reaches only what it needs",
    body: "Network policy denies by default. Each service has its own database credentials. Storage is claimed by namespace, and admission policies decide which namespaces may attach routes or claim buckets.",
    source: ["docs/THREAT-MODEL.md", "projects/factory"],
  },
  {
    id: "text",
    title: "Untrusted text is data",
    body: "Issue text, web pages and logs are treated as hostile input. A factory agent reaches only its artifacts service and the broker, and an apply worker checks its result before using it.",
    source: ["docs/THREAT-MODEL.md"],
  },
  {
    id: "output",
    title: "Public output goes through one door",
    body: "The site publishes an allowlist of objects, and a CI check rejects internal addresses and credentials in public docs. Agent memory is private and stays out of the public repository and site.",
    source: ["docs/THREAT-MODEL.md", "docs/security.md"],
  },
  {
    id: "operators",
    title: "Operators get short, narrow credentials",
    body: "Operator sessions use scoped, short-lived tokens. The admin certificate is for break-glass use only. Nodes hold no registry credentials, and a host firewall limits who can reach them.",
    source: ["AGENTS.md", "docs/THREAT-MODEL.md", "projects/home-cluster"],
  },
  {
    id: "recovery",
    title: "Recovery is part of the design",
    body: "The control plane tolerates the loss of one server. CloudNativePG databases archive continuously, and a failed change rolls back by reverting it.",
    source: ["AGENTS.md", "projects/home-cluster"],
  },
];

export interface Position {
  who: string;
  reach: string;
  source: Source;
}

/** The attacker positions from the threat model, with the reach each has by
 * design. These are design claims, not test results. */
export const positions: Position[] = [
  {
    who: "Anonymous internet",
    reach:
      "Sign-in pages and the approved public routes, which the threat model lists. There are no open inbound ports.",
    source: ["docs/THREAT-MODEL.md", "projects/home-cluster"],
  },
  {
    who: "A prompt-injected agent",
    reach:
      "One sandbox, the egress gateway and DNS. It returns a patch. An apply worker opens the pull request, which still needs review.",
    source: ["docs/THREAT-MODEL.md", "projects/factory"],
  },
  {
    who: "A compromised dependency",
    reach:
      "It can only arrive in a pull request, so it meets the same checks and review.",
    source: ["docs/THREAT-MODEL.md", "projects/factory"],
  },
  {
    who: "One bad merge",
    reach:
      "The cluster, because what merges is what runs. This is why the merge is the most guarded step. A revert rolls it back.",
    source: ["docs/THREAT-MODEL.md", "AGENTS.md"],
  },
  {
    who: "A compromised pod",
    reach:
      "Its own network position, identity and data. Policy denies the rest by default.",
    source: ["docs/THREAT-MODEL.md"],
  },
  {
    who: "A device on the home network",
    reach:
      "The host firewall drops inbound traffic, and operator sessions use short-lived tokens.",
    source: ["projects/home-cluster"],
  },
];

export const limits: { text: string; source: Source }[] = [
  {
    text: "The factory does not have its own STPA security analysis yet. It is planned.",
    source: ["docs/THREAT-MODEL.md"],
  },
  {
    text: "Findings from audits are tracked privately and fixed through the normal path. They are not listed here.",
    source: ["docs/THREAT-MODEL.md", "docs/security.md"],
  },
];

export const method = {
  body: `Deep analysis uses STPA, which starts from the losses that matter and asks how each control could fail, including the ones that look sound. The retired monolith and the retired EmberVM sandbox each have one at the ${HUB_FINAL} tag. The factory's is next.`,
  source: ["docs/agents/stpa.md", "README.md"],
  links: [
    {
      label: "Threat model",
      href: repoFile("docs/THREAT-MODEL.md"),
      source: ["docs/THREAT-MODEL.md"],
    },
    {
      label: "Security controls",
      href: repoFile("docs/security.md"),
      source: ["docs/security.md"],
    },
  ],
};

export type Status =
  "live" | "moving" | "not-deployed" | "experiment" | "retired";
export const STATUS_LABEL: Record<Status, string> = {
  live: "Live",
  moving: "Moving",
  "not-deployed": "Not deployed",
  experiment: "Experiment",
  retired: "Retired",
};

export interface Project {
  name: string;
  what: string;
  status: Status;
  /** A directory in the repository. */
  path: string;
  /** The git ref that holds the directory, when it is not on main. */
  ref?: string;
}

export interface ProjectGroup {
  title: string;
  projects: Project[];
}

export const groups: ProjectGroup[] = [
  {
    title: "The factory",
    projects: [
      {
        name: "factory",
        what: "Takes work from the tracker, runs coding agents in sandboxes, and reviews and lands pull requests.",
        status: "live",
        path: "projects/factory",
      },
      {
        name: "home-cluster",
        what: "The home cluster: its nodes, edge, storage, recovery and the platform apps ArgoCD deploys.",
        status: "live",
        path: "projects/home-cluster",
      },
      {
        name: "factory-storyboard",
        what: "The snapshot contract and fixtures behind the public Factory page.",
        status: "live",
        path: "projects/factory-storyboard",
      },
      {
        name: "capacity-forecast",
        what: "Reports each week which memory requests of steady services to change.",
        status: "live",
        path: "projects/capacity-forecast",
      },
      {
        name: "bosun",
        what: "Standalone Helm chart, Argo CD Application and runtime helpers for Bosun on Factory v2 Agent Substrate pools.",
        status: "live",
        path: "projects/bosun",
      },
      {
        name: "factory-landing",
        what: "Private landing page.",
        status: "live",
        path: "projects/factory-landing",
      },
      {
        name: "factory-public",
        what: "Garage bucket and R2 mirror for public factory data.",
        status: "live",
        path: "projects/factory-public",
      },
      {
        name: "hindsight",
        what: "Hindsight memory service of the factory; no factory turn uses it yet.",
        status: "live",
        path: "projects/hindsight",
      },
      {
        name: "hindsight-discord",
        what: "Hindsight memory bank for the Discord agents.",
        status: "live",
        path: "projects/hindsight-discord",
      },
      {
        name: "session-mesh",
        what: "Live session mesh control plane, adapters and homelab bridges.",
        status: "live",
        path: "projects/session-mesh",
      },
    ],
  },
  {
    title: "Public apps",
    projects: [
      {
        name: "jomcgi-site",
        what: "This site, built as static files and served by a Cloudflare Worker.",
        status: "live",
        path: "projects/jomcgi-site",
      },
      {
        name: "hikes",
        what: "Scottish walks with their weather windows.",
        status: "live",
        path: "projects/hikes",
      },
      {
        name: "stars-forecast",
        what: "Dark-sky sites and the nights worth going out.",
        status: "live",
        path: "projects/stars-forecast",
      },
      {
        name: "scotland-connector",
        what: "Walk and stargazing answers for AI assistants, over a public MCP endpoint.",
        status: "live",
        path: "projects/scotland-connector",
      },
      {
        name: "trips",
        what: "Trips day by day, with photos.",
        status: "not-deployed",
        path: "projects/trips",
      },
      {
        name: "grimoire",
        what: "A reader and campaign manager for open tabletop rules.",
        status: "moving",
        path: "projects/grimoire",
      },
    ],
  },
  {
    title: "The cloud hub",
    projects: [
      {
        name: "monolith",
        what: "The personal knowledge graph, chat agent and tools behind most of the older services.",
        status: "retired",
        path: "projects/monolith",
        ref: HUB_FINAL,
      },
      {
        name: "mcp",
        what: "The gateway that lets AI clients reach the monolith's tools with one sign-in.",
        status: "retired",
        path: "projects/mcp",
        ref: HUB_FINAL,
      },
    ],
  },
  {
    title: "Tools and experiments",
    projects: [
      {
        name: "home-assistant",
        what: "Home Assistant and Zigbee2MQTT.",
        status: "live",
        path: "projects/home-assistant",
      },
      {
        name: "inference",
        what: "CPU embedding service for Grimoire using voyage-4-nano.",
        status: "live",
        path: "projects/inference",
      },
      {
        name: "roam",
        what: "Isolated Pi Roam host behind Authentik admins-only sign-in.",
        status: "live",
        path: "projects/roam",
      },
      {
        name: "live-app",
        what: "Node runtime for one page that admins can change while it runs in an ate sandbox, with shared state and version restore; no app runs yet.",
        status: "not-deployed",
        path: "projects/live-app",
      },
      {
        name: "personal-mcp",
        what: "Cluster-internal, read-only Go MCP service for Home Assistant, staged off with zero external ingress.",
        status: "not-deployed",
        path: "projects/personal-mcp",
      },
      {
        name: "sextant",
        what: "Generates type-safe Go state machines for Kubernetes operators, so an invalid transition is a compile error.",
        status: "retired",
        path: "projects/sextant",
        ref: HUB_FINAL,
      },
      {
        name: "oom-inference",
        what: "Serves a 125B-parameter model from a 24 GB GPU. See the blog post.",
        status: "retired",
        path: "projects/oom-inference",
        ref: HUB_FINAL,
      },
      {
        name: "operators",
        what: "Keeps the OCI model cache operator, which mounts Hugging Face models from a registry. It has no deployment today.",
        status: "retired",
        path: "projects/operators",
        ref: HUB_FINAL,
      },
      {
        name: "model-bench",
        what: "Screened budget models on tasks from this repository.",
        status: "retired",
        path: "projects/model-bench",
        ref: HUB_FINAL,
      },
      {
        name: "embervm",
        what: "Firecracker orchestration, a private Lambda on owned metal. Retired in November 2026. The blog keeps its story.",
        status: "retired",
        path: "projects/embervm",
        ref: HUB_FINAL,
      },
    ],
  },
];

export const allProjects = groups.flatMap((group) => group.projects);
