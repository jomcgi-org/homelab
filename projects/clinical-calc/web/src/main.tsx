import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { App, Failure } from "./App";
import { ClinicalCalcEngine } from "./wasm/bridge";
// Vite puts a hash of the content in the name of the file.
import wasmUrl from "./generated/clinical_calc.wasm?url";
import "./styles.css";

const root = createRoot(document.getElementById("root")!);

ClinicalCalcEngine.load(wasmUrl).then(
  (engine) =>
    root.render(
      <StrictMode>
        <App engine={engine} />
      </StrictMode>,
    ),
  (error: unknown) => root.render(<Failure error={error} />),
);
