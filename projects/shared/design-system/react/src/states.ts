/** The key and the word of each state of work: the kit README, "States". */
export const WORDS = {
  queued: "Queued",
  running: "Running",
  review: "In review",
  blocked: "Blocked",
  failed: "Failed",
  merged: "Merged",
  shipped: "Shipped",
} as const;

export type StateKey = keyof typeof WORDS;
