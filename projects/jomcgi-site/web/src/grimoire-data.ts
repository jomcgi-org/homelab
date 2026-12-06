// The public Grimoire pitch (HOME-397). The wording is Joe's own, from the
// hub landing page at tag hub-final. Nothing here comes from a book: the
// hub's scroll story showed one scanned page and its extracted text, and
// that stays out of this site. The demo creature is invented.

/** The live Grimoire host (projects/grimoire/ARCHITECTURE.md "Page
 * ownership"). The campaign app holds its root; the gated library answers
 * under /library. This site links it only while the Grimoire section is
 * live. */
export const LIVE_ORIGIN = "https://grimoire.jomcgi.dev";

export const REPLAY_PATH = "/grimoire/chat";

/* The approved transcript file's address on this site's own origin, or null
 * while no recording is approved. A recording is an operator-scripted
 * session that Joe approves; the change that sets this address is the record
 * of that approval. The file follows components/chat-replay-transcript.ts,
 * and its name carries its version, so a new recording has a new address. */
export const REPLAY_TRANSCRIPT: `/${string}.json` | null = null;

export const lede =
  "Scan a sourcebook, then ask it questions and get answers with the page they came from. Every player sees only what their DM has shared.";

export const links = [
  { label: "Watch a recorded chat", href: REPLAY_PATH },
  { label: "Browse the library", href: `${LIVE_ORIGIN}/library` },
  { label: "Explore the world", href: `${LIVE_ORIGIN}/library/world` },
];

export const steps = [
  {
    title: "Reading the page.",
    body: "The scan gets picked apart into headers, columns, asides and art.",
  },
  {
    title: "Broken into passages.",
    body: "The page becomes readable passages in the right order, each tagged with the section it came from.",
  },
  {
    title: "Who and what is on the page.",
    body: "Every character, place and item gets picked out, along with how they connect.",
  },
  {
    title: "The whole library.",
    body: "Every book in the library gets the same treatment.",
  },
  {
    title: "Grounded answers.",
    body: "Every claim shows what it drew on.",
  },
];

const creature = {
  name: "Vellum Lurker",
  kind: "Medium aberration",
  opening:
    "A predator that folds itself flat between the pages of unattended books.",
};

export interface Grant {
  /** How much the DM shared with this player. */
  scope: string;
  name: string;
  kind?: string;
  stats?: string;
  opening?: string;
  rest: string;
}

/** One invented creature, as three players see it. */
export const grants: Grant[] = [
  {
    scope: "Full",
    ...creature,
    stats: "AC 15 / HP 66 / CR 4",
    rest: "Vulnerable to fire; regenerates in libraries.",
  },
  {
    scope: "Partial",
    ...creature,
    stats: "AC, HP and CR hidden",
    rest: "The rest is hidden.",
  },
  {
    scope: "Name only",
    name: creature.name,
    rest: "You recognise the name. Nothing more.",
  },
];
