// What the clinician entered. Every value stays the text of its field: the
// engine reads it, checks it and refuses it.
import type {
  EngineError,
  Feature,
  LocalAnaestheticRequest,
  PriorDose,
  Scenario,
} from "../wasm/types";

/** The answer to the 4-hour question. Nobody answered it yet when it is null. */
export type Answer = "no" | "yes" | null;

export interface LoadedScenario {
  id: string;
  title: string;
  feature: string;
  /** True after a change to the values of the scenario. */
  changed: boolean;
}

export interface Entry {
  weight: string;
  answer: Answer;
  doses: PriorDose[];
  /** The dose in the form. It does not count before the clinician adds it. */
  draft: PriorDose;
  /** An add failed, and the dose is not yet added or discarded. */
  addFailed: boolean;
  /** Why the add failed. It goes when a value changes, and addFailed stays. */
  addError: EngineError | null;
  scenario: LoadedScenario | null;
}

/**
 * Reports whether a dose waits in the form. The remaining volumes do not include
 * it, so the page must not show them.
 */
export const isPending = ({ draft, addFailed }: Entry) =>
  addFailed || draft.volume_ml.trim() !== "";

export type Action =
  | { type: "weight"; weight: string }
  | { type: "answer"; answer: Answer }
  | { type: "draft"; draft: PriorDose }
  | { type: "add" }
  | { type: "refuse"; error: EngineError }
  | { type: "discard" }
  | { type: "remove"; index: number }
  | { type: "clear" }
  | { type: "reset" }
  | { type: "load"; feature: Feature; scenario: Scenario }
  | { type: "dismiss" };

const NO_DOSE: PriorDose = {
  drug: "",
  concentration_percent: "",
  volume_ml: "",
};

export const EMPTY: Entry = {
  weight: "",
  answer: null,
  doses: [],
  draft: NO_DOSE,
  addFailed: false,
  addError: null,
  scenario: null,
};

export function reduce(entry: Entry, action: Action): Entry {
  const changed = {
    ...entry,
    addError: null,
    scenario: entry.scenario && { ...entry.scenario, changed: true },
  };
  switch (action.type) {
    case "weight":
      return { ...changed, weight: action.weight };
    case "answer":
      return { ...changed, answer: action.answer };
    case "draft":
      return { ...entry, addError: null, draft: action.draft };
    case "add":
      return {
        ...changed,
        doses: [...entry.doses, entry.draft],
        // The next dose is often the same drug at the same strength.
        draft: { ...entry.draft, volume_ml: "" },
        addFailed: false,
      };
    case "refuse":
      return { ...entry, addFailed: true, addError: action.error };
    case "discard":
      return {
        ...entry,
        draft: { ...entry.draft, volume_ml: "" },
        addFailed: false,
        addError: null,
      };
    case "remove":
      return {
        ...changed,
        doses: entry.doses.filter((_, index) => index !== action.index),
      };
    case "clear":
      return { ...changed, doses: [], draft: NO_DOSE, addFailed: false };
    case "reset":
      return EMPTY;
    case "dismiss":
      return { ...entry, scenario: null };
    case "load": {
      const { id, title, try_in_calculator: request } = action.scenario;
      const doses = request.prior_doses ?? [];
      const given =
        request.local_anaesthetic_in_last_4_hours ?? doses.length > 0;
      return {
        weight: request.weight_kg,
        answer: given ? "yes" : "no",
        doses,
        draft: NO_DOSE,
        addFailed: false,
        addError: null,
        scenario: { id, title, feature: action.feature.title, changed: false },
      };
    }
  }
}

/**
 * The request for the engine: exactly what is on the screen. The engine refuses
 * an answer that does not agree with the list of doses.
 */
export function toRequest({ weight, answer, doses }: Entry) {
  const request: LocalAnaestheticRequest = {
    weight_kg: weight.trim(),
    prior_doses: doses,
  };
  if (answer) request.local_anaesthetic_in_last_4_hours = answer === "yes";
  return request;
}

/** The dose with an error, from a path such as `prior_doses[1].volume_ml`. */
export function faultOf(field: string | null | undefined) {
  const match = /^prior_doses\[(\d+)\]\.(\w+)$/.exec(field ?? "");
  return match && { index: match[1], key: match[2] };
}
