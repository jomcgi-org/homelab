import { useMemo, useRef, type Dispatch } from "react";
import { Status } from "../parts/Status";
import { PATHS, useArrival, type Route } from "../routes";
import type { ClinicalCalcEngine } from "../wasm/bridge";
import type { Calculator, LocalAnaestheticResult } from "../wasm/types";
import { PriorDoses } from "./PriorDoses";
import { Results } from "./Results";
import { isPending, toRequest, type Action, type Entry } from "./state";

/** The local anaesthetic calculator. */
export function CalculatorView({
  engine,
  calculator,
  entry,
  dispatch,
  route,
}: {
  engine: ClinicalCalcEngine;
  calculator: Calculator;
  entry: Entry;
  dispatch: Dispatch<Action>;
  route: Route;
}) {
  const heading = useArrival(route);
  const data = calculator.reference_data;
  const { weight, answer, scenario } = entry;
  const evaluation = useMemo(
    () =>
      engine.evaluate<LocalAnaestheticResult>(calculator.id, toRequest(entry)),
    [engine, calculator, entry],
  );
  const error = evaluation.ok ? null : evaluation.error;
  const weightError = error?.field === "weight_kg" ? error : null;
  const volumes = useRef<HTMLHeadingElement>(null);
  const weightBox = useRef<HTMLInputElement>(null);
  const reset = (
    <button
      type="button"
      onClick={() => {
        dispatch({ type: "reset" });
        weightBox.current?.focus();
      }}
    >
      Reset
    </button>
  );
  // An empty box on a new page is no mistake yet.
  const untouched = weight === "" && !scenario;

  return (
    <>
      {/* The top bar shows the name while there is only one calculator. */}
      <h1
        ref={heading}
        tabIndex={-1}
        className={
          engine.catalog.calculators.length > 1 ? "title" : "visually-hidden"
        }
      >
        {calculator.name}
      </h1>

      {scenario && (
        <aside className="banner" aria-label="Loaded scenario">
          <p>
            <strong>
              {scenario.changed ? "Modified test scenario" : "Test scenario"}
            </strong>{" "}
            · {scenario.title}
          </p>
          <div className="actions">
            <a className="button" href={`${PATHS.verification}#${scenario.id}`}>
              Back to scenario
            </a>
            {reset}
          </div>
        </aside>
      )}

      <div className="workspace">
        <section className="entry" aria-labelledby="patient">
          <div className="section-head">
            <h2 id="patient">Patient</h2>
            {!scenario && reset}
          </div>
          <div className="field">
            <label htmlFor="weight">Weight (kg)</label>
            <input
              id="weight"
              ref={weightBox}
              className="number"
              inputMode="decimal"
              autoComplete="off"
              value={weight}
              aria-invalid={Boolean(weightError) && !untouched}
              aria-describedby="weight-note"
              onChange={(event) =>
                dispatch({ type: "weight", weight: event.target.value })
              }
            />
            <p id="weight-note" className="note">
              {weightError && !untouched ? (
                <Status kind="bad">{weightError.message}</Status>
              ) : (
                `${data.min_weight_kg}–${data.max_weight_kg} kg`
              )}
            </p>
          </div>

          <fieldset className="field">
            <legend>
              Local anaesthetic given in the last {data.prior_dose_window_hours}{" "}
              hours?
            </legend>
            <div className="segments">
              {(["no", "yes"] as const).map((value) => (
                <label key={value}>
                  <input
                    type="radio"
                    name="prior"
                    checked={answer === value}
                    onChange={() => dispatch({ type: "answer", answer: value })}
                  />
                  <span>{value === "no" ? "No" : "Yes"}</span>
                </label>
              ))}
            </div>
          </fieldset>

          {(answer === "yes" || entry.doses.length > 0) && (
            <PriorDoses
              engine={engine}
              calculator={calculator}
              entry={entry}
              evaluation={evaluation}
              dispatch={dispatch}
            />
          )}
        </section>

        <section className="answer" aria-labelledby="volumes">
          <h2 id="volumes" ref={volumes} tabIndex={-1}>
            Remaining volumes
          </h2>
          <p className="scope">{data.fixed_limit_warning}</p>
          {isPending(entry) ? (
            <div className="notice" role="status">
              <p>
                <Status kind="warn">Results paused — unadded dose</Status>
              </p>
              <button
                type="button"
                onClick={() => {
                  dispatch({ type: "discard" });
                  volumes.current?.focus();
                }}
              >
                Discard draft
              </button>
            </div>
          ) : error ? (
            <div className="refusal">
              {untouched ? (
                <p>Enter weight</p>
              ) : (
                <>
                  <p>
                    <Status kind="warn">Results unavailable</Status>
                  </p>
                  <p>{error.message}</p>
                </>
              )}
            </div>
          ) : answer === null ? (
            <div className="refusal">
              <p>Select Yes or No</p>
            </div>
          ) : (
            evaluation.ok && <Results result={evaluation.result} />
          )}
        </section>
      </div>

      <footer className="colophon">
        <p>
          Rules v{calculator.version} · Calculated locally ·{" "}
          <a href={`mailto:${calculator.feedback_email}`}>Feedback</a>
        </p>
      </footer>
    </>
  );
}
