// What the clinician entered. Every value stays the text of its field: the
// engine reads it, checks it and refuses it. Nothing here calculates a dose.
import type {
  EngineError,
  Evaluation,
  LocalAnaestheticRequest,
  LocalAnaestheticResult,
  PriorDose,
  Scenario,
} from "../wasm/types";

/**
 * The answer to the 4-hour question. It is null before the first answer.
 * "unknown" is an answer on the page only: the engine never gets it as "no".
 */
export type HistoryAnswer = "no" | "yes" | "unknown" | null;

/** What a narrow screen shows below the patient. A wide one shows both. */
export type MobilePane = "history" | "results";

/** The case on the page: the clinician's own, or a test scenario. */
export type Mode = "working" | "example";

interface Draft {
  draft: PriorDose;
  /** The values at the start. A draft that differs from them is unsaved work. */
  initial: PriorDose;
  /** A save failed, and the dose is not yet saved or cancelled. */
  addFailed: boolean;
  /** Why the save failed. It goes when a value changes, and addFailed stays. */
  error: EngineError | null;
  /** What Cancel restores: the pane, and the id of the control with the focus. */
  opener: { pane: MobilePane; id: string };
}

/** One dose in the form. It does not count before the clinician saves it. */
export type DoseEditorState =
  (Draft & { mode: "add" }) | (Draft & { mode: "edit"; index: number });

/** A step that removes work. It waits for a decision of the clinician. */
export type ConflictState =
  | { kind: "switch-to-no" }
  | { kind: "remove-dose"; index: number }
  | { kind: "clear-doses" }
  | { kind: "new-case" };

export interface Formulation {
  drugId: string;
  concentration: string;
}

export interface CaseState {
  weight: string;
  historyAnswer: HistoryAnswer;
  /** The saved doses only. An edit changes one of them in one step, on save. */
  doses: PriorDose[];
  editor: DoseEditorState | null;
  pendingConflict: ConflictState | null;
  /** The result that the clinician opened. It never comes from a dose. */
  selectedFormulation: Formulation | null;
  mobilePane: MobilePane;
}

export interface ExampleCase extends CaseState {
  scenario: {
    id: string;
    title: string;
    /** True after a change to the values of the scenario. */
    changed: boolean;
  };
}

/** Both cases. A test scenario never touches the working case. */
export interface Cases {
  activeMode: Mode;
  workingCase: CaseState;
  exampleCase: ExampleCase | null;
}

const NO_DOSE: PriorDose = {
  drug: "",
  concentration_percent: "",
  volume_ml: "",
};

export const EMPTY_CASE: CaseState = {
  weight: "",
  historyAnswer: null,
  doses: [],
  editor: null,
  pendingConflict: null,
  selectedFormulation: null,
  mobilePane: "results",
};

export const NO_CASES: Cases = {
  activeMode: "working",
  workingCase: EMPTY_CASE,
  exampleCase: null,
};

/** Reports whether the form holds work that a step away would lose. */
export const isUnsaved = (editor: DoseEditorState | null) =>
  editor !== null &&
  (editor.addFailed ||
    editor.draft.drug !== editor.initial.drug ||
    editor.draft.concentration_percent !==
      editor.initial.concentration_percent ||
    editor.draft.volume_ml !== editor.initial.volume_ml);

/** Reports whether the clinician entered anything. */
export const isStarted = (state: CaseState) =>
  state.weight.trim() !== "" ||
  state.historyAnswer !== null ||
  state.doses.length > 0 ||
  state.editor !== null ||
  state.selectedFormulation !== null;

export type CaseAction =
  | { type: "weight"; weight: string }
  | { type: "answer"; answer: Exclude<HistoryAnswer, null> }
  /** Opens the form: for a new dose, or for the saved dose at `index`. */
  | { type: "open-editor"; index?: number; openerId: string }
  | { type: "draft"; draft: PriorDose }
  /** `editor` is the form that the engine checked. See `reduceCase`. */
  | { type: "save"; editor: DoseEditorState; another: boolean }
  | { type: "refuse"; editor: DoseEditorState; error: EngineError }
  | { type: "cancel-editor" }
  | { type: "ask"; conflict: ConflictState }
  | { type: "keep" }
  | { type: "confirm" }
  | { type: "select"; formulation: Formulation | null }
  | { type: "pane"; pane: MobilePane };

export type Action =
  | CaseAction
  | { type: "load"; scenario: Scenario }
  | { type: "mode"; mode: Mode };

/**
 * The pane of a narrow screen. An open form, or a question about the recorded
 * doses, is always on the screen. Without a history there is only the result.
 */
