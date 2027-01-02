import {
  useMemo,
  useState,
  type Dispatch,
  type KeyboardEvent,
  type MouseEvent,
} from "react";
import { flushSync } from "react-dom";
import { Status } from "../parts/Status";
import { navigate, PATHS, useArrival, type Route } from "../routes";
import type { ClinicalCalcEngine } from "../wasm/bridge";
import type { Calculator, LocalAnaestheticResult } from "../wasm/types";
import { CaseBar } from "./CaseBar";
import { Decision } from "./Decision";
import { DoseEditor, openEditor } from "./DoseEditor";
import { focusOn, focusOnForm, isFocusLost } from "./focus";
import { announce, doseCount, LIMIT_WORDS, limitLine } from "./limits";
import { PriorDoses } from "./PriorDoses";
import { Results } from "./Results";
import { Scope } from "./Scope";
import {
  activeCase,
  deriveDisplayState,
  isStarted,
  isUnsaved,
  toRequest,
  type Action,
  type Cases,
  type Gap,
  type HistoryAnswer,
  type MobilePane,
} from "./state";

/** Changes the case, and then moves the focus to the first id on the screen. */
export type Run = (action: Action, ...focus: string[]) => void;

const ANSWERS = [
  ["no", "No"],
  ["yes", "Yes"],
  ["unknown", "Unknown"],
] as const;

/** The pane and the control that close each gap, and the words for it. */
const REPAIRS: Record<Gap["kind"], [MobilePane, string[], string]> = {
  decision: ["entry", ["decision-keep"], "Go to the question"],
  draft: ["history", ["drug"], "Go to the dose"],
  weight: ["entry", ["weight"], "Go to weight"],
  history: ["entry", ["question"], "Go to the 4-hour question"],
  doses: ["history", ["add-dose", "history"], "Go to previous doses"],
  refused: ["history", ["history", "question"], "Review previous doses"],
};

