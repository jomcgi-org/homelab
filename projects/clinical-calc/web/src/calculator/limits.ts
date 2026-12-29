import type { LimitStatus } from "../wasm/types";

/** The words for each state from the limit on. Below it there are none. */
export const LIMIT_WORDS: Record<LimitStatus, string | null> = {
  below_limit: null,
  at_limit: "Limit reached",
  exceeded: "Limit exceeded",
};
