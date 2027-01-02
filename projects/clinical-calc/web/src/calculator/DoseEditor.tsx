import { useMemo, type FormEvent } from "react";
import { Status } from "../parts/Status";
import type { ClinicalCalcEngine } from "../wasm/bridge";
import type {
  Calculator,
  EngineError,
  LocalAnaestheticResult,
  PriorDose,
} from "../wasm/types";
import { faultOf, toRequest, type DoseEditorState } from "./state";
import type { Run } from "./CalculatorView";
import { focusOnForm } from "./focus";

/** The field of the form for each key of a dose. */
const FIELDS: Record<string, string> = {
  drug: "drug",
  concentration_percent: "strength",
  volume_ml: "volume",
};

/** The form for one previous dose: a new one, or a copy of a saved one. */
export function DoseEditor({
  engine,
  calculator,
  editor,
  doses,
  weight,
  weightValid,
  run,
  onFailure,
}: {
  engine: ClinicalCalcEngine;
  calculator: Calculator;
  editor: DoseEditorState;
  doses: PriorDose[];
  weight: string;
  weightValid: boolean;
  run: Run;
  onFailure: (error: unknown) => void;
}) {
  const { formulary, min_weight_kg } = calculator.reference_data;
  const { draft, error } = editor;
  const isEdit = editor.mode === "edit";
  const drug = formulary.find(({ id }) => id === draft.drug);
  const strengths = drug?.concentrations_percent ?? [];
  // The engine gives the mg in each ml, and it needs a weight for an answer.
  const formulations = useMemo(() => {
    const answer = engine.evaluate<LocalAnaestheticResult>(calculator.id, {
      weight_kg: min_weight_kg,
      prior_doses: [],
    });
    return answer.ok ? answer.result.drugs : [];
  }, [engine, calculator, min_weight_kg]);
  const mgPerMl = formulations
    .find(({ id }) => id === draft.drug)
    ?.concentrations.find(
      ({ concentration_percent }) =>
        concentration_percent === draft.concentration_percent,
    )?.mg_per_ml;

  const change = (part: Partial<PriorDose>) =>
    run({ type: "draft", draft: { ...draft, ...part } });
  const chooseDrug = (id: string) => {
    const offered =
      formulary.find((entry) => entry.id === id)?.concentrations_percent ?? [];
    change({
      drug: id,
      // A drug with one strength leaves nothing to choose.
      concentration_percent: offered.length === 1 ? (offered[0] ?? "") : "",
    });
  };

  /** The engine's refusal of this dose, or null when it can join the list. */
  const check = (): EngineError | null => {
    const index = isEdit ? editor.index : doses.length;
    const ask = (list: PriorDose[]) =>
      engine.evaluate<LocalAnaestheticResult>(
        calculator.id,
        toRequest({
          // A dose is right or wrong at any weight, so it does not wait for one.
          weight: weightValid ? weight : min_weight_kg,
          historyAnswer: "yes",
          doses: list,
        }),
      );
    const whole = ask(
      isEdit
        ? doses.map((dose, at) => (at === index ? draft : dose))
        : [...doses, draft],
    );
    if (whole.ok) return null;
    const fault = faultOf(whole.error.field);
    if (!fault || fault.index === index) return whole.error;
    // Another saved dose is at fault. It must not stop the repair of this one.
    const alone = ask([draft]);
    return alone.ok ? null : alone.error;
  };
  const save = (another: boolean) => {
    let refusal;
    try {
      refusal = check();
    } catch (failure) {
      return onFailure(failure);
    }
    if (refusal) {
      const key = faultOf(refusal.field)?.key ?? "";
      return run(
        { type: "refuse", editor, error: refusal },
        FIELDS[key] ?? "volume",
      );
    }
    // A phone closes its keyboard when no field has the focus.
    if (document.activeElement instanceof HTMLElement)
      document.activeElement.blur();
    run({ type: "save", editor, another }, another ? "volume" : "volumes");
  };

  const faulty = error && faultOf(error.field)?.key;
  const field = (key: keyof PriorDose) => ({
    id: FIELDS[key],
    "aria-invalid": faulty === key,
    "aria-describedby": error ? "dose-error" : undefined,
  });
  return (
    <form
      className="dose-editor"
      aria-labelledby="dose-title"
      noValidate
      onSubmit={(event: FormEvent) => {
        event.preventDefault();
        save(false);
      }}
    >
      <h3 id="dose-title">
        {isEdit ? `Edit dose ${editor.index + 1}` : "Add previous dose"}
      </h3>
      <div className="field">
        <label htmlFor="drug">Drug</label>
        <select
          {...field("drug")}
          value={draft.drug}
          onChange={(event) => chooseDrug(event.target.value)}
        >
          <option value="">Select drug</option>
          {draft.drug !== "" && !drug && (
            <option value={draft.drug}>{draft.drug} (not available)</option>
          )}
          {formulary.map(({ id, name }) => (
            <option key={id} value={id}>
              {name}
            </option>
          ))}
        </select>
      </div>
      <div className="pair">
        <div className="field">
          <label htmlFor="strength">Strength (% w/v)</label>
          <select
            {...field("concentration_percent")}
            value={draft.concentration_percent}
            disabled={draft.drug === ""}
            onChange={(event) =>
              change({ concentration_percent: event.target.value })
            }
          >
            <option value="">Select</option>
            {draft.concentration_percent !== "" &&
              !strengths.includes(draft.concentration_percent) && (
                <option value={draft.concentration_percent}>
                  {draft.concentration_percent}% (not available)
                </option>
              )}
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
            {...field("volume_ml")}
            inputMode="decimal"
            autoComplete="off"
            enterKeyHint="done"
            value={draft.volume_ml}
            onChange={(event) => change({ volume_ml: event.target.value })}
          />
        </div>
      </div>
      {error && (
        <p id="dose-error">
          <Status kind="bad">{plain(error.message)}</Status>
        </p>
      )}
      {drug && mgPerMl && (
        <p className="preview">
          <span className="note">To record:</span>{" "}
          <strong>
            {drug.name} {draft.concentration_percent}%
          </strong>{" "}
          <span className="number">({mgPerMl} mg/ml)</span>
        </p>
      )}
      <div className="actions">
        <button type="submit" className="primary">
          {isEdit ? "Save changes" : "Save previous dose"}
        </button>
        {!isEdit && (
          <button type="button" onClick={() => save(true)}>
            Save &amp; add another
          </button>
        )}
        <button
          type="button"
          onClick={() =>
            run(
              { type: "cancel-editor" },
              editor.opener.id,
              "add-dose",
              "volumes",
            )
          }
        >
          Cancel
        </button>
      </div>
    </form>
  );
}

/** The message without "Dose 2: ", because it is in the form of that dose. */
function plain(message: string) {
  const text = message.replace(/^Dose \d+: /, "");
  return text.charAt(0).toUpperCase() + text.slice(1);
}

/** Opens the form and moves the focus to its first field. */
export function openEditor(run: Run, openerId: string, index?: number) {
  run({ type: "open-editor", openerId, index });
  focusOnForm();
}
