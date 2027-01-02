import { useRef, type ReactNode } from "react";
import { Scroll } from "../parts/Scroll";
import { Status } from "../parts/Status";
import type {
  Calculator,
  DrugVolumes,
  LocalAnaestheticResult,
  StrengthVolume,
} from "../wasm/types";
import type { Run } from "./CalculatorView";
import { DosesBar } from "./DosesBar";
import {
  ALL_ZERO,
  allRoundToZero,
  find,
  isRoundedUp,
  LIMIT_WORDS,
  limitLine,
  NOT_REACHED,
  roundsToZero,
  usedWords,
  ZERO_ML,
} from "./limits";
import { Scope } from "./Scope";
import type { Formulation } from "./state";

const rowId = ({ drugId, concentration }: Formulation) =>
  `row-${drugId}-${concentration}`;

/** The answer of the engine. Every number is the text that the engine wrote. */
export function Results({
  calculator,
  result,
  chosen,
  exampleLabel,
  run,
  onManage,
}: {
  calculator: Calculator;
  result: LocalAnaestheticResult;
  chosen: Formulation | null;
  exampleLabel: string | null;
  run: Run;
  onManage?: () => void;
}) {
  /** Where the list was, before one of its rows opened. */
  const scrolled = useRef<number | null>(null);
  const open = find(result.drugs, chosen);
  const bar = (
    <DosesBar
      count={result.prior_doses.length}
      result={result}
      onManage={onManage}
    />
  );

  if (open && chosen)
    return (
      <Focused
        result={result}
        drug={open.drug}
        volume={open.volume}
        exampleLabel={exampleLabel}
        scope={<Scope calculator={calculator} />}
        bar={bar}
        onBack={() => {
          run({ type: "select", formulation: null });
          const row = document.getElementById(rowId(chosen));
          if (scrolled.current === null) return row?.focus();
          window.scrollTo(0, scrolled.current);
          row?.focus({ preventScroll: true });
        }}
      />
    );
  return (
    <>
      {exampleLabel && (
        <p className="example-tag">
          {exampleLabel} · Test values, not a patient case
        </p>
      )}
      <h2 id="volumes" tabIndex={-1} className="pane-title">
        Remaining volumes
      </h2>
      {bar}
      <Scope calculator={calculator}>
        They share one cumulative allowance; do not add formulations together.
      </Scope>
      <Boundary result={result} />
      <div className="comparison">
        {result.drugs.map((drug) => (
          <div
            key={drug.id}
            className="drug-group"
            role="group"
            aria-label={drug.name}
          >
            <ul>
              {drug.concentrations.map((volume) => {
                const formulation = {
                  drugId: drug.id,
                  concentration: volume.concentration_percent,
                };
                return (
                  <li key={volume.concentration_percent}>
                    <button
                      type="button"
                      id={rowId(formulation)}
                      className="formulation"
                      data-drug={drug.id}
                      data-strength={volume.concentration_percent}
                      onClick={() => {
                        scrolled.current = window.scrollY;
                        run({ type: "select", formulation }, "volumes");
                      }}
                    >
                      <span className="formulation-name">
                        <strong>{drug.name}</strong>{" "}
                        {volume.concentration_percent}%
                      </span>{" "}
                      <span className="remaining">
                        {volume.remaining_ml} ml
                      </span>
                      <svg viewBox="0 0 16 16" aria-hidden="true">
                        <path d="M6 3l5 5-5 5" />
                      </svg>
                    </button>
                  </li>
                );
              })}
            </ul>
          </div>
        ))}
      </div>
      <Details result={result} />
    </>
  );
}

