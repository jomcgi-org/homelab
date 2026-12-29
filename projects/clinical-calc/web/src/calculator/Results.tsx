import { Status } from "../parts/Status";
import type { LocalAnaestheticResult } from "../wasm/types";
import { LIMIT_WORDS } from "./limits";

/** The answer of the engine. Every number is the text that the engine wrote. */
export function Results({ result }: { result: LocalAnaestheticResult }) {
  const limit = LIMIT_WORDS[result.limit_status];
  return (
    <>
      <CombinedDose result={result} limit={limit} />
      <table className="volumes" aria-labelledby="volumes">
        <thead>
          <tr>
            <th scope="col">Drug / strength</th>
            <th scope="col">Max (ml)</th>
            <th scope="col">Remaining (ml)</th>
          </tr>
        </thead>
        {result.drugs.map((drug) => (
          <tbody key={drug.id} data-drug={drug.id}>
            <tr>
              <th scope="rowgroup" colSpan={3}>
                {drug.name}
              </th>
            </tr>
            {drug.concentrations.map((volume) => (
              <tr
                key={volume.concentration_percent}
                data-strength={volume.concentration_percent}
              >
                <th scope="row" className="number">
                  {volume.concentration_percent}%
                </th>
                <td className="number">{volume.max_ml}</td>
                <td className="number remaining">
                  {limit && <span className="stop">{limit}</span>}{" "}
                  {volume.remaining_ml}
                </td>
              </tr>
            ))}
          </tbody>
        ))}
      </table>
      <Details result={result} />
    </>
  );
}

/** The share of the limit that the previous doses used. */
function CombinedDose({
  result,
  limit,
}: {
  result: LocalAnaestheticResult;
  /** The words of the limit, from the limit on. */
  limit: string | null;
}) {
  const used = <span className="number">{result.percent_used}%</span>;
  const words = `${result.percent_used}% used, ${result.percent_remaining}% remaining`;
  // The bar ends at 100%. The engine says when the doses reach it.
  const width = result.max_dose_reached ? "100" : result.percent_used;
  return (
    <div className={limit ? "combined combined-reached" : "combined"}>
      {limit ? (
        <div className="combined-words" role="alert">
          <Status kind="bad">
            {limit} · {used} used
          </Status>
          <span>
            <span className="number">0.00 ml</span> remaining for all drugs
          </span>
        </div>
      ) : (
        <p className="combined-words">
          <span>
            Below limit · {used} used
            {/* The engine rounds the used share up, so it can show 100.00 here. */}
            {result.percent_used === "100.00" && (
              <>
                {" "}
                (rounded up from{" "}
                <span className="exact">{result.used_fraction_exact}</span>)
              </>
            )}
          </span>
          <span>
            <span className="number">{result.percent_remaining}%</span>{" "}
            remaining
          </span>
        </p>
      )}
      <div
        role="meter"
        aria-label="Combined previous doses"
        aria-valuemin={0}
        aria-valuemax={100}
        aria-valuenow={Number(width)}
        aria-valuetext={words}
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
      <p className="visually-hidden" role="status">
        {limit ? "" : `For ${result.weight_kg} kg: ${words}.`}
      </p>
    </div>
  );
}

/** The masses, the strengths and the exact fractions behind the volumes. */
function Details({ result }: { result: LocalAnaestheticResult }) {
  return (
    <details className="calculation">
      <summary>Calculation details</summary>
      <p>
        Weight <span className="number">{result.weight_kg} kg</span> · Fraction
        used <span className="exact">{result.used_fraction_exact}</span> ·
        Fraction remaining{" "}
        <span className="exact">{result.remaining_fraction_exact}</span>
      </p>
      <table aria-label="Dose for each drug">
        <thead>
          <tr>
            <th scope="col">Drug</th>
            <th scope="col">Limit (mg/kg)</th>
            <th scope="col">Max (mg)</th>
            <th scope="col">Remaining (mg)</th>
          </tr>
        </thead>
        <tbody>
          {result.drugs.map((drug) => (
            <tr key={drug.id}>
              <th scope="row">{drug.name}</th>
              <td className="number">{drug.max_mg_per_kg}</td>
              <td className="number">{drug.max_mg}</td>
              <td className="number">{drug.remaining_mg}</td>
            </tr>
          ))}
        </tbody>
      </table>
      <table aria-label="Exact volume for each strength">
        <thead>
          <tr>
            <th scope="col">Drug / strength</th>
            <th scope="col">mg/ml</th>
            <th scope="col">Exact max (ml)</th>
            <th scope="col">Exact remaining (ml)</th>
          </tr>
        </thead>
        {result.drugs.map((drug) => (
          <tbody key={drug.id}>
            <tr>
              <th scope="rowgroup" colSpan={4}>
                {drug.name}
              </th>
            </tr>
            {drug.concentrations.map((volume) => (
              <tr key={volume.concentration_percent}>
                <th scope="row" className="number">
                  {volume.concentration_percent}%
                </th>
                <td className="number">{volume.mg_per_ml}</td>
                <td className="exact">{volume.max_ml_exact}</td>
                <td className="exact">{volume.remaining_ml_exact}</td>
              </tr>
            ))}
          </tbody>
        ))}
      </table>
    </details>
  );
}
