import {
  Component,
  lazy,
  Suspense,
  useReducer,
  useState,
  type ReactNode,
} from "react";
import { CalculatorView } from "./calculator/CalculatorView";
import { EMPTY, reduce } from "./calculator/state";
import { navigate, PATHS, useRoute, type View } from "./routes";
import { useTheme } from "./theme";
import type { ClinicalCalcEngine } from "./wasm/bridge";
import type { Feature, Scenario } from "./wasm/types";

// The two documentation views carry the verification bundle, so they load later.
const VerificationView = lazy(() => import("./verification/VerificationView"));
const ReferenceView = lazy(() => import("./reference/ReferenceView"));

/** The form of each calculator. A new calculator adds its view here. */
const FORMS: Record<string, typeof CalculatorView> = {
  local_anaesthetic: CalculatorView,
};

/** The views of the top bar. The Rust API belongs to the second one. */
const VIEWS: readonly [view: View, name: string][] = [
  ["calculator", "Calculator"],
  ["verification", "Scenarios & formulas"],
];

export function App({ engine }: { engine: ClinicalCalcEngine }) {
  const route = useRoute();
  const [theme, changeTheme] = useTheme();
  const [entry, dispatch] = useReducer(reduce, EMPTY);
  const { calculators } = engine.catalog;
  const [chosen, setChosen] = useState(calculators[0]?.id);
  const calculator = calculators.find(({ id }) => id === chosen);
  const Form = calculator && FORMS[calculator.id];

  const tryScenario = (feature: Feature, scenario: Scenario) => {
    setChosen(feature.calculator_id);
    dispatch({ type: "load", scenario });
    navigate(PATHS.calculator);
  };

  return (
    <>
      <a
        className="skip"
        href="#main"
        onClick={(event) => {
          // The part after "#" is for the parts of a view, so do not change it.
          event.preventDefault();
          document.getElementById("main")?.focus();
        }}
      >
        Skip to the content
      </a>
      <header className="masthead">
        <p className="brand">
          {calculators.length > 1 ? "Clinical calculators" : calculator?.name}
        </p>
        <nav aria-label="Views">
          <ul>
            {VIEWS.map(([view, name]) => (
              <li key={view}>
                <a
                  href={PATHS[view]}
                  aria-current={
                    route.view === view
                      ? "page"
                      : route.view === "api" && view === "verification"
                        ? "true"
                        : undefined
                  }
                >
                  {name}
                </a>
              </li>
            ))}
          </ul>
        </nav>
        <button
          type="button"
          aria-label={theme === "dark" ? "Light theme" : "Dark theme"}
          onClick={changeTheme}
        >
          {theme === "dark" ? "Light" : "Dark"}
        </button>
      </header>
      <main id="main" tabIndex={-1}>
        <ViewBoundary key={route.view}>
          <Suspense fallback={<p className="loading">Loading</p>}>
            {route.view === "verification" ? (
              <VerificationView
                engine={engine}
                route={route}
                onTry={tryScenario}
              />
            ) : route.view === "api" ? (
              <ReferenceView engine={engine} route={route} />
            ) : (
              <>
                {calculators.length > 1 && (
                  <nav aria-label="Calculators" className="selector">
                    <ul>
                      {calculators.map(({ id, short_name }) => (
                        <li key={id}>
                          <button
                            type="button"
                            aria-current={id === chosen ? "true" : undefined}
                            onClick={() => setChosen(id)}
                          >
                            {short_name}
                          </button>
                        </li>
                      ))}
                    </ul>
                  </nav>
                )}
                {Form ? (
                  <Form
                    engine={engine}
                    calculator={calculator}
                    entry={entry}
                    dispatch={dispatch}
                    route={route}
                  />
                ) : (
                  <p>This calculator has no form on this page yet.</p>
                )}
              </>
            )}
          </Suspense>
        </ViewBoundary>
      </main>
    </>
  );
}

/** Replaces a view that failed, so that no old volume stays on the screen. */
class ViewBoundary extends Component<
  { children: ReactNode },
  { error: unknown }
> {
  state = { error: null as unknown };

  static getDerivedStateFromError(error: unknown) {
    return { error };
  }

  render() {
    return this.state.error ? (
      <Failure error={this.state.error} />
    ) : (
      this.props.children
    );
  }
}

/** The page cannot answer. Nothing on it is a dose. */
export function Failure({ error }: { error: unknown }) {
  return (
    <div className="failure" role="alert">
      <h1>The calculator stopped</h1>
      <p>
        No volume is shown, because the page cannot calculate one. Cause:{" "}
        {error instanceof Error ? error.message : String(error)}
      </p>
      <button
        type="button"
        className="primary"
        onClick={() => window.location.reload()}
      >
        Try again
      </button>
    </div>
  );
}
