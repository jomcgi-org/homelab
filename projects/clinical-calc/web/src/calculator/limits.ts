import type { LimitStatus } from "../wasm/types";

/** The words for each state from the maximum on. Below it there are none. */
export const LIMIT_WORDS: Record<LimitStatus, string | null> = {
  below_limit: null,
  at_limit: "MAXIMUM DOSE REACHED",
  exceeded: "MAX DOSE EXCEEDED",
};
