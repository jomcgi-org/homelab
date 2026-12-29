import { useRef, type Dispatch, type FormEvent } from "react";
import { Status } from "../parts/Status";
import type { ClinicalCalcEngine } from "../wasm/bridge";
import type {
  Calculator,
  Evaluation,
  LocalAnaestheticResult,
  PriorDose,
} from "../wasm/types";
import { LIMIT_WORDS } from "./limits";
import {
  faultOf,
  isPending,
  toRequest,
  type Action,
  type Entry,
} from "./state";

/** The form for one earlier dose, and the list of the doses that count. */
export function PriorDoses({
  engine,
  calculator,
  entry,
  evaluation,
  dispatch,
}: {
  engine: ClinicalCalcEngine;
  calculator: Calculator;
  entry: Entry;
  evaluation: Evaluation<LocalAnaestheticResult>;
  dispatch: Dispatch<Action>;
}) {
  const { formulary } = calculator.reference_data;
  const { doses, draft, addError } = entry;
  const list = useRef<HTMLHeadingElement>(null);
  const drugBox = useRef<HTMLSelectElement>(null);
  const volume = useRef<HTMLInputElement>(null);
  // The last dose takes the list and its title away, so the focus moves on.
  const settle = (left: number) =>
    (left > 0
      ? list.current
      : (drugBox.current ?? document.getElementById("volumes"))
    )?.focus();
  const nameOf = (id: string) =>
    formulary.find((drug) => drug.id === id)?.name ?? id;

  const change = (part: Partial<PriorDose>) =>
    dispatch({ type: "draft", draft: { ...draft, ...part } });
  const chooseDrug = (id: string) => {
    const strengths =
      formulary.find((drug) => drug.id === id)?.concentrations_percent ?? [];
    change({
      drug: id,
      // A drug with one strength leaves nothing to choose.
      concentration_percent: strengths.length === 1 ? (strengths[0] ?? "") : "",
    });
  };
  const add = (event: FormEvent) => {
    event.preventDefault();
    // The engine checks the dose before it joins the list.
    const trial = engine.evaluate<LocalAnaestheticResult>(
      calculator.id,
      toRequest({ ...entry, answer: "yes", doses: [...doses, draft] }),
    );
    if (trial.ok) dispatch({ type: "add" });
    else dispatch({ type: "refuse", error: trial.error });
    volume.current?.focus();
  };

  const fault = faultOf(addError?.field);
  const listFault = evaluation.ok ? null : faultOf(evaluation.error.field);
  const invalid = (key: keyof PriorDose) =>
    fault?.index === String(doses.length) && fault.key === key;
  const strengths =
    formulary.find((drug) => drug.id === draft.drug)?.concentrations_percent ??
    [];
  const limit = evaluation.ok
    ? LIMIT_WORDS[evaluation.result.limit_status]
    : null;

  return (
    <>
      {entry.answer === "yes" && (
        <form className="add-dose" onSubmit={add} aria-label="Previous dose">
          <div className="field">
            <label htmlFor="drug">Drug</label>
            <select
              id="drug"
              ref={drugBox}
              value={draft.drug}
              aria-invalid={invalid("drug")}
              aria-describedby="dose-note"
              onChange={(event) => chooseDrug(event.target.value)}
            >
              <option value="">Select drug</option>
              {formulary.map((drug) => (
                <option key={drug.id} value={drug.id}>
                  {drug.name}
                </option>
              ))}
            </select>
          </div>
          <div className="pair">
            <div className="field">
              <label htmlFor="strength">Strength (% w/v)</label>
              <select
                id="strength"
                className="number"
                value={draft.concentration_percent}
                disabled={draft.drug === ""}
                aria-invalid={invalid("concentration_percent")}
                aria-describedby="dose-note"
                onChange={(event) =>
                  change({ concentration_percent: event.target.value })
                }
              >
                <option value="">Select strength</option>
                {strengths.map((strength) => (
                  <option key={strength} value={strength}>
                    {strength}%
                  </option>
                ))}
              </select>
            </div>
            <div className="field">
              <label htmlFor="volume">Volume (ml)</label>
              <input
                id="volume"
                ref={volume}
                className="number"
                inputMode="decimal"
                autoComplete="off"
                value={draft.volume_ml}
                aria-invalid={invalid("volume_ml")}
                aria-describedby="dose-note"
                onChange={(event) => change({ volume_ml: event.target.value })}
              />
            </div>
          </div>
          <button type="submit" className="primary">
            Add dose
          </button>
          <p id="dose-note" className="note" role="status">
            {addError ? (
              <Status kind="bad">{addError.message}</Status>
            ) : isPending(entry) ? (
              <Status kind="warn">Dose not added</Status>
            ) : null}
          </p>
        </form>
      )}

      {doses.length > 0 && (
        <>
          <div className="section-head">
            <h3 ref={list} tabIndex={-1}>
              Previous doses
            </h3>
            <button
              type="button"
              onClick={() => {
                dispatch({ type: "clear" });
                settle(0);
              }}
            >
              Clear doses
            </button>
          </div>
          {/* On a phone, the answer is below the list and out of sight. */}
          {limit && (
            <p>
              <Status kind="bad">{limit}</Status>
            </p>
          )}
          <ol className="doses">
            {doses.map((dose, index) => {
              const use = evaluation.ok
                ? evaluation.result.prior_doses[index]
                : undefined;
              const name = `${nameOf(dose.drug)} ${dose.concentration_percent}%`;
              return (
                <li key={index}>
                  <div>
                    <p>
                      <strong>{name}</strong>,{" "}
                      <span className="number">
                        {dose.volume_ml || "no"} ml
                      </span>
                    </p>
                    <p className="note">
                      {use ? (
                        <>
                          <span className="number">{use.dose_mg} mg</span>,{" "}
                          <span className="number">{use.percent_of_max}%</span>{" "}
                          of max
                        </>
                      ) : listFault?.index === String(index) ? (
                        <Status kind="bad">Correct or remove this dose</Status>
                      ) : (
                        "Not calculated"
                      )}
                    </p>
                  </div>
                  <button
                    type="button"
                    aria-label={`Remove dose ${index + 1}, ${name}, ${dose.volume_ml} ml`}
                    onClick={() => {
                      dispatch({ type: "remove", index });
                      settle(doses.length - 1);
                    }}
                  >
                    Remove
                  </button>
                </li>
              );
            })}
          </ol>
        </>
      )}
    </>
  );
}
