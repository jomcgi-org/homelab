import { bundle, isVerified } from "../bundle";
import { Contents } from "../parts/Contents";
import { Disclosure } from "../parts/Disclosure";
import { Passed, VerifiedBuild } from "../parts/Passed";
import { Status } from "../parts/Status";
import { PATHS, useArrival, type Route } from "../routes";
import type { ClinicalCalcEngine } from "../wasm/bridge";
import type { Feature, Scenario } from "../wasm/types";
import { Explorer } from "./Explorer";
import { HowItWorks } from "./HowItWorks";

const PARTS = [
  [`${PATHS.verification}#bdd-specs`, "Scenarios"],
  [`${PATHS.verification}#how-it-works`, "Formulary & calculation"],
  [`${PATHS.verification}#safety`, "Safety checks"],
  [PATHS.api, "Rust API"],
] as const;

const count = new Intl.NumberFormat("en-GB");

/** The scenarios, the formulary and what the build checked, for a clinician. */
export default function VerificationView({
  engine,
  route,
  onTry,
}: {
  engine: ClinicalCalcEngine;
  route: Route;
  onTry: (feature: Feature, scenario: Scenario) => void;
}) {
  const heading = useArrival(route);
  const { summary, invariants } = bundle;
  const verified = isVerified(engine.catalog);
  const [calculator] = engine.catalog.calculators;
  const scenarios = `${count.format(summary.scenarios)} scenarios`;

  return (
    <VerifiedBuild value={verified}>
      <header className="intro">
        <h1 ref={heading} tabIndex={-1}>
          Scenarios &amp; formulas
        </h1>
        {!verified && (
          <div className="notice notice-bad" role="alert">
            <p>
              <Status kind="bad">
                The loaded WebAssembly build does not match the verification
                bundle
              </Status>
            </p>
            <p>
              The checks on this page ran on another build, so they do not
              verify the calculator that is open now. Do not use its volumes.
              Load the page again. If this message stays, send feedback.
            </p>
          </div>
        )}
        <p className="summary">
          {!summary.all_passed && <Passed passed={false} />}{" "}
          {verified && summary.all_passed ? (
            <Status kind="good">{scenarios} passed</Status>
          ) : (
            scenarios
          )}{" "}
          · {count.format(summary.steps)} steps ·{" "}
          {count.format(summary.invariants)} safety checks ·{" "}
          {count.format(summary.invariant_cases_checked)} cases
        </p>
        <Contents parts={PARTS} />
      </header>

      <Explorer section={route.section} onTry={onTry} />

      {calculator && <HowItWorks calculator={calculator} />}

      <Disclosure
        id="safety"
        title="Safety checks"
        open={invariants.some(({ passed }) => !passed)}
      >
        <p className="note prose">{bundle.invariant_method}</p>
        <ul className="rows">
          {invariants.map((invariant) => (
            <li key={invariant.id} data-invariant={invariant.id}>
              <div className="section-head">
                <h3>{invariant.name}</h3>
                <Passed passed={invariant.passed} />
              </div>
              <p className="prose">{invariant.plain_english_claim}</p>
              <p className="formula">
                <code>{invariant.mathematical_statement}</code>
              </p>
              <p className="note">
                <span className="number">
                  {count.format(invariant.cases_checked)}
                </span>{" "}
                cases checked
              </p>
              {invariant.counterexample && <p>{invariant.counterexample}</p>}
            </li>
          ))}
        </ul>
      </Disclosure>

      <footer className="colophon">
        {calculator && (
          <>
            <h2>Sources</h2>
            <ul>
              {calculator.references.map(({ url, title, publisher }) => (
                <li key={url}>
                  <a href={url} rel="noreferrer">
                    {title}
                  </a>
                  , {publisher}
                </li>
              ))}
            </ul>
          </>
        )}
        <p>
          {calculator && `Rules v${calculator.version} · `}
          <a href={PATHS.api}>Developer &amp; Rust API reference</a>
        </p>
      </footer>
    </VerifiedBuild>
  );
}
