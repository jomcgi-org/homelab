import { type RootProps, rootProps } from "./root.ts";
import { type StateKey, WORDS } from "./states.ts";

/** A state of work: its mark and its word. */
export function State({ state, ...root }: { state: StateKey } & RootProps) {
  return (
    <span {...rootProps("state", root)} data-state={state}>
      {WORDS[state]}
    </span>
  );
}
