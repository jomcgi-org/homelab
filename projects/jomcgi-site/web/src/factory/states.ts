import { WORDS, type StateKey } from "@homelab/design-system-react";
import type { State } from "../../../../factory-storyboard/schema/types";

/** The state of the house kit for each state of the story. The data and the
 * addresses keep the names of the story; a reader sees the word of the kit. */
export const kitStates: Record<State, StateKey> = {
  Working: "running",
  "In review": "review",
  "In merge queue": "merging",
  Shipped: "shipped",
  Stopped: "stopped",
};
/** The word that a reader sees for a state. */
export const stateWord = (state: State) => WORDS[kitStates[state]];
/** The same word inside a sentence. */
export const stateInText = (state: State) => stateWord(state).toLowerCase();