export function visiblePane({
  historyAnswer,
  doses,
  editor,
  pendingConflict,
  mobilePane,
}: CaseState): MobilePane {
  if (
    editor ||
    pendingConflict?.kind === "remove-dose" ||
    pendingConflict?.kind === "clear-doses"
  )
    return "history";
  return historyAnswer === "yes" || doses.length > 0 ? mobilePane : "results";
}

const newDose = (
  initial: PriorDose,
  opener: Draft["opener"],
): DoseEditorState => ({
  mode: "add",
  draft: initial,
  initial,
  addFailed: false,
  error: null,
  opener,
});

function reduceCase(state: CaseState, action: CaseAction): CaseState {
  const { doses, editor, mobilePane } = state;
  switch (action.type) {
    case "weight":
      return { ...state, weight: action.weight };
    case "answer": {
      const { answer } = action;
      if (answer === "no" && (doses.length > 0 || isUnsaved(editor)))
        return { ...state, pendingConflict: { kind: "switch-to-no" } };
      const kept = isUnsaved(editor) ? editor : null;
      const openFirst = answer === "yes" && doses.length === 0;
      return {
        ...state,
        historyAnswer: answer,
        pendingConflict: null,
        selectedFormulation: null,
        // An answer of No or Yes leads to the result, unless a dose is open.
        mobilePane:
          openFirst || kept
            ? "history"
            : answer === "unknown"
              ? mobilePane
              : "results",
        editor: openFirst
          ? (kept ?? newDose(NO_DOSE, { pane: "results", id: "question" }))
          : kept,
      };
    }
    case "open-editor": {
      const opener = { pane: mobilePane, id: action.openerId };
      const { index } = action;
      const dose = index === undefined ? undefined : doses[index];
      return {
        ...state,
        pendingConflict: null,
        mobilePane: "history",
        editor:
          index !== undefined && dose
            ? { ...newDose(dose, opener), mode: "edit", index }
            : newDose(NO_DOSE, opener),
      };
    }
    case "draft":
      return editor
        ? { ...state, editor: { ...editor, draft: action.draft, error: null } }
        : state;
    case "save": {
      // A second submit of the same form finds another one, or none.
      if (!editor || editor !== action.editor) return state;
      const { draft } = editor;
      return {
        ...state,
        pendingConflict: null,
        doses:
          editor.mode === "add"
            ? [...doses, draft]
            : doses.map((dose, index) =>
                index === editor.index ? draft : dose,
              ),
        editor: action.another
          ? // The doses so far are complete, so Cancel goes to their result.
            newDose(
              { ...draft, volume_ml: "" },
              { pane: "results", id: "volumes" },
            )
          : null,
        mobilePane: action.another ? "history" : "results",
      };
    }
    case "refuse":
      return editor && editor === action.editor
        ? {
            ...state,
            editor: { ...editor, addFailed: true, error: action.error },
          }
        : state;
    case "cancel-editor":
      return editor
        ? { ...state, editor: null, mobilePane: editor.opener.pane }
        : state;
    case "ask":
      return { ...state, pendingConflict: action.conflict };
    case "keep":
      return { ...state, pendingConflict: null };
    case "confirm":
      switch (state.pendingConflict?.kind) {
        case "switch-to-no":
          return {
            ...state,
            historyAnswer: "no",
            doses: [],
            editor: null,
            pendingConflict: null,
            selectedFormulation: null,
            mobilePane: "results",
          };
        case "remove-dose": {
          const removed = state.pendingConflict.index;
          return {
            ...state,
            doses: doses.filter((_, index) => index !== removed),
            pendingConflict: null,
            mobilePane: "history",
          };
        }
        case "clear-doses":
          return {
            ...EMPTY_CASE,
            weight: state.weight,
          };
        case "new-case":
          return EMPTY_CASE;
        default:
          return state;
      }
    case "select":
      return {
        ...state,
        selectedFormulation: action.formulation,
        mobilePane: "results",
      };
    case "pane":
      return { ...state, mobilePane: action.pane };
  }
}

function load(scenario: Scenario): ExampleCase {
  const { id, title, try_in_calculator: request } = scenario;
  const doses = request.prior_doses ?? [];
  // As the engine reads a scenario that does not state the answer.
  const given = request.local_anaesthetic_in_last_4_hours ?? doses.length > 0;
  return {
    ...EMPTY_CASE,
    weight: request.weight_kg,
    historyAnswer: given ? "yes" : "no",
    doses,
    mobilePane: "results",
    scenario: { id, title, changed: false },
  };
}

