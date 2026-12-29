import { Status } from "../parts/Status";
import type { DrugVolumes, LocalAnaestheticResult } from "../wasm/types";
import { LIMIT_WORDS } from "./limits";

/** The answer of the engine. Every number is the text that the engine wrote. */
export function Results({
  result,
  fixedLimitWarning,
}: {
  result: LocalAnaestheticResult;
  fixedLimitWarning: string;
}) {
  const limit = LIMIT_WORDS[result.limit_status];
  return (
    <>
      {limit && (
        <div className="exceeded" role="alert">
          <p className="exceeded-title">
            <Status kind="bad">{limit}</Status>
          </p>
          <p>
            The doses given are{" "}
            <span className="number">{result.percent_used}%</span> of the
            weight-based maximum dose for{" "}
            <span className="number">{result.weight_kg} kg</span>.{" "}
            {result.limit_status === "at_limit"
              ? "The weight-based limit is reached. Do not give further local anaesthetic."
              : "The weight-based limit is exceeded. Stop, and assess the patient for local anaesthetic systemic toxicity."}
          </p>
        </div>
      )}
      <div className="notice">
        <p>
          <Status kind="warn">Weight-based mg/kg limits only</Status>
        </p>
        <p>{fixedLimitWarning}</p>
      </div>
      <Budget result={result} />
      <div className="drugs">
        {result.drugs.map((drug) => (
          <DrugCard key={drug.id} drug={drug} limit={limit} />
        ))}
      </div>
    </>
  );
}

/** The share of the maximum dose that the earlier doses used. */
function Budget({ result }: { result: LocalAnaestheticResult }) {
  const reached = result.max_dose_reached;
  const count = result.prior_doses.length;
  const words = `${result.percent_used}% used, ${result.percent_remaining}% remaining`;
  // The engine rounds the used share up, so just below the limit it is 100.00 too.
  const roundedToLimit =
    result.limit_status === "below_limit" && result.percent_used === "100.00";
  // The bar ends at 100%. The engine says when the doses reach it.
  const width = reached ? "100" : result.percent_used;
  return (
    <div className={reached ? "budget budget-reached" : "budget"}>
      <div className="section-head">
        <h3 id="budget">Toxicity budget</h3>
        {result.limit_status === "exceeded" ? (
          <Status kind="bad">Above the weight-based maximum</Status>
        ) : reached ? (
          <Status kind="bad">At the weight-based maximum</Status>
        ) : (
          <Status kind="good">Below the weight-based maximum</Status>
        )}
      </div>
      <div
        role="meter"
        aria-labelledby="budget"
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
      <p className="budget-words">
        <span>
          <span className="number">{result.percent_used}%</span> used
          {roundedToLimit && (
            <span className="note">
              {" "}
              (rounded up: the exact share{" "}
              <span className="number">{result.used_fraction_exact}</span> is
              less than 100%)
            </span>
          )}
        </span>
        <span>
          <span className="number">{result.percent_remaining}%</span> remaining
        </span>
      </p>
      <p className="note">
        {count === 0
          ? "No earlier dose"
          : count === 1
            ? "1 earlier dose"
            : `${count} earlier doses`}
        , for a patient of <span className="number">{result.weight_kg} kg</span>
        . Exact share used:{" "}
        <span className="number">{result.used_fraction_exact}</span>.
      </p>
      <p className="visually-hidden" role="status">
        {reached ? "" : `For ${result.weight_kg} kg: ${words}.`}
      </p>
    </div>
  );
}

function DrugCard({
  drug,
  limit,
}: {
  drug: DrugVolumes;
  /** The words of the limit, when no volume is left. */
  limit: string | null;
}) {
  const id = `drug-${drug.id}`;
  return (
    <article className="drug" aria-labelledby={id} data-drug={drug.id}>
      <h3 id={id}>{drug.name}</h3>
      <dl className="masses">
        <div>
          <dt>Limit</dt>
          <dd className="number">{drug.max_mg_per_kg} mg/kg</dd>
        </div>
        <div>
          <dt>Max</dt>
          <dd className="number">{drug.max_mg} mg</dd>
        </div>
        <div>
          <dt>Remaining</dt>
          <dd className="number">{drug.remaining_mg} mg</dd>
        </div>
      </dl>
      <table aria-labelledby={id}>
        <thead>
          <tr>
            <th scope="col">% w/v</th>
            <th scope="col">mg/ml</th>
            <th scope="col">Max</th>
            <th scope="col">Remaining</th>
          </tr>
        </thead>
        <tbody>
          {drug.concentrations.map((volume) => (
            <tr
              key={volume.concentration_percent}
              data-strength={volume.concentration_percent}
            >
              <th scope="row" className="number">
                {volume.concentration_percent}%
              </th>
              <td className="number">{volume.mg_per_ml}</td>
              <td className="number">{volume.max_ml} ml</td>
              <td className="number remaining">
                {volume.remaining_ml} ml{" "}
                {limit && <span className="stop">{limit}</span>}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
      {!limit && (
        <p className="note">
          By weight only. Check the fixed product limit for an adult.
        </p>
      )}
    </article>
  );
}