/** One strength of one drug, after a tap on its row. */
function Focused({
  result,
  drug,
  volume,
  exampleLabel,
  scope,
  bar,
  onBack,
}: {
  result: LocalAnaestheticResult;
  drug: DrugVolumes;
  volume: StrengthVolume;
  exampleLabel: string | null;
  /** What the limits leave out. It comes before the volume. */
  scope: ReactNode;
  bar: ReactNode;
  onBack: () => void;
}) {
  const name = `${drug.name} ${volume.concentration_percent}%`;
  const rowZero = roundsToZero(result, volume) && !allRoundToZero(result);
  const rowZeroNotice = rowZero && (
    <div className="notice">
      <p>
        <Status kind="warn">
          {name} rounds down to <span className="number">{ZERO_ML}</span>
        </Status>
      </p>
      <p>
        {NOT_REACHED}. Other formulations may still have a non-zero remaining
        volume.
      </p>
    </div>
  );
  return (
    <>
      {exampleLabel && (
        <p className="example-tag">
          {exampleLabel} · Test values, not a patient case
        </p>
      )}
      {bar}
      <button type="button" className="back" onClick={onBack}>
        <svg viewBox="0 0 16 16" aria-hidden="true">
          <path d="M10 3 5 8l5 5" />
        </svg>
        Back to all formulations
      </button>
      <div className="focused-head">
        <h2 id="volumes" tabIndex={-1}>
          {name} w/v
        </h2>
        <p className="number">{volume.mg_per_ml} mg/ml</p>
      </div>
      {scope}
      <Boundary result={result} showLimit />
      {rowZeroNotice}
      <div
        className="focused"
        data-drug={drug.id}
        data-strength={volume.concentration_percent}
      >
        <p>Remaining volume</p>
        <p className="remaining">{volume.remaining_ml} ml</p>
      </div>
      <p className="note">
        This volume shares one cumulative allowance with every other
        formulation, so do not add it to another volume.
      </p>
      <dl className="facts">
        <Fact name="Limit">{drug.max_mg_per_kg} mg/kg</Fact>
        <Fact name="Maximum volume (no prior doses)">{volume.max_ml} ml</Fact>
        <Fact name="Maximum dose">{drug.max_mg} mg</Fact>
        <Fact name="Remaining dose">{drug.remaining_mg} mg</Fact>
        <Fact name="Exact remaining volume">
          {volume.remaining_ml_exact} ml
        </Fact>
        <Fact name="Exact fraction used">{result.used_fraction_exact}</Fact>
      </dl>
      <Details result={result} />
    </>
  );
}

const Fact = ({ name, children }: { name: string; children: ReactNode }) => (
  <div>
    <dt>{name}</dt>
    <dd className="exact">{children}</dd>
  </div>
);

/**
 * What a volume of 0.00 ml or a share of 100.00% means. It comes before the
 * volumes, and it is absent when no number needs an explanation.
 */
function Boundary({
  result,
  showLimit = false,
}: {
  result: LocalAnaestheticResult;
  showLimit?: boolean;
}) {
  const limit = LIMIT_WORDS[result.limit_status];
  if (limit)
    return (
      <p className="share">
        {showLimit && (
          <>
            <Status kind="bad">{limitLine(limit, result)}</Status> ·{" "}
          </>
        )}
        <strong>{ZERO_ML} remaining for all formulations</strong>
      </p>
    );
  if (allRoundToZero(result))
    return (
      <div className="share notice">
        <p>
          <Status kind="warn">
            {/* The same words as in the announcement, on one line at "ml". */}
            {ALL_ZERO.replace(ZERO_ML, "")}
            <span className="number">{ZERO_ML}</span>
          </Status>
        </p>
        <p>
          {NOT_REACHED}: <span className="exact">{usedWords(result)}</span>.
        </p>
      </div>
    );
  return isRoundedUp(result) ? (
    <p className="share">
      <span className="exact">{usedWords(result)}</span>. {NOT_REACHED}.
    </p>
  ) : null;
}

/** The masses, the strengths and the exact fractions behind the volumes. */
function Details({ result }: { result: LocalAnaestheticResult }) {
  return (
    <details className="calculation">
      <summary>Calculation details</summary>
      <p>
        Weight <span className="number">{result.weight_kg} kg</span> · Fraction
        used <span className="exact">{result.used_fraction_exact}</span> ·
        Fraction remaining{" "}
        <span className="exact">{result.remaining_fraction_exact}</span>
      </p>
      <Scroll label="Dose for each drug">
        <table aria-label="Dose for each drug">
          <thead>
            <tr>
              <th scope="col">Drug</th>
              <th scope="col">Limit (mg/kg)</th>
              <th scope="col">Max (mg)</th>
              <th scope="col">Remaining (mg)</th>
            </tr>
          </thead>
          <tbody>
            {result.drugs.map((drug) => (
              <tr key={drug.id}>
                <th scope="row">{drug.name}</th>
                <td className="number">{drug.max_mg_per_kg}</td>
                <td className="number">{drug.max_mg}</td>
                <td className="number">{drug.remaining_mg}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </Scroll>
      <Scroll label="Exact volume for each strength">
        <table aria-label="Exact volume for each strength">
          <thead>
            <tr>
              <th scope="col">Drug / strength</th>
              <th scope="col">mg/ml</th>
              <th scope="col">Exact max (ml)</th>
              <th scope="col">Exact remaining (ml)</th>
            </tr>
          </thead>
          {result.drugs.map((drug) => (
            <tbody key={drug.id}>
              <tr>
                <th scope="rowgroup" colSpan={4}>
                  {drug.name}
                </th>
              </tr>
              {drug.concentrations.map((volume) => (
                <tr key={volume.concentration_percent}>
                  <th scope="row" className="number">
                    {volume.concentration_percent}%
                  </th>
                  <td className="number">{volume.mg_per_ml}</td>
                  <td className="exact">{volume.max_ml_exact}</td>
                  <td className="exact">{volume.remaining_ml_exact}</td>
                </tr>
              ))}
            </tbody>
          ))}
        </table>
      </Scroll>
    </details>
  );
}
