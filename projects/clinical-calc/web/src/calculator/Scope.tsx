import type { Calculator } from "../wasm/types";

/** What the limits leave out. It is above the volumes in every result view. */
export function Scope({ calculator }: { calculator: Calculator }) {
  return (
    <div className="scope">
      <p>
        <strong>{calculator.reference_data.fixed_limit_warning}</strong>
      </p>
      <p>No adjustment for patient factors or injection site.</p>
    </div>
  );
}
