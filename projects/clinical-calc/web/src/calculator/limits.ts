import type {
  DrugVolumes,
  LimitStatus,
  LocalAnaestheticResult,
  StrengthVolume,
} from "../wasm/types";
import type { DisplayState, Formulation } from "./state";

/** The words for each state from the limit on. Below it there are none. */
export const LIMIT_WORDS: Record<LimitStatus, string | null> = {
  below_limit: null,
  at_limit: "Limit reached",
  exceeded: "Limit exceeded",
};

/** The text that the engine writes for a volume below one hundredth of a ml. */
const ZERO = "0.00";

/** A volume that shows as zero although the exact limit is not reached. */
export const roundsToZero = (
  { limit_status }: LocalAnaestheticResult,
  { remaining_ml }: StrengthVolume,
) => limit_status === "below_limit" && remaining_ml === ZERO;

export const allRoundToZero = (result: LocalAnaestheticResult) =>
  result.drugs.every(({ concentrations }) =>
    concentrations.every((volume) => roundsToZero(result, volume)),
  );

export const ZERO_ML = `${ZERO} ml`;
export const ALL_ZERO = `All remaining volumes round down to ${ZERO_ML}`;

/** What a volume of 0.00 ml or a share of 100.00% does not say by itself. */
export const NOT_REACHED = "The exact limit has not been reached";

/** Below the limit, a share of 100.00% can only come from rounding up. */
export const isRoundedUp = (result: LocalAnaestheticResult) =>
  result.limit_status === "below_limit" && result.percent_used === "100.00";

/**
 * The used share in words. For a share below 100.00, this page does not know whether the engine rounded.
 */
export const usedWords = (result: LocalAnaestheticResult) =>
  `${result.percent_used}% used` +
  (result.limit_status !== "below_limit"
    ? ""
    : isRoundedUp(result)
      ? `, rounded up from ${result.used_fraction_exact}`
      : allRoundToZero(result)
        ? `, exact fraction ${result.used_fraction_exact}`
        : "");

export const doseCount = (count: number) =>
  count === 0
    ? "No prior doses"
    : `${count} ${count === 1 ? "dose" : "doses"} recorded`;

/** The open result, with its drug. Null when none is open. */
export function find(
  drugs: readonly DrugVolumes[],
  chosen: Formulation | null,
): { drug: DrugVolumes; volume: StrengthVolume } | null {
  const drug = drugs.find(({ id }) => id === chosen?.drugId);
  const volume = drug?.concentrations.find(
    ({ concentration_percent }) =>
      concentration_percent === chosen?.concentration,
  );
  return drug && volume ? { drug, volume } : null;
}

/** The limit in words, for the saved doses alone or for the whole case. */
export const limitLine = (
  words: string,
  { percent_used }: LocalAnaestheticResult,
) => `${words} · ${percent_used}% used`;

/** Accessible value text for the combined-dose meter, keeping exact status. */
export function meterText(result: LocalAnaestheticResult): string {
  const limit = LIMIT_WORDS[result.limit_status];
  if (limit)
    return `${limit}, ${result.percent_used}% used, ${result.percent_remaining}% remaining`;
  return `Below limit, ${usedWords(result)}, ${result.percent_remaining}% remaining`;
}

/**
 * The one text that a screen reader hears after a change. No other part of the
 * calculator is a live region, so nothing is said twice.
 */
export function announce(
  display: DisplayState,
  chosen: Formulation | null,
  exampleLabel: string | null = null,
): string {
  const prefix = exampleLabel ? `${exampleLabel}.` : null;
  if (display.kind === "blocked") {
    const { gaps, recorded } = display;
    const limit = recorded && LIMIT_WORDS[recorded.limit_status];
    return [
      prefix,
      recorded && limit && `Recorded doses: ${limitLine(limit, recorded)}.`,
      `No volumes shown. ${gaps[0]?.text}.`,
    ]
      .filter(Boolean)
      .join(" ");
  }
  const { result } = display;
  const limit = LIMIT_WORDS[result.limit_status];
  const open = find(result.drugs, chosen);
  const name =
    open && `${open.drug.name} ${open.volume.concentration_percent}%`;
  const boundary = limit
    ? `${limit}. ${usedWords(result)}. 0.00 ml remaining for all formulations.`
    : allRoundToZero(result)
      ? `${ALL_ZERO}. ${NOT_REACHED}: ${usedWords(result)}.`
      : `${usedWords(result)}, ${result.percent_remaining}% remaining.` +
        (isRoundedUp(result) ? ` ${NOT_REACHED}.` : "");
  const caseWords = `${doseCount(result.prior_doses.length)}, ${result.weight_kg} kg.`;
  const parts: (string | null | false)[] = [prefix];
  if (open && name) {
    if (limit || allRoundToZero(result)) {
      parts.push(
        boundary,
        `${name}: ${open.volume.remaining_ml} ml remaining.`,
      );
    } else if (roundsToZero(result, open.volume)) {
      parts.push(`${name} rounds down to 0.00 ml. ${NOT_REACHED}.`, boundary);
    } else {
      parts.push(
        `${name}: ${open.volume.remaining_ml} ml remaining.`,
        boundary,
      );
    }
  } else {
    parts.push(boundary);
  }
  parts.push(caseWords);
  return parts.filter(Boolean).join(" ");
}
