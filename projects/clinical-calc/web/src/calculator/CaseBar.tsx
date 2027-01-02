import { doseCount } from "./limits";
import type { CaseState, MobilePane } from "./state";

/** The history in a few words, with a mark for a dose that is not saved. */
function historyWords({ historyAnswer, doses, editor }: CaseState) {
  const words =
    doses.length > 0
      ? doseCount(doses.length) +
        (historyAnswer === "unknown" ? ", history unknown" : "")
      : historyAnswer === "no"
        ? doseCount(0)
        : historyAnswer === "yes"
          ? "0 doses recorded"
          : historyAnswer === "unknown"
            ? "History unknown"
            : "History unanswered";
  return editor
    ? `${words} · ${editor.mode === "edit" ? "editing" : "draft"}`
    : words;
}

/** The case in one row. On a phone, its buttons change the pane. */
export function CaseBar({
  state,
  weightValid,
  isExample,
  onOpen,
  onNewCase,
}: {
  state: CaseState;
  weightValid: boolean;
  isExample: boolean;
  onOpen: (pane: MobilePane) => void;
  onNewCase: () => void;
}) {
  const weight = state.weight.trim();
  const item = (pane: MobilePane, purpose: string, words: string) => (
    <button
      type="button"
      className={`to-${pane}`}
      aria-current={state.mobilePane === pane ? "true" : undefined}
      onClick={() => onOpen(pane)}
    >
      <span>
        {purpose && <span className="visually-hidden">{purpose} </span>}
        {words}
      </span>
    </button>
  );
  return (
    <nav className="casebar" aria-label="Case summary">
      {isExample && (
        <p className="casebar-mode">Test values, not a patient case</p>
      )}
      <div className="casebar-row">
        {item(
          "entry",
          "Weight:",
          weight === ""
            ? "Weight needed"
            : weightValid
              ? `${weight} kg`
              : "Invalid weight",
        )}
        {item("history", "4-hour history:", historyWords(state))}
        {item("results", "", "Results")}
        <button
          type="button"
          id="new-case"
          className="new-case"
          onClick={onNewCase}
        >
          <span>New case</span>
        </button>
      </div>
    </nav>
  );
}