export function reduce(cases: Cases, action: Action): Cases {
  const { activeMode, workingCase, exampleCase } = cases;
  switch (action.type) {
    case "load":
      return {
        ...cases,
        activeMode: "example",
        exampleCase: load(action.scenario),
      };
    case "mode": {
      // Without an example there is only the working case.
      const mode = exampleCase ? action.mode : "working";
      return mode === activeMode ? cases : { ...cases, activeMode: mode };
    }
  }
  const current = activeCase(cases);
  // A new case leaves nothing behind, also not in the other mode.
  if (action.type === "confirm" && current.pendingConflict?.kind === "new-case")
    return NO_CASES;
  const next = reduceCase(current, action);
  if (next === current) return cases;
  if (current === workingCase) return { ...cases, workingCase: next };
  const { scenario } = current as ExampleCase;
  const changed =
    scenario.changed ||
    next.weight !== current.weight ||
    next.historyAnswer !== current.historyAnswer ||
    next.doses !== current.doses;
  return {
    ...cases,
    exampleCase: { ...next, scenario: { ...scenario, changed } },
  };
}

/** The case that the page shows. */
export const activeCase = (cases: Cases): CaseState | ExampleCase =>
  (cases.activeMode === "example" && cases.exampleCase) || cases.workingCase;

/**
 * The request for the engine: exactly the saved values. It has no answer for
 * "unknown", and the engine refuses an answer that disagrees with the doses.
 */
export function toRequest({
  weight,
  historyAnswer,
  doses,
}: Pick<CaseState, "weight" | "historyAnswer" | "doses">) {
  const request: LocalAnaestheticRequest = {
    weight_kg: weight.trim(),
    prior_doses: doses,
  };
  if (historyAnswer === "yes" || historyAnswer === "no")
    request.local_anaesthetic_in_last_4_hours = historyAnswer === "yes";
  return request;
}

/** The dose with an error, from a path such as `prior_doses[1].volume_ml`. */
export function faultOf(field: string | null | undefined) {
  const match = /^prior_doses\[(\d+)\]\.(\w+)$/.exec(field ?? "");
  return match && { index: Number(match[1]), key: match[2] };
}

/** One thing that stands between the clinician and the volumes. */
export interface Gap {
  kind: "decision" | "draft" | "weight" | "history" | "doses" | "refused";
  text: string;
}

export type DisplayState =
  | { kind: "results"; result: LocalAnaestheticResult }
  | {
      kind: "blocked";
      /** At least one, in the order in which to close them. */
      gaps: Gap[];
      /** Set when the saved doses alone reach the limit at this weight. */
      recorded: LocalAnaestheticResult | null;
    };

/**
 * The only function that lets a volume on the page. `committed` is the answer of
 * the engine for the saved values, and `weightError` its refusal of the weight.
 */
export function deriveDisplayState(
  state: CaseState,
  committed: Evaluation<LocalAnaestheticResult>,
  weightError: EngineError | null,
): DisplayState {
  const { weight, historyAnswer, doses, editor, pendingConflict } = state;
  const gaps: Gap[] = [];
  if (pendingConflict)
    gaps.push({ kind: "decision", text: "Answer the open question" });
  if (editor)
    gaps.push({
      kind: "draft",
      text:
        editor.mode === "edit"
          ? `Save or cancel the change to dose ${editor.index + 1}`
          : "Save or cancel the previous dose in the form",
    });
  if (weight.trim() === "")
    gaps.push({ kind: "weight", text: "Enter the weight" });
  else if (weightError)
    gaps.push({ kind: "weight", text: weightError.message });
  if (historyAnswer === null)
    gaps.push({ kind: "history", text: "Answer the 4-hour question" });
  else if (historyAnswer === "unknown")
    gaps.push({
      kind: "history",
      text: "Confirm the 4-hour history, then select No or Yes",
    });
  else if (historyAnswer === "yes" && doses.length === 0 && !editor)
    gaps.push({ kind: "doses", text: "Record each previous dose" });
  // What is left: a saved dose that the engine refuses, or a contradiction.
  if (gaps.length === 0 && !committed.ok)
    gaps.push({ kind: "refused", text: committed.error.message });

  if (gaps.length === 0 && committed.ok)
    return { kind: "results", result: committed.result };
  return {
    kind: "blocked",
    gaps,
    recorded:
      doses.length > 0 &&
      committed.ok &&
      committed.result.limit_status !== "below_limit"
        ? committed.result
        : null,
  };
}
