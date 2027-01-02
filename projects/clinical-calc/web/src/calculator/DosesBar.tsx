import type { LocalAnaestheticResult } from "../wasm/types";
import { doseCount, meterText, usedWords } from "./limits";

/**
 * The recorded doses in one row, with the share of the limit that they used. On
 * a phone it is the way to the list. Without a result it has no share.
 */
export function DosesBar({
  count,
  result,
  onManage,
}: {
  count: number;
  result: LocalAnaestheticResult | null;
  /** Absent when the limit warning above has the button for the same step. */
  onManage?: () => void;
}) {
  if (count === 0)
    return result ? (
      <p className="wide-only">
        {result.weight_kg} kg · {doseCount(0)}
      </p>
    ) : null;
  const isBelow = result?.limit_status === "below_limit";
  // The bar ends at 100%. The engine says when the doses reach it.
  const width = isBelow ? result.percent_used : "100";
  return (
    <div
      className={
        !result
          ? "doses-bar narrow-only"
          : isBelow
            ? "doses-bar"
            : "doses-bar doses-bar-reached"
      }
    >
      <p>
        {result && <span className="wide-only">{result.weight_kg} kg · </span>}
        {doseCount(count)}
        {result && (
          <>
            {" · "}
            <span className="exact">{usedWords(result)}</span>
          </>
        )}
        {isBelow && (
          <span className="wide-only">
            {" "}
            · {result.percent_remaining}% remaining
          </span>
        )}
      </p>
      {onManage && (
        <button
          type="button"
          id="manage-doses"
          className="narrow-only"
          onClick={onManage}
        >
          Manage doses
        </button>
      )}
      {result && (
        <div
          role="meter"
          aria-label="Combined previous doses"
          aria-valuemin={0}
          aria-valuemax={100}
          aria-valuenow={Number(width)}
          aria-valuetext={meterText(result)}
        >
          <svg
            className="bar"
            viewBox="0 0 100 1"
            preserveAspectRatio="none"
            aria-hidden="true"
          >
            <rect className="bar-all" width="100" height="1" />
            <rect className="bar-used" width={width} height="1" />
          </svg>
        </div>
      )}
    </div>
  );
}
