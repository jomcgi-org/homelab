import { useState } from "react";
import { bundle } from "../bundle";
import { Passed } from "../parts/Passed";
import type { Feature, Scenario, Step } from "../wasm/types";

/** The filters, in reading order. A new feature file follows with its title. */
const NAMES: Record<string, string> = {
  local_anaesthetic_single: "Single agent",
  local_anaesthetic_cumulative: "Cumulative",
  local_anaesthetic_safety_boundaries: "Safety boundaries",
  local_anaesthetic_regression_fixes: "Regression fixes",
};
const ORDER = Object.keys(NAMES);
const features = [
  ...ORDER.flatMap((id) => bundle.features.filter((item) => item.id === id)),
  ...bundle.features.filter((item) => !ORDER.includes(item.id)),
];

/** Every word of a scenario that a reader can see. */
const textOf = ({ title, description, example, steps }: Scenario) =>
  [
    title,
    description,
    ...example.map(({ value }) => value),
    ...steps.flatMap(({ keyword, text, table }) => [
      `${keyword} ${text}`,
      ...table.map((row) => row.join(" ")),
    ]),
  ]
    .join("\n")
    .toLowerCase();

/** The scenarios of the specification, with a filter and a search. */
export function Explorer({
  section,
  onTry,
}: {
  /** The id of a scenario to open. */
  section: string | null;
  onTry: (feature: Feature, scenario: Scenario) => void;
}) {
  const [file, setFile] = useState("");
  const [search, setSearch] = useState("");
  // A change of the round opens or closes every scenario again.
  const [all, setAll] = useState({ open: false, round: 0 });

  const words = search.toLowerCase().split(/\s+/).filter(Boolean);
  const found = features
    .filter(({ id }) => file === "" || id === file)
    .map((feature) => ({
      feature,
      scenarios: feature.scenarios.filter((scenario) => {
        const text = textOf(scenario);
        return words.every((word) => text.includes(word));
      }),
    }))
    .filter(({ scenarios }) => scenarios.length > 0);
  const shown = found.flatMap(({ scenarios }) => scenarios).length;

  return (
    <section id="bdd-specs" tabIndex={-1} aria-labelledby="scenarios-title">
      <h2 id="scenarios-title">Scenarios</h2>
      <p className="prose">
        "Given" is the patient, "When" is the calculation, and "Then" is the
        answer that a clinician expects. Select "Try in calculator" to see the
        same values in the live calculator.
      </p>
      <fieldset className="field">
        <legend>Specification</legend>
        <div className="segments">
          {[
            ["", "All"],
            ...features.map(({ id, title }) => [id, NAMES[id] ?? title]),
          ].map(([id = "", name]) => (
            <label key={id}>
              <input
                type="radio"
                name="feature"
                checked={file === id}
                onChange={() => setFile(id)}
              />
              <span>{name}</span>
            </label>
          ))}
        </div>
      </fieldset>
      <div className="search">
        <div className="field">
          <label htmlFor="search">Search the scenarios</label>
          <input
            id="search"
            type="search"
            value={search}
            onChange={(event) => setSearch(event.target.value)}
          />
        </div>
        <button
          type="button"
          onClick={() =>
            setAll(({ open, round }) => ({ open: !open, round: round + 1 }))
          }
        >
          {all.open ? "Close all steps" : "Open all steps"}
        </button>
      </div>
      <p className="note" role="status">
        {shown === 0
          ? "No scenario has these words."
          : `${shown} of ${bundle.summary.scenarios} scenarios`}
      </p>

      {found.map(({ feature, scenarios }) => (
        <section key={feature.id} aria-labelledby={`feature-${feature.id}`}>
          <h3 id={`feature-${feature.id}`} className="feature">
            {feature.title}
          </h3>
          {feature.description.split(/\n\s*\n/).map((text) => (
            <p key={text} className="prose">
              {text}
            </p>
          ))}
          <ul className="rows">
            {scenarios.map((scenario) => (
              <li
                key={scenario.id}
                id={scenario.id}
                tabIndex={-1}
                className="scenario"
                data-scenario={scenario.id}
              >
                <div className="section-head">
                  <h4 id={`${scenario.id}-title`}>{scenario.title}</h4>
                  <div className="section-head">
                    {" "}
                    <Passed passed={scenario.passed} />
                    <button
                      type="button"
                      aria-describedby={`${scenario.id}-title`}
                      onClick={() => onTry(feature, scenario)}
                    >
                      Try in calculator
                    </button>
                  </div>{" "}
                </div>
                {scenario.example.length > 0 && (
                  <p className="note">
                    Example:{" "}
                    {scenario.example
                      .map(({ name, value }) => `${name} ${value}`)
                      .join(", ")}
                  </p>
                )}
                {scenario.description && (
                  <p className="prose">{scenario.description}</p>
                )}
                <details
                  key={all.round}
                  open={all.open || scenario.id === section}
                >
                  <summary>
                    Steps
                    <span className="visually-hidden">: {scenario.title}</span>
                  </summary>
                  <ol className="gherkin">
                    {scenario.steps.map((step) => (
                      <StepRow key={step.line} step={step} />
                    ))}
                  </ol>
                </details>
              </li>
            ))}
          </ul>
        </section>
      ))}
    </section>
  );
}

function StepRow({ step }: { step: Step }) {
  const [head, ...rows] = step.table;
  return (
    <li>
      <p>
        <strong>{step.keyword}</strong> {step.text}
      </p>
      {head && (
        <table>
          <thead>
            <tr>
              {head.map((cell) => (
                <th key={cell} scope="col">
                  {cell}
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {rows.map((row) => (
              <tr key={row.join()}>
                {row.map((cell, index) => (
                  <td key={index} className={index > 0 ? "number" : undefined}>
                    {/* A number and its unit stay on one line. */}
                    {cell.replace(/ (?=m[lg])/g, "\u00a0")}
                  </td>
                ))}
              </tr>
            ))}
          </tbody>
        </table>
      )}
      {step.expected !== null && (
        <div className="check">
          {step.actual === step.expected && step.expected.length > 80 ? (
            // A list of volumes, or a whole answer, is too long to read twice.
            <span>
              Expected and calculated values are the same for the whole answer.
            </span>
          ) : (
            <>
              <span>
                Expected <span className="number">{step.expected}</span>
              </span>
              <span>
                Calculated <span className="number">{step.actual}</span>
              </span>
            </>
          )}
          <Passed passed={step.status === "passed"} />
        </div>
      )}
    </li>
  );
}
