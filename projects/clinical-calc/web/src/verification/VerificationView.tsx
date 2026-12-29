import { bundle, isVerified } from "../bundle";
import { Contents } from "../parts/Contents";
import { Passed, VerifiedBuild } from "../parts/Passed";
import { Status } from "../parts/Status";
import { useArrival, type Route } from "../routes";
import type { ClinicalCalcEngine } from "../wasm/bridge";
import type { Feature, Scenario } from "../wasm/types";
import { Explorer } from "./Explorer";
import { HowItWorks } from "./HowItWorks";

const PARTS = [
  ["how-it-works", "How the calculation works"],
  ["fixes", "Fixes over the previous site"],
  ["bdd-specs", "Scenarios"],
  ["safety", "Systematic safety checks"],
] as const;

const count = new Intl.NumberFormat("en-GB");

/** What the build checked, for a clinician. */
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

  return (
    <VerifiedBuild value={verified}>
      <header className="intro">
        <h1 ref={heading} tabIndex={-1}>
          How this calculator is verified
        </h1>
        <p className="lede">
          The clinical rules are plain-English scenarios. Each build runs all of
          them against the calculator, and one failure stops the build. The
          rules are weight-based limits only, without fixed adult product
          limits.
        </p>
      </header>

      {!verified && (
        <div className="notice notice-bad" role="alert">
          <p>
            <Status kind="bad">
              The loaded WebAssembly build does not match the verification
              bundle
            </Status>
          </p>
          <p>
            The checks on this page ran on another build, so they do not verify
            the calculator that is open now. Do not use its volumes. Load the
            page again. If this message stays, send feedback.
          </p>
        </div>
      )}

      <dl className="totals">
        <div>
          <dt>Scenarios</dt>
          <dd>
            <strong>
              {count.format(summary.scenarios)} scenarios (
              {count.format(summary.steps)} steps)
            </strong>
            <Passed passed={bundle.features.every(({ passed }) => passed)} />
          </dd>
        </div>
        <div>
          <dt>Safety rules</dt>
          <dd>
            <strong>
              {count.format(summary.invariants)} systematic safety checks (
              {count.format(summary.invariant_cases_checked)} cases)
            </strong>
            <Passed passed={invariants.every(({ passed }) => passed)} />
          </dd>
        </div>
      </dl>
      <p className="prose">
        These are systematic property and scenario checks.{" "}
        {bundle.invariant_method}
      </p>

      <Contents view="verification" parts={PARTS} />

      <HowItWorks engine={engine} />

      <Explorer section={route.section} onTry={onTry} />

      <section id="safety" tabIndex={-1} aria-labelledby="safety-title">
        <h2 id="safety-title">Systematic safety checks</h2>
        <p className="prose">
          Each rule must hold for every case that the build tries. A case that
          breaks a rule stops the build.
        </p>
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
      </section>
    </VerifiedBuild>
  );
}
