import type { ReactNode } from "react";
import type { Calculator } from "../wasm/types";

/** What the limits leave out. It is above the volumes in every result view. */
export function Scope({
  calculator,
  children,
}: {
  calculator: Calculator;
  /** One more sentence, for the view that compares the volumes. */
  children?: ReactNode;
}) {
  return (
    <div className="scope">
      <p>
        <strong>{calculator.reference_data.fixed_limit_warning}</strong>
      </p>
      <p>No adjustment for patient factors or injection site.</p>
      {children && <p>{children}</p>}
    </div>
  );
}
