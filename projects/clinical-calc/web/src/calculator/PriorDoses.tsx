import type { ReactNode } from "react";
import { Status } from "../parts/Status";
import type {
  Calculator,
  Evaluation,
  LocalAnaestheticResult,
} from "../wasm/types";
import type { Run } from "./CalculatorView";
import { Decision } from "./Decision";
import { openEditor } from "./DoseEditor";
import { doseCount } from "./limits";
import { faultOf, isUnsaved, type CaseState } from "./state";

/**
 * The saved doses, the form for one of them, and the steps that change them. On
 * a phone it takes the place of the results, and has the way back to them.
 */
export function PriorDoses({
  calculator,
  state,
  evaluation,
  run,
  onBack,
  children,
}: {
  calculator: Calculator;
  state: CaseState;
  /** The answer of the engine for the saved doses. */
  evaluation: Evaluation<LocalAnaestheticResult>;
  run: Run;
  onBack: () => void;
  /** The open form. */
  children: ReactNode;
}) {
  const { formulary } = calculator.reference_data;
  const { doses, editor, historyAnswer, pendingConflict } = state;
  const listFault = evaluation.ok ? null : faultOf(evaluation.error.field);
  const nameOf = (id: string) =>
    formulary.find((drug) => drug.id === id)?.name ?? id;

  return (
    <section className="history" aria-labelledby="history">
      {!editor && !pendingConflict && (
        <button type="button" className="back narrow-only" onClick={onBack}>
          <svg viewBox="0 0 16 16" aria-hidden="true">
            <path d="M10 3 5 8l5 5" />
          </svg>
          Back to results
        </button>
      )}
      <div
        className={
          doses.length === 0 && editor
            ? "section-head pane-title"
            : "section-head"
        }
      >
        <h2 id="history" tabIndex={-1}>
          Previous doses
        </h2>
        {historyAnswer === "yes" && !editor && (
          <button
            type="button"
            id="add-dose"
            onClick={() => openEditor(run, "add-dose")}
          >
            Add previous dose
          </button>
        )}
      </div>
      {children}
      {doses.length === 0 && !editor && (
        <p className="note">No dose recorded.</p>
      )}
      {doses.length > 0 && (
        <>
          <ol className="doses">
            {doses.map((dose, index) => {
              const use = evaluation.ok
                ? evaluation.result.prior_doses[index]
                : undefined;
              const name = `${nameOf(dose.drug)} ${dose.concentration_percent}%`;
              const full = `${name}, ${dose.volume_ml || "no"} ml`;
              const isOpen = editor?.mode === "edit" && editor.index === index;
              if (
                pendingConflict?.kind === "remove-dose" &&
                pendingConflict.index === index
              )
                return (
                  <li key={index}>
                    <Decision
                      title={`Remove ${full}?`}
                      keep="Keep"
                      confirm="Remove dose"
                      onKeep={() => run({ type: "keep" }, `remove-${index}`)}
                      onConfirm={() =>
                        run({ type: "confirm" }, "history", "question")
                      }
                    >
                      {doses.length === 1
                        ? historyAnswer === "no"
                          ? "This is the only recorded dose. The volumes are then calculated with no prior doses."
                          : "This is the only recorded dose. No volumes show until you record a dose or change the 4-hour answer."
                        : "The volumes are then calculated without this dose."}
                    </Decision>
                  </li>
                );
              return (
                <li key={index}>
                  <div className="dose">
                    <p>
                      <strong>{name}</strong>,{" "}
                      <span className="number">
                        {dose.volume_ml || "no"} ml
                      </span>
                    </p>
                    <p className="note">
                      {use ? (
                        <>
                          <span className="number">{use.dose_mg} mg</span> ·{" "}
                          <span className="number">{use.percent_of_max}%</span>{" "}
                          of max
                        </>
                      ) : listFault?.index === index ? (
                        <Status kind="bad">Correct or remove this dose</Status>
                      ) : (
                        "Not calculated"
                      )}
                      {isOpen && " · Saved values, edit open"}
                    </p>
                  </div>
                  {/* One form at a time: a second one would drop its values. */}
                  {!editor && (
                    <div className="actions">
                      <button
                        type="button"
                        id={`edit-${index}`}
                        aria-label={`Edit dose ${index + 1}, ${full}`}
                        onClick={() => openEditor(run, `edit-${index}`, index)}
                      >
                        Edit
                      </button>
                      <button
                        type="button"
                        id={`remove-${index}`}
                        aria-label={`Remove dose ${index + 1}, ${full}`}
                        onClick={() =>
                          run({
                            type: "ask",
                            conflict: { kind: "remove-dose", index },
                          })
                        }
                      >
                        Remove
                      </button>
                    </div>
                  )}
                </li>
              );
            })}
          </ol>
          {pendingConflict?.kind === "clear-doses" ? (
            <Decision
              title="Clear all previous doses?"
              keep="Keep doses"
              confirm="Clear all doses"
              onKeep={() => run({ type: "keep" }, "clear-doses")}
              onConfirm={() => run({ type: "confirm" }, "question")}
            >
              {doseCount(doses.length)}
              {isUnsaved(editor) && ", and an unsaved dose in the form"}. The
              weight stays, and the 4-hour question needs a new answer.
            </Decision>
          ) : (
            <button
              type="button"
              id="clear-doses"
              className="quiet"
              onClick={() =>
                run({ type: "ask", conflict: { kind: "clear-doses" } })
              }
            >
              Clear doses
            </button>
          )}
        </>
      )}
    </section>
  );
}
