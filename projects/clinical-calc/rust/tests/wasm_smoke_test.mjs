// Loads the built WebAssembly file as a web page does, and compares its answers
// with the verification bundle, which the native build of the same source wrote.
import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";

const [wasmPath, bundlePath] = process.argv.slice(2);
const wasm = await readFile(wasmPath);
const bundle = JSON.parse(await readFile(bundlePath, "utf8"));

const { module, instance } = await WebAssembly.instantiate(wasm, {});
assert.deepEqual(WebAssembly.Module.imports(module), [], "no imports");
const abi = instance.exports;

/** Copies text into linear memory, and returns its pointer and length. */
function send(text) {
  const bytes = new TextEncoder().encode(text);
  const pointer = abi.wasm_alloc(bytes.length) >>> 0;
  assert.notEqual(pointer, 0);
  new Uint8Array(abi.memory.buffer, pointer, bytes.length).set(bytes);
  return [pointer, bytes.length];
}

/** Reads and frees the text of a packed result. */
function receive(packed) {
  const value = BigInt.asUintN(64, packed);
  const pointer = Number(value >> 32n);
  const length = Number(value & 0xffffffffn);
  const bytes = new Uint8Array(abi.memory.buffer, pointer, length);
  const text = new TextDecoder("utf-8", { fatal: true }).decode(bytes);
  abi.wasm_dealloc(pointer, length);
  return JSON.parse(text);
}

function evaluate(id, input) {
  const request = [send(id), send(input)];
  const answer = receive(abi.wasm_evaluate_json(...request.flat()));
  for (const [pointer, length] of request) abi.wasm_dealloc(pointer, length);
  return answer;
}

/** Checks a value against the parts of JSON Schema that the engine uses. */
function check(schema, value, root = schema, path = "$") {
  const known =
    /^(\$schema|\$defs|\$ref|title|description|type|enum|pattern|required|properties|additionalProperties|items|maxItems)$/;
  for (const key of Object.keys(schema)) assert.match(key, known);
  if (schema.$ref) {
    const name = schema.$ref.replace("#/$defs/", "");
    check(root.$defs[name], value, root, path);
  }
  if (schema.type) {
    const type = Array.isArray(value) ? "array" : typeof value;
    assert.ok([schema.type].flat().includes(type), `${path} is a ${type}`);
  }
  if (schema.enum) assert.ok(schema.enum.includes(value), `${path}: ${value}`);
  if (schema.pattern) assert.match(value, new RegExp(schema.pattern), path);
  for (const key of schema.required ?? [])
    assert.ok(key in value, `${path}.${key} is missing`);
  if (schema.properties) {
    assert.equal(schema.additionalProperties, false, path);
    for (const [key, item] of Object.entries(value)) {
      assert.ok(
        key in schema.properties,
        `${path}.${key} is not in the schema`,
      );
      check(schema.properties[key], item, root, `${path}.${key}`);
    }
  }
  if (schema.items)
    value.forEach((item, i) =>
      check(schema.items, item, root, `${path}[${i}]`),
    );
}

// The interface.
const reference = bundle.api_reference;
assert.equal(abi.wasm_api_version(), 1);
assert.equal(abi.wasm_api_version(), reference.wasm_abi.api_version);
const exported = WebAssembly.Module.exports(module);
const functions = exported.filter((item) => item.kind === "function");
assert.deepEqual(
  functions.map((item) => item.name).sort(),
  reference.wasm_abi.exports.map((item) => item.name).sort(),
);
assert.deepEqual(functions.map((item) => item.name).sort(), [
  "wasm_alloc",
  "wasm_api_version",
  "wasm_catalog_json",
  "wasm_dealloc",
  "wasm_evaluate_json",
]);

// The catalogue.
const catalog = receive(abi.wasm_catalog_json());
assert.deepEqual(catalog, bundle.catalog);
const [calculator] = catalog.calculators;
assert.equal(calculator.id, "local_anaesthetic");
assert.equal(calculator.feedback_email, "annawilkinson@doctors.org.uk");
assert.deepEqual(
  calculator.reference_data.formulary.map((drug) => [
    drug.id,
    drug.max_mg_per_kg,
    drug.concentrations_percent,
  ]),
  [
    ["lidocaine", "3", ["1", "2"]],
    ["lidocaine_with_adrenaline", "7", ["1", "2"]],
    ["levobupivacaine", "2", ["0.1", "0.125", "0.25", "0.5"]],
    ["ropivacaine", "3", ["0.2"]],
  ],
);

