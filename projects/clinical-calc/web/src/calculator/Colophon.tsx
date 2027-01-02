import type { Calculator } from "../wasm/types";

/**
 * The version of the rules, and the address for feedback. It is in the rules,
 * and at the end of the calculator on a wide screen.
 */
export const Colophon = ({ calculator }: { calculator: Calculator }) => (
  <p className="note provenance">
    Rules v{calculator.version} · Calculated locally ·{" "}
    <a href={`mailto:${calculator.feedback_email}`}>Feedback</a>
  </p>
);
