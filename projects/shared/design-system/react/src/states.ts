/** The key and the word of each state of work: the kit README, "States". */
export const WORDS = {
  queued: "Queued",
  running: "Running",
  review: "In review",
  merging: "Merging",
  merged: "Merged",
  shipped: "Shipped",
  blocked: "Blocked",
  failed: "Failed",
  stopped: "Stopped",
} as const;

export type StateKey = keyof typeof WORDS;
