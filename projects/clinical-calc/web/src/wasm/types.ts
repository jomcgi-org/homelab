// The JSON of clinical_calc.wasm and of verification-bundle.json. The sources
// are rust/src/engine.rs, rust/src/local_anaesthetic.schema.json and
// rust/src/verification.rs. A number of the engine is text, so that this code
// cannot round it.

export interface Reference {
  title: string;
  publisher: string;
  url: string;
}

export interface Drug {
  id: string;
  name: string;
  max_mg_per_kg: string;
  concentrations_percent: string[];
}

export interface ReferenceData {
  min_weight_kg: string;
  max_weight_kg: string;
  weight_message: string;
  fixed_limit_warning: string;
  prior_dose_window_hours: number;
  max_prior_doses: number;
  formulary: Drug[];
}

export interface RustInterface {
  module: string;
  calculator_type: string;
  input_type: string;
  output_type: string;
  entry_point: string;
}

export interface Calculator {
  id: string;
  name: string;
  short_name: string;
  category: string;
  version: string;
  summary: string;
  clinical_basis: string;
  warnings: string[];
  references: Reference[];
  disclaimer: string;
  feedback_email: string;
  reference_data: ReferenceData;
  schema: { input: object; output: object };
  rust_interface: RustInterface;
}

export interface Catalog {
  engine_version: string;
  calculators: Calculator[];
}

export interface PriorDose {
  drug: string;
  concentration_percent: string;
  volume_ml: string;
}

export interface LocalAnaestheticRequest {
  weight_kg: string;
  local_anaesthetic_in_last_4_hours?: boolean;
  prior_doses?: PriorDose[];
}

export interface DoseUse extends PriorDose {
  drug_name: string;
  dose_mg: string;
  percent_of_max: string;
  fraction_of_max_exact: string;
}

export interface StrengthVolume {
  concentration_percent: string;
  mg_per_ml: string;
  max_ml: string;
  max_ml_exact: string;
  remaining_ml: string;
  remaining_ml_exact: string;
}

export interface DrugVolumes {
  id: string;
  name: string;
  max_mg_per_kg: string;
  max_mg: string;
  max_mg_exact: string;
  remaining_mg: string;
  remaining_mg_exact: string;
  concentrations: StrengthVolume[];
}

/** The exact used share: less than 1, exactly 1, or greater than 1. */
export type LimitStatus = "below_limit" | "at_limit" | "exceeded";

export interface LocalAnaestheticResult {
  calculator_id: string;
  calculator_version: string;
  weight_kg: string;
  prior_doses: DoseUse[];
  used_fraction_exact: string;
  remaining_fraction_exact: string;
  percent_used: string;
  percent_used_exact: string;
  percent_remaining: string;
  limit_status: LimitStatus;
  /** True from exactly 1 on. Every remaining volume is then 0.00. */
  max_dose_reached: boolean;
  /** True only above 1. */
  max_dose_exceeded: boolean;
  drugs: DrugVolumes[];
}

/** A refusal. `field` is the path of the input at fault. */
export interface EngineError {
  code: string;
  field: string | null;
  message: string;
}

export type Evaluation<Result> =
  { ok: true; result: Result } | { ok: false; error: EngineError };

export interface Step {
  keyword: string;
  text: string;
  table: string[][];
  line: number;
  from_background: boolean;
  status: string;
  expected: string | null;
  actual: string | null;
}

export interface Scenario {
  id: string;
  title: string;
  description: string;
  tags: string[];
  line: number;
  example: { name: string; value: string }[];
  passed: boolean;
  steps: Step[];
  try_in_calculator: LocalAnaestheticRequest;
}

export interface Feature {
  id: string;
  file: string;
  calculator_id: string;
  title: string;
  description: string;
  tags: string[];
  passed: boolean;
  scenarios: Scenario[];
}

export interface Invariant {
  id: string;
  name: string;
  plain_english_claim: string;
  mathematical_statement: string;
  cases_checked: number;
  passed: boolean;
  counterexample: string | null;
}

export interface FormalProofModule {
  path: string;
  sha256: string;
}

export interface FormalProofTheorem {
  id: string;
  name: string;
  /** The full name of the theorem in Lean. */
  symbol: string;
  plain_english_claim: string;
  mathematical_statement: string;
  /** The kernel-elaborated Lean type checked against the type lock. */
  lean_type: string;
  axioms: string[];
  passed: boolean;
}

/** The certificate of the Lean proofs, which the bundle generator checked. */
export interface FormalProofs {
  prover: string;
  prover_version: string;
  sorry_free: boolean;
  allowed_axioms: string[];
  trust_boundary: string;
  modules: FormalProofModule[];
  theorems: FormalProofTheorem[];
}

export interface RustMember {
  kind: string;
  name: string;
  signature: string;
  docs: string;
}

export interface RustItem extends RustMember {
  module: string;
  members: RustMember[];
}

export interface RustModule {
  name: string;
  path: string;
  docs: string;
  items: string[];
}

export interface ApiReference {
  modules: RustModule[];
  traits: RustItem[];
  types: RustItem[];
  functions: RustItem[];
  constants: RustItem[];
  wasm_abi: {
    api_version: number;
    max_input_bytes: number;
    calling_convention: string[];
    exports: RustItem[];
  };
  calculators: { id: string; rust_interface: RustInterface }[];
  pipeline: { name: string; description: string; location: string }[];
  add_calculator: {
    steps: { title: string; instruction: string }[];
    example_path: string;
    example_code: string;
  };
}

export interface VerificationBundle {
  schema_version: number;
  generated_by: string;
  engine_version: string;
  summary: {
    features: number;
    scenarios: number;
    steps: number;
    invariants: number;
    invariant_cases_checked: number;
    formal_theorems: number;
    all_passed: boolean;
  };
  catalog: Catalog;
  features: Feature[];
  invariant_method: string;
  invariants: Invariant[];
  formal_proofs: FormalProofs;
  api_reference: ApiReference;
}
