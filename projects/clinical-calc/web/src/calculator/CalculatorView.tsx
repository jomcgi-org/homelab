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
  // An empty box on a new page is no mistake yet.
  const untouched = weight === "" && !scenario;

  return (
    <>
      <header className="intro">
        <h1 ref={heading} tabIndex={-1}>
          {calculator.name}
        </h1>
        <p className="lede">{calculator.summary}</p>
        <p>
          <strong>
            For clinicians, for education and to support a decision.
          </strong>{" "}
          {calculator.disclaimer}
        </p>
        <p className="links">
          <a href={PATHS.verification}>How is this verified?</a>
          <a href={`mailto:${calculator.feedback_email}`}>
            Send feedback to Anna
          </a>
        </p>
      </header>

      {scenario && (
        <aside className="banner" aria-label="Loaded scenario">
          <p>
            <strong>Example loaded: {scenario.title}</strong>
          </p>
          <p>
            {scenario.changed
              ? "The values are no longer those of the example."
              : "These values are from a test scenario, and not from your patient."}{" "}
            Source: {scenario.feature}.
          </p>
          <p className="actions">
            <a className="button" href={`${PATHS.verification}#${scenario.id}`}>
              Back to the scenario
            </a>
            <button type="button" onClick={() => dispatch({ type: "dismiss" })}>
              Dismiss
            </button>
          </p>
        </aside>
      )}

      <div className="workspace">
        <section className="entry" aria-labelledby="patient">
          <div className="section-head">
            <h2 id="patient">Patient</h2>
            <button type="button" onClick={() => dispatch({ type: "reset" })}>
              Reset
            </button>
          </div>
          <div className="field">
            <label htmlFor="weight">Patient weight (kg)</label>
            <input
              id="weight"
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
                `From ${data.min_weight_kg} to ${data.max_weight_kg} kg`
              )}
            </p>
          </div>

          <fieldset className="field">
            <legend>
              Has local anaesthetic been administered within the last{" "}
              {data.prior_dose_window_hours} hours?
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
            Weight-based remaining volumes
          </h2>
          {isPending(entry) ? (
            <div className="notice" role="status">
              <p>
                <Status kind="warn">
                  Results are paused: a dose is not added yet
                </Status>
              </p>
              <p>
                The remaining volumes would not include the dose in the form.
                Add that dose, or discard it to see the volumes for the doses in
                the list.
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
                <p>Enter the patient weight to see the volumes.</p>
              ) : (
                <>
                  <p>
                    <Status kind="warn">No volume is shown</Status>
                  </p>
                  <p>{error.message}</p>
                </>
              )}
            </div>
          ) : answer === null ? (
            <div className="refusal">
              <p>
                Answer the {data.prior_dose_window_hours}-hour question to see
                the volumes.
              </p>
            </div>
          ) : (
            evaluation.ok && (
              <Results
                result={evaluation.result}
                fixedLimitWarning={data.fixed_limit_warning}
              />
            )
          )}
        </section>
      </div>

      <section aria-labelledby="warnings">
        <h2 id="warnings">Before you use a volume</h2>
        <ul className="prose">
          {calculator.warnings.map((warning) => (
            <li key={warning}>{warning}</li>
          ))}
        </ul>
        <h3>Clinical basis</h3>
        <p className="prose">{calculator.clinical_basis}</p>
        <h3>Sources</h3>
        <ul className="prose">
          {calculator.references.map((reference) => (
            <li key={reference.url}>
              <a href={reference.url} rel="noreferrer">
                {reference.title}
              </a>
              , {reference.publisher}
            </li>
          ))}
        </ul>
        <p className="note">
          Rules version {calculator.version}. The calculation runs in this
          browser. The page sends no patient data anywhere.
        </p>
      </section>
    </>
  );
}
