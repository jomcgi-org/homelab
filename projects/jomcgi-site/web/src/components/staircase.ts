/* The path of a ratchet, as numbers and with no drawing: one step for each trial
 * number of a run, the scale of its values, and the address of one trial. The
 * chart (ExperimentPlots.tsx), the list of a run (factory/Trials.tsx) and a post
 * can share it. */

/** A trial that the ledger has. `value` is there when the benchmark ran. */
export type StairTrial = {
  /** The number of the trial in its run, which is not its place in a list. */
  number: number;
  value?: number | undefined;
  kept: boolean;
};
export type StairStep = {
  number: number;
  /** `missing`: the run counted this trial and the ledger has no record. */
  state: "kept" | "dropped" | "unmeasured" | "missing";
  value?: number;
  /** The best retained value after this trial. A missing trial has none, and no
   * trial after it has one until the next kept one: the missing trial can have
   * been kept, with a value that is not known. */
  best?: number;
};

/** One step for each number from 1 to the count of the run, in order. */
export function stairSteps(
  trials: readonly StairTrial[],
  submitted: number,
  baseline?: number,
): StairStep[] {
  const byNumber = new Map(trials.map((trial) => [trial.number, trial]));
  const last = Math.max(submitted, 0, ...byNumber.keys());
  let best = baseline;
  return Array.from({ length: last }, (_, i): StairStep => {
    const number = i + 1;
    const trial = byNumber.get(number);
    if (!trial) {
      best = undefined;
      return { number, state: "missing" };
    }
    const { value, kept } = trial;
    if (kept) best = value;
    return {
      number,
      state: value === undefined ? "unmeasured" : kept ? "kept" : "dropped",
      ...(value === undefined ? {} : { value }),
      ...(best === undefined ? {} : { best }),
    };
  });
}

/** A scale with round ticks. It starts at zero, except when each value is in
 * the upper half of that scale: then the steps would be too small to see, and
 * the chart must say where its scale starts. */
export function stairScale(values: readonly number[]) {
  const [low, high] = [Math.min(...values), Math.max(...values)];
  const from = low >= 0 && low <= high / 2 ? 0 : low;
  const span = high - from || Math.abs(high) || 1;
  const power = 10 ** Math.floor(Math.log10(span / 3));
  const step =
    [1, 2, 2.5, 5, 10].map((n) => n * power).find((n) => span / n <= 4) ??
    10 * power;
  const first = Math.floor(from / step);
  const last = Math.max(first + 1, Math.ceil(high / step));
  const ticks = Array.from({ length: last - first + 1 }, (_, i) =>
    Number(((first + i) * step).toPrecision(12)),
  );
  return { min: ticks[0]!, max: ticks.at(-1)!, ticks };
}

/** The name of a trial in an address: `/factory/experiments/<id>#trial-4`. */
export const trialHash = (number: number) => `trial-${number}`;
/** The number of the trial that a fragment names. */
export function trialIn(hash = ""): number | undefined {
  const digits = /^trial-([1-9]\d{0,5})$/.exec(hash)?.[1];
  return digits === undefined ? undefined : Number(digits);
}
