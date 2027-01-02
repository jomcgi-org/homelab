import { Scroll } from "../parts/Scroll";
import type { Calculator } from "../wasm/types";

const EQUATIONS = [
  "Maximum dose (mg) = weight (kg) × limit (mg/kg)",
  "Concentration (mg/ml) = strength (% w/v) × 10",
  "Previous dose (mg) = volume (ml) × concentration (mg/ml)",
  "Fraction used = Σ (previous dose / drug maximum dose)",
  "Fraction remaining = max(0, 1 − fraction used)",
  "Remaining volume (ml) = maximum dose × fraction remaining / concentration",
];

export function HowItWorks({ calculator }: { calculator: Calculator }) {
  return (
    <section id="how-it-works" tabIndex={-1} aria-labelledby="how-title">
      <h2 id="how-title">Formulary &amp; calculation</h2>
      <Formulary calculator={calculator} />
      <h3>Calculation</h3>
      <Equations />
    </section>
  );
}

/** The limits and the strengths of the engine, and the scope of the model. */
export function Formulary({ calculator }: { calculator: Calculator }) {
  const data = calculator.reference_data;
  return (
    <>
      <Scroll label="Formulary">
        <table className="formulary" aria-label="Formulary">
          <thead>
            <tr>
              <th scope="col">Drug</th>
              <th scope="col">Limit (mg/kg)</th>
              <th scope="col">Strengths (% w/v)</th>
            </tr>
          </thead>
          <tbody>
            {data.formulary.map((drug) => (
              <tr key={drug.id}>
                <th scope="row">{drug.name}</th>
                <td className="number">{drug.max_mg_per_kg}</td>
                <td className="strengths">
                  {drug.concentrations_percent.join(", ")}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </Scroll>
      <p className="note">
        Weight {data.min_weight_kg}–{data.max_weight_kg} kg · Previous doses
        (all routes) within {data.prior_dose_window_hours} hours · Weight-based
        limits only (no fixed adult product limits) · No adjustment for patient
        factors or injection site
      </p>
    </>
  );
}

/** The calculation as equations, and the rules for rounding. */
export function Equations() {
  return (
    <>
      <ul className="equations">
        {EQUATIONS.map((equation) => (
          <li key={equation}>
            <code>{equation}</code>
          </li>
        ))}
      </ul>
      <p className="note prose">
        Exact rational arithmetic (i128). Remaining volumes and remaining
        percentages round down to 2 decimal places; used percentages round up.
        Limit status uses the exact fraction.
      </p>
    </>
  );
}
