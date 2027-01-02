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
import { Colophon } from "./Colophon";
import { Decision } from "./Decision";
import { DoseEditor, openEditor } from "./DoseEditor";
import { DosesBar } from "./DosesBar";
import { focusOn } from "./focus";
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
  visiblePane,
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

/** The words for the step that closes each gap, and the control for it. */
const REPAIRS: Record<Gap["kind"], [words: string, ...focus: string[]]> = {
  decision: ["Go to the question", "decision-keep"],
  draft: ["Go to the dose", "drug"],
  weight: ["Go to weight", "weight"],
  history: ["Go to the 4-hour question", "question"],
  doses: ["Add previous dose"],
  refused: ["Review previous doses", "history", "question"],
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
  const pane = visiblePane(state);
  const hasHistory =
    historyAnswer === "yes" || doses.length > 0 || editor !== null;
  const open = (to: MobilePane) =>
    run(
      { type: "pane", pane: to },
      ...(to === "results" ? ["volumes"] : ["history", "question"]),
    );
  const answer = (value: Exclude<HistoryAnswer, null>) => {
    // The keyboard of a phone covers the result. A tap on an answer does not
    // take the focus from the weight in each browser.
    const active = document.activeElement;
    if (active instanceof HTMLElement && active.id === "weight") active.blur();
    dispatch({ type: "answer", answer: value });
  };
  const repair = (kind: Gap["kind"]) => {
    if (kind === "doses") return openEditor(run, "add-dose-results");
    const [, ...focus] = REPAIRS[kind];
    if (kind === "refused") run({ type: "pane", pane: "history" }, ...focus);
    else focusOn(...focus);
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
  // One way to the recorded doses: the limit warning has it, or else the bar.
  const canReview = !editor && !pendingConflict;
  const onManage = canReview && !limit ? () => open("history") : undefined;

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

      <div className="workspace" data-pane={pane}>
        <section className="entry" aria-labelledby="patient">
          <h2 id="patient" className="pane-title">
            Patient
          </h2>
          {started && (
            <button
              type="button"
              id="new-case"
              className="new-case"
              onClick={() =>
                run({ type: "ask", conflict: { kind: "new-case" } })
              }
            >
              New case
            </button>
          )}
          <div className="weight">
            <label htmlFor="weight">Weight (kg)</label>
            <input
              id="weight"
              inputMode="decimal"
              autoComplete="off"
              enterKeyHint="done"
              value={weight}
              aria-invalid={showWeightError}
              aria-describedby={
                showWeightError ? "weight-note" : "weight-range"
              }
              onChange={(event) =>
                dispatch({ type: "weight", weight: event.target.value })
              }
              onKeyDown={(event: KeyboardEvent) => {
                if (event.key === "Enter" && display.kind === "results")
                  open("results");
              }}
            />
            <span id="weight-range" className="note">
              {data.min_weight_kg}–{data.max_weight_kg}
              <span className="visually-hidden"> kg</span>
            </span>
          </div>
          {showWeightError && (
            <p id="weight-note">
              <Status kind="bad">{weightError.message}</Status>
            </p>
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

          <fieldset id="question" className="field" tabIndex={-1}>
            <legend>
              Local anaesthetic in last {data.prior_dose_window_hours}
              {"\u00a0"}hours (any{"\u00a0"}route)?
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
                run({ type: "confirm" }, weightError ? "weight" : "volumes");
              }}
            >
              This case has {historyWork(doses.length, isUnsaved(editor))}.
            </Decision>
          )}
        </section>

        {limited && limit && (
          <div className="notice notice-bad limit">
            <p>
              <Status kind="bad">
                {display.kind === "blocked" && "Recorded doses: "}
                {limitLine(limit, limited)}
              </Status>
            </p>
            {canReview && (
              <button type="button" onClick={() => open("history")}>
                Review previous doses
              </button>
            )}
          </div>
        )}

        {hasHistory && (
          <PriorDoses
            calculator={calculator}
            state={state}
            evaluation={evaluation}
            run={run}
            onBack={() => open("results")}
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
              calculator={calculator}
              result={display.result}
              chosen={state.selectedFormulation}
              exampleLabel={exampleLabel}
              run={run}
              onManage={onManage}
            />
          ) : (
            <>
              {exampleLabel && (
                <p className="example-tag">
                  {exampleLabel} · Test values, not a patient case
                </p>
              )}
              <h2 id="volumes" tabIndex={-1} className="pane-title">
                Remaining volumes
              </h2>
              {onManage && (
                <DosesBar
                  count={doses.length}
                  result={null}
                  onManage={onManage}
                />
              )}
              {started ? (
                <div className="notice">
                  <p>
                    <Status kind="warn">No volumes shown</Status>
                  </p>
                  <ul className="gaps">
                    {display.gaps.map(({ kind, text }) => (
                      <li key={kind}>
                        <p>{text}</p>
                        <button
                          type="button"
                          id={kind === "doses" ? "add-dose-results" : undefined}
                          className={
                            kind === "doses" ? "narrow-only" : undefined
                          }
                          onClick={() => repair(kind)}
                        >
                          {REPAIRS[kind][0]}
                        </button>
                      </li>
                    ))}
                  </ul>
                </div>
              ) : (
                <p>Enter the weight and answer the 4-hour question.</p>
              )}
              <Scope calculator={calculator} />
            </>
          )}
        </section>
      </div>

      <footer className="colophon">
        <Colophon calculator={calculator} />
      </footer>
    </div>
  );
}

/** What "No" would clear: the saved doses, and the dose in the form. */
const historyWork = (count: number, unsaved: boolean) =>
  `${count === 0 ? "no recorded dose" : doseCount(count)} and ${
    unsaved ? "an unsaved dose in the form" : "no unsaved dose"
  }`;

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
