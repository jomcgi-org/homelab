/** One step of a TLC trace. Init sets `n` variables; a later step lists up
 * to four changes as [variable, before, after], and `m` counts the rest. */
export interface Step {
  a: string;
  n?: number;
  d?: [string, string, string][];
  m?: number;
}
/** A run of the correct protocol that reaches the goal its config names. */
export interface Witness {
  w: string;
  inv: string;
  goal: string;
  steps: Step[];
}
/** A counterexample for one bug config. `div` is the step that leaves the
 * correct protocol; `dr` is 1 when the TLC state graph gave that step, and 0
 * when it is the last step, where the invariant fails. */
export interface Counterexample {
  bug: string;
  inv: string;
  desc: string;
  div: number;
  dr: number;
  steps: Step[];
}
/** A TLA+ spec or hazard pack with its runs. `k` is 1 for a pack; `g` names
 * the owner: con, rev, sub or pack. `nb` counts bug configs. */
export interface Model {
  id: string;
  k: number;
  g: string;
  path: string;
  vars: number;
  lines: number;
  invs: string[];
  nb: number;
  W: Witness[];
  T: Counterexample[];
}