// One answer in full, with numbers from outside the engine.
const request = {
  weight_kg: "70",
  prior_doses: [
    { drug: "lidocaine", concentration_percent: "1", volume_ml: "7" },
  ],
};
const { ok, result } = evaluate("local_anaesthetic", JSON.stringify(request));
assert.equal(ok, true);
assert.equal(result.used_fraction_exact, "1/3");
assert.equal(result.limit_status, "below_limit");
assert.equal(result.max_dose_reached, false);
assert.equal(result.max_dose_exceeded, false);
assert.deepEqual(
  result.drugs.map((drug) => drug.concentrations.map((c) => c.remaining_ml)),
  [
    ["14.00", "7.00"],
    ["32.66", "16.33"],
    ["93.33", "74.66", "37.33", "18.66"],
    ["70.00"],
  ],
);
assert.deepEqual(evaluate("local_anaesthetic", '{"weight_kg":"121"}'), {
  ok: false,
  error: {
    code: "invalid_weight",
    field: "weight_kg",
    message: "Please enter a weight between 5 and 120 kg",
  },
});
assert.equal(evaluate("nothing", "{}").error.code, "unknown_calculator");
assert.equal(evaluate("local_anaesthetic", "").error.code, "invalid_input");

// The bundle, and each scenario again in WebAssembly.
assert.equal(bundle.schema_version, 1);
assert.equal(bundle.summary.all_passed, true);
assert.equal(bundle.features.length, 4);
assert.equal(bundle.summary.features, 4);
assert.equal(bundle.invariants.length, 8);
assert.equal(bundle.summary.invariants, 8);
let cases = 0;
for (const invariant of bundle.invariants) {
  assert.equal(invariant.passed, true, invariant.id);
  assert.equal(invariant.counterexample, null);
  cases += invariant.cases_checked;
}
assert.equal(bundle.summary.invariant_cases_checked, cases);
const ALLOWED_AXIOMS = ["Classical.choice", "Quot.sound", "propext"];
const proofs = bundle.formal_proofs;
assert.equal(proofs.prover, "Lean 4");
assert.equal(proofs.sorry_free, true);
assert.deepEqual([...proofs.allowed_axioms].sort(), ALLOWED_AXIOMS);
assert.equal(proofs.theorems.length, 9);
assert.equal(bundle.summary.formal_theorems, 9);
for (const theorem of proofs.theorems) {
  assert.equal(theorem.passed, true, theorem.id);
  assert.ok(theorem.lean_type.trim().length > 0, theorem.id);
  for (const axiom of theorem.axioms)
    assert.ok(ALLOWED_AXIOMS.includes(axiom), theorem.id);
}
for (const part of ["modules", "traits", "types", "functions", "pipeline"])
  assert.ok(reference[part].length > 0, part);
assert.match(reference.add_calculator.example_code, /impl ClinicalCalculator/);

// The status, max_dose_reached and max_dose_exceeded that each step states.
const LIMITS = {
  "the maximum dose has not been reached": ["below_limit", false, false],
  "the maximum dose has been reached exactly": ["at_limit", true, false],
  "the maximum dose has been exceeded": ["exceeded", true, true],
};
const seen = new Set();
let scenarios = 0;
let steps = 0;
for (const feature of bundle.features) {
  assert.equal(feature.passed, true, feature.file);
  assert.ok(feature.description);
  for (const scenario of feature.scenarios) {
    scenarios += 1;
    steps += scenario.steps.length;
    const input = scenario.try_in_calculator;
    const answer = evaluate(feature.calculator_id, JSON.stringify(input));
    const refusal = scenario.steps.find((step) =>
      step.text.startsWith("the calculator refuses"),
    );
    assert.equal(answer.ok, !refusal, scenario.title);
    if (refusal) {
      assert.equal(answer.error.message, refusal.expected, scenario.title);
    } else {
      check(calculator.schema.input, input);
      check(calculator.schema.output, answer.result);
    }
    for (const step of scenario.steps) {
      assert.equal(step.status, "passed", scenario.title);
      const limit = LIMITS[step.text];
      if (limit) {
        const { limit_status, max_dose_reached, max_dose_exceeded } =
          answer.result;
        assert.deepEqual(
          [limit_status, max_dose_reached, max_dose_exceeded],
          limit,
          scenario.title,
        );
        seen.add(limit_status);
      }
      const volume = step.text.match(
        /^the remaining weight-based volume of ([\d.]+)% (.+) is ([\d.]+) ml$/,
      );
      if (volume) {
        const [, percent, name, expected] = volume;
        const drug = answer.result.drugs.find((item) => item.name === name);
        const strength = drug.concentrations.find(
          (item) => item.concentration_percent === percent,
        );
        assert.equal(strength.remaining_ml, expected, scenario.title);
      }
    }
  }
}
assert.equal(seen.size, 3, "the scenarios show each status");
assert.equal(bundle.summary.scenarios, scenarios);
assert.equal(bundle.summary.steps, steps);

// Many calls must not use more and more memory.
const before = abi.memory.buffer.byteLength;
for (let i = 0; i < 2000; i += 1)
  evaluate("local_anaesthetic", JSON.stringify(request));
assert.equal(abi.memory.buffer.byteLength, before, "the module leaks memory");

console.log(
  `${wasm.length} bytes, ${scenarios} scenarios, ${steps} steps, ${cases} invariant cases`,
);
console.log(exported.map((item) => `${item.kind} ${item.name}`).join("\n"));
