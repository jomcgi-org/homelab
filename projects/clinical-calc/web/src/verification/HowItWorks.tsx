import type { ClinicalCalcEngine } from "../wasm/bridge";
import type { LocalAnaestheticResult } from "../wasm/types";

// The worked example. The engine calculates its numbers when the page opens.
const EXAMPLE = {
  weight_kg: "70",
  prior_doses: [
    { drug: "lidocaine", concentration_percent: "1", volume_ml: "7" },
  ],
};

/** Each fault, and what the calculator shows now. The scenarios assert it. */
const FIXES = [
  {
    where: "Previous site (AppGyver)",
    before:
      "Above the maximum dose, 0.25% and 0.5% Levobupivacaine showed a negative volume. For 70 kg after 30 ml of 1% Lidocaine, the sum gives -24.00 ml and -12.00 ml.",
    now: "0.00 ml and MAX DOSE EXCEEDED for every drug at every strength.",
  },
  {
    where: "Draft (mesop-la-calc)",
    before:
      "Plain Lidocaine used 4.5 mg/kg. For 70 kg that is 31.50 ml of 1%, one and a half times the correct maximum.",
    now: "3 mg/kg, which is 21.00 ml of 1% for 70 kg.",
  },
  {
    where: "Draft (mesop-la-calc)",
    before: "It had no Lidocaine with Adrenaline and no Levobupivacaine.",
    now: "All four drugs, at each standard strength.",
  },
  {
    where: "Draft (mesop-la-calc)",
    before:
      "Text in the weight box stopped the program, and a negative weight gave a result.",
    now: "Each weight outside 5 to 120 kg gets a clear refusal, and so does text.",
  },
  {
    where: "Draft (mesop-la-calc)",
    before: "A large earlier dose multiplied by a negative share.",
    now: "The remaining share is never less than zero.",
  },
];

export function HowItWorks({ engine }: { engine: ClinicalCalcEngine }) {
  const answer = engine.evaluate<LocalAnaestheticResult>(
    "local_anaesthetic",
    EXAMPLE,
  );
  const result = answer.ok ? answer.result : null;
  const dose = result?.prior_doses[0];
  const plain = result?.drugs.find(({ id }) => id === "lidocaine");
  const adrenaline = result?.drugs.find(
    ({ id }) => id === "lidocaine_with_adrenaline",
  )?.concentrations[0];

  return (
    <>
      <section id="how-it-works" tabIndex={-1} aria-labelledby="how-title">
        <h2 id="how-title">How the calculation works</h2>
        {result && dose && plain && adrenaline && (
          <>
            <p className="prose">
              The example is a patient of {result.weight_kg} kg who had{" "}
              {dose.volume_ml} ml of {dose.concentration_percent}%{" "}
              {dose.drug_name} in the last 4 hours. The calculator worked out
              these numbers when this page opened.
            </p>
            <ol className="steps">
              <li>
                <h3>The weight sets the maximum dose</h3>
                <p>
                  Each drug has a limit in mg for each kg. {plain.name} has{" "}
                  {plain.max_mg_per_kg} mg/kg, so {result.weight_kg} kg gives{" "}
                  <span className="number">{plain.max_mg} mg</span>. This is a
                  weight-based limit only. The calculator does not apply the
                  fixed limits of the product information for an adult.
                </p>
              </li>
              <li>
                <h3>The strength turns ml into mg</h3>
                <p>
                  1% is 10 mg in each ml. So {dose.volume_ml} ml of{" "}
                  {dose.concentration_percent}% is{" "}
                  <span className="number">{dose.dose_mg} mg</span>.
                </p>
              </li>
              <li>
                <h3>Each dose uses a share of the maximum</h3>
                <p>
                  Here the share is{" "}
                  <span className="number">{dose.fraction_of_max_exact}</span>.
                  The effects of different local anaesthetics add up, so the
                  shares of all doses are added.
                </p>
              </li>
              <li>
                <h3>
                  The weight-based share that is left applies to every drug
                </h3>
                <p>
                  <span className="number">
                    {result.remaining_fraction_exact}
                  </span>{" "}
                  of the maximum is left, for each drug at each strength.
                </p>
              </li>
              <li>
                <h3>The numbers stay exact fractions</h3>
                <p>
                  The calculator keeps{" "}
                  <span className="number">{result.used_fraction_exact}</span>{" "}
                  and not 0.3333. No small error builds up from dose to dose.
                </p>
              </li>
              <li>
                <h3>The screen never shows more than is left</h3>
                <p>
                  A volume is rounded down: the exact{" "}
                  <span className="number">
                    {adrenaline.remaining_ml_exact} ml
                  </span>{" "}
                  of 1% Lidocaine with Adrenaline shows as{" "}
                  <span className="number">{adrenaline.remaining_ml} ml</span>.
                  The used share is rounded up, to{" "}
                  <span className="number">{result.percent_used}%</span>.
                </p>
              </li>
            </ol>
          </>
        )}
      </section>

      <section id="fixes" tabIndex={-1} aria-labelledby="fixes-title">
        <h2 id="fixes-title">Fixes over the previous site</h2>
        <p className="prose">
          The scenarios of the filter "Regression fixes" check each of these
          faults, so none can return unseen.
        </p>
        <table className="stack" aria-labelledby="fixes-title">
          <thead>
            <tr>
              <th scope="col">Version</th>
              <th scope="col">Fault</th>
              <th scope="col">This calculator</th>
            </tr>
          </thead>
          <tbody>
            {FIXES.map(({ where, before, now }) => (
              <tr key={before}>
                <th scope="row">{where}</th>
                <td data-label="Fault">{before}</td>
                <td data-label="Now">{now}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </section>
    </>
  );
}
