import { useEffect, useRef } from "react";
import { Sources } from "../parts/Sources";
import { PATHS } from "../routes";
import { Equations, Formulary } from "../verification/HowItWorks";
import type { Calculator } from "../wasm/types";
import { Colophon } from "./Colophon";
import { Scope } from "./Scope";

/** The rules of the calculator, to read during a case. It changes nothing. */
export function RulesPanel({
  calculator,
  onClose,
}: {
  calculator: Calculator;
  onClose: () => void;
}) {
  const heading = useRef<HTMLHeadingElement>(null);
  useEffect(() => {
    heading.current?.focus({ preventScroll: true });
    window.scrollTo(0, 0);
  }, []);
  return (
    <div className="calculator rules" id="rules">
      <div className="rules-head">
        <h1 ref={heading} tabIndex={-1}>
          Rules
        </h1>
        <button type="button" onClick={onClose}>
          Back to calculator
        </button>
      </div>
      <Scope calculator={calculator} />
      <h2>Formulary</h2>
      <Formulary calculator={calculator} />
      <h2>Calculation and rounding</h2>
      <Equations />
      <h2>Sources</h2>
      <Sources calculator={calculator} />
      <h2>Checks and reference</h2>
      <p className="links">
        <a href={PATHS.verification}>Scenarios &amp; verification</a>
        <a href={PATHS.api}>Rust API</a>
      </p>
      <Colophon calculator={calculator} />
    </div>
  );
}