/** The local anaesthetic calculator. */
export function CalculatorView({
  engine,
  calculator,
  cases,
  dispatch,
  route,
}: {
  engine: ClinicalCalcEngine;
  calculator: Calculator;
  cases: Cases;
  dispatch: Dispatch<Action>;
  route: Route;
}) {
  const heading = useArrival(route);
  const state = activeCase(cases);
  const scenario = "scenario" in state ? state.scenario : null;
  const exampleLabel = scenario
    ? scenario.changed
      ? "Modified test scenario"
      : "Test scenario"
    : null;
  const { weight, historyAnswer, doses, editor, pendingConflict } = state;
  const data = calculator.reference_data;

  // An error of a handler does not reach the boundary of the view by itself.
  const [failure, setFailure] = useState<{ cause: unknown } | null>(null);
  if (failure) throw failure.cause;

  const evaluation = useMemo(
    () =>
      engine.evaluate<LocalAnaestheticResult>(
        calculator.id,
        toRequest({ weight, historyAnswer, doses }),
      ),
    [engine, calculator, weight, historyAnswer, doses],
  );
  const weightError = useMemo(() => {
    const alone = engine.evaluate<LocalAnaestheticResult>(calculator.id, {
      weight_kg: weight.trim(),
      prior_doses: [],
    });
    return alone.ok ? null : alone.error;
  }, [engine, calculator, weight]);
  const display = deriveDisplayState(state, evaluation, weightError);

  const started = isStarted(state) || scenario !== null;
  // An empty box on a new page is no mistake yet.
  const showWeightError =
    weightError !== null && (weight.trim() !== "" || scenario !== null);

  const run: Run = (action, ...focus) => {
    // The control that gets the focus can be new, so the page changes first.
    flushSync(() => dispatch(action));
    if (focus.length > 0) focusOn(...focus);
  };
  const hasHistory =
    historyAnswer === "yes" || doses.length > 0 || editor !== null;
  const open = (pane: MobilePane) => {
    if (pane === "results") return run({ type: "pane", pane }, "volumes");
    if (pane === "entry") return run({ type: "pane", pane }, "weight");
    // Without Yes, a dose, or an open form, the 4-hour question is the history.
    if (!hasHistory) return run({ type: "pane", pane: "entry" }, "question");
    run(
      { type: "pane", pane },
      doses.length === 0 && !editor ? "add-dose" : "history",
    );
  };
  const answer = (value: Exclude<HistoryAnswer, null>) => {
    const asks = value === "no" && (doses.length > 0 || isUnsaved(editor));
    const opensFirst = value === "yes" && doses.length === 0;
    const completes =
      !weightError &&
      !asks &&
      (value === "no" ||
        (value === "yes" && doses.length > 0 && !isUnsaved(editor)));
    flushSync(() => {
      dispatch({ type: "answer", answer: value });
      if (completes) dispatch({ type: "pane", pane: "results" });
    });
    // On a wide screen the arrow keys still need the focus on the answers.
    if (completes && isFocusLost()) focusOn("volumes");
    else if (opensFirst && isFocusLost()) focusOnForm();
  };
  const clearCase = () => {
    flushSync(() => {
      dispatch({ type: "confirm" });
      if (route.mode === "example") navigate(PATHS.calculator, "working");
    });
    focusOn("weight");
  };
  const keep = (id: string) => () => run({ type: "keep" }, id);

  const limited =
    display.kind === "results" ? display.result : display.recorded;
  const limit = limited && LIMIT_WORDS[limited.limit_status];
  const addDose = historyAnswer === "yes" && (
    <button
      type="button"
      id="add-dose-results"
      onClick={() => openEditor(run, "add-dose-results")}
    >
      Add previous dose
    </button>
  );
  const scope = <Scope calculator={calculator} />;

  return (
    <div className="calculator" onClickCapture={ignoreSecondClick}>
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
      {/* The only live region of the calculator. */}
      <p className="visually-hidden" role="status">
        {started && announce(display, state.selectedFormulation, exampleLabel)}
      </p>

      {scenario && exampleLabel && (
        <aside className="banner" aria-label="Loaded scenario">
          <p>
            <strong>{exampleLabel}</strong> · {scenario.title}
          </p>
          <div className="actions">
            <a className="button" href={`${PATHS.verification}#${scenario.id}`}>
              Back to scenario
            </a>
            <button
              type="button"
              onClick={() => navigate(PATHS.calculator, "working")}
            >
              Return to my case
            </button>
          </div>
        </aside>
      )}
      {started && (
        <CaseBar
          state={state}
          weightValid={!weightError}
          isExample={scenario !== null}
          onOpen={open}
          onNewCase={() => run({ type: "ask", conflict: { kind: "new-case" } })}
        />
      )}
      {pendingConflict?.kind === "new-case" && (
        <Decision
          title="Start a new case?"
          keep={scenario ? "Keep everything" : "Keep this case"}
          confirm="Clear and start new case"
          onKeep={keep("new-case")}
          onConfirm={clearCase}
        >
          {scenario
            ? "This clears the test scenario and your own case: the weight, the 4-hour answer, every recorded dose and any unsaved dose."
            : "This clears the weight, the 4-hour answer, every recorded dose, any unsaved dose and any loaded test scenario."}
        </Decision>
      )}
      {limited && limit && (
        <div className="notice notice-bad limit">
          <p>
            <Status kind="bad">
              {display.kind === "blocked" && "Recorded doses: "}
              {limitLine(limit, limited)}
            </Status>
          </p>
          {display.kind === "results" && state.mobilePane !== "history" && (
            <button type="button" onClick={() => open("history")}>
              Review previous doses
            </button>
          )}
        </div>
      )}

      <div
        className="workspace"
        data-pane={
          state.mobilePane === "history" && !hasHistory
            ? "entry"
            : state.mobilePane
        }
      >
        <section className="entry" aria-labelledby="patient">
          <h2 id="patient" tabIndex={-1} className="pane-title">
            Patient
          </h2>
          <div className="field">
            <label htmlFor="weight">Weight (kg)</label>
            <input
              id="weight"
              inputMode="decimal"
              autoComplete="off"
              enterKeyHint="done"
              value={weight}
              aria-invalid={showWeightError}
              aria-describedby="weight-note"
              onChange={(event) =>
                dispatch({ type: "weight", weight: event.target.value })
              }
              onKeyDown={(event: KeyboardEvent) => {
                if (event.key === "Enter" && display.kind === "results")
                  open("results");
              }}
            />
            <p id="weight-note" className="note">
              {showWeightError ? (
                <Status kind="bad">{weightError.message}</Status>
              ) : (
                `${data.min_weight_kg}–${data.max_weight_kg} kg`
              )}
            </p>
          </div>

          <fieldset id="question" className="field" tabIndex={-1}>
            <legend>
              Local anaesthetic given by any route in the last{" "}
              {data.prior_dose_window_hours}
              {"\u00a0"}hours?
            </legend>
            <div className="segments">
              {ANSWERS.map(([value, name]) => (
                <label key={value}>
                  <input
                    type="radio"
                    name="prior"
                    checked={historyAnswer === value}
                    onChange={() => answer(value)}
                    onClick={() => {
                      if (
                        value === "yes" &&
                        historyAnswer === "yes" &&
                        doses.length === 0 &&
                        !editor
                      )
                        openEditor(run, "question");
                    }}
                  />
                  <span>{name}</span>
                </label>
              ))}
            </div>
            {historyAnswer === "unknown" && (
              <p className="question-note">
                <Status kind="warn">
                  Unknown does not count as No. Confirm whether any local
                  anaesthetic was given by any route in the last{" "}
                  {data.prior_dose_window_hours} hours. No volumes show until
                  you select No or Yes.
                </Status>
              </p>
            )}
          </fieldset>
          {pendingConflict?.kind === "switch-to-no" && (
            <Decision
              title="Select No and clear the history?"
              keep="Keep history"
              confirm="Clear history and select No"
              onKeep={keep(
                editor
                  ? editor.draft.volume_ml !== ""
                    ? "volume"
                    : "drug"
                  : "question",
              )}
              onConfirm={() => {
                flushSync(() => {
                  dispatch({ type: "confirm" });
                  if (!weightError) dispatch({ type: "pane", pane: "results" });
                });
                focusOn(weightError ? "weight" : "volumes");
              }}
            >
              This case has {historyWork(doses.length, isUnsaved(editor))}.
            </Decision>
          )}
        </section>

        {hasHistory && (
          <PriorDoses
            calculator={calculator}
            state={state}
            evaluation={evaluation}
            run={run}
          >
            {editor && (
              <DoseEditor
                engine={engine}
                calculator={calculator}
                editor={editor}
                doses={doses}
                weight={weight}
                weightValid={!weightError}
                run={run}
                onFailure={(cause) => setFailure({ cause })}
              />
            )}
          </PriorDoses>
        )}

        <section className="answer" aria-labelledby="volumes">
          {display.kind === "results" ? (
            <Results
              result={display.result}
              chosen={state.selectedFormulation}
              exampleLabel={exampleLabel}
              scope={scope}
              run={run}
              addDose={addDose}
            />
          ) : (
            <>
              {exampleLabel && (
                <p className="example-tag">
                  {exampleLabel} · Test values, not a patient case
                </p>
              )}
              <h2 id="volumes" tabIndex={-1}>
                Remaining volumes
              </h2>
              {started ? (
                <div className="notice">
                  <p>
                    <Status kind="warn">No volumes shown</Status>
                  </p>
                  <ul className="gaps">
                    {display.gaps.map(({ kind, text }) => {
                      const [pane, focus, words] = REPAIRS[kind];
                      return (
                        <li key={kind}>
                          <p>{text}</p>
                          <button
                            type="button"
                            onClick={() => {
                              if (kind === "decision")
                                return openDecision(run, pendingConflict?.kind);
                              run({ type: "pane", pane }, ...focus);
                            }}
                          >
                            {words}
                          </button>
                        </li>
                      );
                    })}
                  </ul>
                </div>
              ) : (
                <p>Enter the weight and answer the 4-hour question.</p>
              )}
              {scope}
            </>
          )}
        </section>
      </div>

      <footer className="colophon">
        <p>
          Rules v{calculator.version} · Calculated locally ·{" "}
          <a href={`mailto:${calculator.feedback_email}`}>Feedback</a>
        </p>
      </footer>
    </div>
  );
}

/** What "No" would clear: the saved doses, and the dose in the form. */
const historyWork = (count: number, unsaved: boolean) =>
  `${count === 0 ? "no recorded dose" : doseCount(count)} and ${
    unsaved ? "an unsaved dose in the form" : "no unsaved dose"
  }`;

/** Goes to the open question, which is beside the step that asked it. */
const openDecision = (run: Run, kind: string | undefined) =>
  run(
    {
      type: "pane",
      pane:
        kind === "remove-dose" || kind === "clear-doses" ? "history" : "entry",
    },
    "decision-keep",
  );

/**
 * Stops the second click of a double click on a button. The first one can put
 * another button under the pointer, such as a row of the results.
 */
function ignoreSecondClick(event: MouseEvent) {
  if (event.detail > 1 && (event.target as Element).closest("button")) {
    event.preventDefault();
    event.stopPropagation();
  }
}
