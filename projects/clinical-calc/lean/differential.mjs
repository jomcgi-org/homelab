// Run the bundled examples and boundary corpus through both execution paths.
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { readFile } from "node:fs/promises";

const [wasm, bundleFile, lean, ...args] = process.argv.slice(2);
const bundle = JSON.parse(await readFile(bundleFile, "utf8"));
const { instance } = await WebAssembly.instantiate(await readFile(wasm), {});
const abi = instance.exports;
assert.equal(abi.wasm_api_version(), 1);

function send(text) {
  const bytes = new TextEncoder().encode(text);
  const ptr = abi.wasm_alloc(bytes.length) >>> 0;
  assert.notEqual(ptr, 0);
  new Uint8Array(abi.memory.buffer, ptr, bytes.length).set(bytes);
  return [ptr, bytes.length];
}

function evaluate(text) {
  const id = send("local_anaesthetic");
  const request = send(text);
  const packed = BigInt.asUintN(64, abi.wasm_evaluate_json(...id, ...request));
  const ptr = Number(packed >> 32n);
  const len = Number(packed & 0xffffffffn);
  const result = new TextDecoder("utf-8", { fatal: true }).decode(
    new Uint8Array(abi.memory.buffer, ptr, len),
  );
  abi.wasm_dealloc(ptr, len);
  abi.wasm_dealloc(...request);
  abi.wasm_dealloc(...id);
  return JSON.parse(result);
}

// Only the calculator metadata and human-readable labels are outside the model.
function fields({
  calculator_id,
  calculator_version,
  prior_doses,
  drugs,
  ...values
}) {
  assert.equal(drugs.length, 4);
  assert.equal(drugs.flatMap((drug) => drug.concentrations).length, 9);
  return {
    ...values,
    prior_doses: prior_doses.map(({ drug_name, ...dose }) => dose),
    drugs: drugs.map(({ name, ...drug }) => drug),
  };
}

const cases = [];
for (const feature of bundle.features) {
  assert.equal(feature.calculator_id, "local_anaesthetic");
  for (const scenario of feature.scenarios) {
    const refuse = scenario.steps.some(({ text }) =>
      text.startsWith("the calculator refuses"),
    );
    assert.ok(scenario.try_in_calculator, scenario.title);
    cases.push({
      input: scenario.try_in_calculator,
      ok: !refuse,
      label: scenario.title,
    });
  }
}
const examples = cases.length;
assert.equal(examples, bundle.summary.scenarios);
assert.ok(examples > 0 && cases.some((c) => !c.ok));
const strengths =
  bundle.catalog.calculators[0].reference_data.formulary.flatMap(
    ({ id, concentrations_percent }) =>
      concentrations_percent.map((concentration_percent) => ({
        drug: id,
        concentration_percent,
      })),
  );
assert.equal(strengths.length, 9);
function dose(i, volume_ml) {
  return { ...strengths[i % strengths.length], volume_ml };
}
function add(weight_kg, prior_doses, ok = true) {
  cases.push({
    input: { weight_kg, prior_doses },
    ok,
    label: `corpus case ${cases.length - examples}, ${weight_kg} kg, ${prior_doses.length} doses`,
  });
}
for (const weight of [
  "5",
  "5.000001",
  "12.7",
  "70",
  "70.55",
  "119.999999",
  "120",
]) {
  add(weight, []);
  for (let i = 0; i < strengths.length; i++) {
    for (const v of ["0.000001", "0.123456", "999999999.999999"])
      add(weight, [dose(i, v)]);
    add(weight, [
      dose(i, "0.333333"),
      dose(i + 1, "0.111111"),
      dose(i + 3, "0.05"),
    ]);
  }
  for (const length of [10, 50, 99, 100]) {
    for (const v of ["0.000001", "999999999.999999"]) {
      add(
        weight,
        Array.from({ length }, (_, i) => dose(i, v)),
      );
    }
  }
}
for (const v of ["20.999", "20.999999", "21", "21.000001"])
  add("70", [dose(0, v)]);
add("70", [dose(0, "10.5"), dose(6, "28")]);
add(
  "70",
  Array.from({ length: 101 }, () => dose(0, "1")),
  false,
);
for (const v of ["0.0000001", "1000000000", "1e2", ".5", "5."])
  add("70", [dose(0, v)], false);

for (const weight of [5, 70.123456, 120]) {
  add(weight, []);
  add(
    weight,
    strengths.map(({ drug, concentration_percent }, i) => ({
      drug,
      concentration_percent: Number(concentration_percent),
      volume_ml: i % 2 ? 0.000001 : 0.123456,
    })),
  );
}
for (const weight of ["4.999999", "120.000001", 4.999999, 120.000001])
  add(weight, [], false);
add(70, [dose(0, 0)], false);
add(70, [dose(0, 0.0000001)], false);
add(70, [{ ...dose(0, 1), concentration_percent: 0.25 }], false);
add(70, [{ ...dose(0, 1), drug: "unknown" }], false);
add(70, [{ ...dose(0, 1), extra: true }], false);
for (const given of [false, true]) {
  cases.push({
    input: {
      weight_kg: 70,
      local_anaesthetic_in_last_4_hours: given,
      prior_doses: given ? [] : [dose(0, 1)],
    },
    ok: false,
    label: `inconsistent history with answer ${given}`,
  });
}

// Preserve exponent notation on the wire. JSON.stringify would turn 7e1 into 70.
cases.push({ raw: '{"weight_kg":7e1}', ok: false, label: "numeric exponent" });
const requests = cases.map(({ input, raw }) => raw ?? JSON.stringify(input));
const run = spawnSync(lean, args, {
  encoding: "utf8",
  input: requests.join("\n") + "\n",
  maxBuffer: 16 * 1024 * 1024,
});
if (run.error) throw run.error;
assert.equal(run.status, 0, run.stderr + run.stdout.slice(0, 1000));
const answers = run.stdout
  .trimEnd()
  .split("\n")
  .map((line) => JSON.parse(line));
assert.equal(answers.length, cases.length);
const refusalCodes = new Set();
for (const [i, { ok, label }] of cases.entries()) {
  const actual = evaluate(requests[i]);
  assert.equal(actual.ok, ok, label);
  if (ok) {
    assert.deepEqual(answers[i], fields(actual.result), label);
  } else {
    assert.deepEqual(answers[i], { error: actual.error.code }, label);
    refusalCodes.add(actual.error.code);
  }
}
assert.deepEqual(
  refusalCodes,
  new Set([
    "invalid_weight",
    "invalid_volume",
    "invalid_concentration",
    "unknown_drug",
    "invalid_input",
    "inconsistent_history",
  ]),
);
console.log(
  `Compared ${cases.length} cases (${examples} feature scenarios, ${cases.length - examples} corpus inputs, ${cases.filter((c) => !c.ok).length} refusals).`,
);
